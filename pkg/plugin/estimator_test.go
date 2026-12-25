package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/hydrolix/plugin/pkg/plugin/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// estimateFixture fakes the PK lookup, the alias DESCRIBE and the catalog
// query, recording requests.
type estimateFixture struct {
	mu       sync.Mutex
	requests []*backend.QueryDataRequest
	// catalogFn answers a catalog query by its SQL.
	catalogFn func(ctx context.Context, sql string) (catalogCounts, error)
	// nullSums answers rows and bytes as NULL, as Nullable sum() columns do.
	nullSums bool
	// nullCount also answers count() as NULL.
	nullCount bool
	// describe answers the alias DESCRIBE when set.
	describe *data.Frame
	// pk is the primary key the lookup answers; "" means ts.
	pk string
	// pkFn and describeFn, when set, run before the PK lookup and the
	// DESCRIBE answer; an error fails that query.
	pkFn, describeFn func(ctx context.Context) error
}

func (fixture *estimateFixture) failWith(ctx context.Context, check func(context.Context) error, refID string) *backend.QueryDataResponse {
	if check == nil {
		return nil
	}
	if err := check(ctx); err != nil {
		return &backend.QueryDataResponse{Responses: map[string]backend.DataResponse{refID: {Error: err}}}
	}
	return nil
}

func (fixture *estimateFixture) queryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	fixture.mu.Lock()
	fixture.requests = append(fixture.requests, req)
	fixture.mu.Unlock()

	dataQuery := req.Queries[0]
	switch dataQuery.RefID {
	case "pk_query":
		if failed := fixture.failWith(ctx, fixture.pkFn, dataQuery.RefID); failed != nil {
			return failed, nil
		}
		primaryKey := fixture.pk
		if primaryKey == "" {
			primaryKey = "ts"
		}
		return respondWith(frameOf([]string{primaryKey}), dataQuery.RefID), nil
	case "alias_query":
		if failed := fixture.failWith(ctx, fixture.describeFn, dataQuery.RefID); failed != nil {
			return failed, nil
		}
		if fixture.describe != nil {
			return respondWith(fixture.describe, dataQuery.RefID), nil
		}
		return respondWith(frameOf([]string{"ts"}, []string{"DateTime"}, []string{""}, []string{""}), dataQuery.RefID), nil
	case "scan_estimate":
		var payload map[string]any
		if err := json.Unmarshal(dataQuery.JSON, &payload); err != nil {
			return nil, err
		}
		counts, err := fixture.catalogFn(ctx, payload["rawSql"].(string))
		if err != nil {
			return &backend.QueryDataResponse{Responses: map[string]backend.DataResponse{dataQuery.RefID: {Error: err}}}, nil
		}
		// ClickHouse count() and sum() of UInt64 columns arrive as uint64.
		if fixture.nullSums {
			partitions := &counts.partitions
			if fixture.nullCount {
				partitions = nil
			}
			frame := data.NewFrame("",
				data.NewField("partitions", nil, []*uint64{partitions}),
				data.NewField("rows", nil, []*uint64{nil}),
				data.NewField("bytes", nil, []*uint64{nil}))
			return respondWith(frame, dataQuery.RefID), nil
		}
		frame := data.NewFrame("",
			data.NewField("partitions", nil, []uint64{counts.partitions}),
			data.NewField("rows", nil, []uint64{counts.rows}),
			data.NewField("bytes", nil, []uint64{counts.bytes}))
		return respondWith(frame, dataQuery.RefID), nil
	}
	return nil, errors.New("unexpected query " + dataQuery.RefID)
}

func (fixture *estimateFixture) catalogRequests() []*backend.QueryDataRequest {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	var out []*backend.QueryDataRequest
	for _, req := range fixture.requests {
		if req.Queries[0].RefID == "scan_estimate" {
			out = append(out, req)
		}
	}
	return out
}

// concurrentDS is a metadataDS safe for the estimator's parallel queries,
// which fakeMetadataDS's unsynchronized bookkeeping is not.
type concurrentDS struct {
	queryDataFn func(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error)
}

func (ds *concurrentDS) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	return ds.queryDataFn(ctx, req)
}
func (*concurrentDS) InstanceSettings() backend.DataSourceInstanceSettings {
	return backend.DataSourceInstanceSettings{}
}
func (*concurrentDS) DefaultDatabase() string { return "db" }

func newTestEstimator(fixture *estimateFixture) *ScanEstimator {
	md := NewMetadataProvider(&concurrentDS{queryDataFn: fixture.queryData})
	return NewScanEstimator(NewHdxInterpolator(md, Macros), md, models.DefaultScanEstimateSettings())
}

func countsByTable(counts map[string]catalogCounts) func(context.Context, string) (catalogCounts, error) {
	return func(_ context.Context, sql string) (catalogCounts, error) {
		for table, result := range counts {
			if strings.Contains(sql, "`"+table+"#.catalog`") {
				return result, nil
			}
		}
		return catalogCounts{}, errors.New("unexpected catalog query " + sql)
	}
}

func TestEstimate_SumsTablesAndRates(t *testing.T) {
	fixture := &estimateFixture{catalogFn: countsByTable(map[string]catalogCounts{
		"a": {3, 1000, 1 << 30},
		"b": {200, 5000, 1 << 30},
	})}
	query := validationQuery("SELECT * FROM db.a WHERE $__timeFilter(ts) UNION ALL SELECT * FROM b WHERE $__timeFilter(ts)")
	query.QuerySettings = []models.QuerySetting{{Setting: "max_threads", Value: "4"}}
	query.Headers = http.Header{"Authorization": []string{"Bearer user-token"}}

	result, err := newTestEstimator(fixture).Estimate(context.Background(), query)

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Rows: 6000, Partitions: 203, Bytes: 2 << 30, Tier: models.TierRisky}, result)

	requests := fixture.catalogRequests()
	require.Len(t, requests, 2)
	var sqls []string
	for _, req := range requests {
		var payload map[string]any
		require.NoError(t, json.Unmarshal(req.Queries[0].JSON, &payload))
		sqls = append(sqls, payload["rawSql"].(string))
		assert.Equal(t, []any{map[string]any{"setting": "max_threads", "value": "4"}}, payload["querySettings"])
		assert.Equal(t, "Bearer user-token", req.GetHTTPHeader("Authorization"))
	}
	assert.ElementsMatch(t, []string{
		"SELECT count() AS partitions, sum(rows) AS rows, sum(data_size) AS bytes FROM `db`.`a#.catalog` WHERE max_timestamp >= toDateTime(1000) AND min_timestamp <= toDateTime(2000)",
		"SELECT count() AS partitions, sum(rows) AS rows, sum(data_size) AS bytes FROM `b#.catalog` WHERE max_timestamp >= toDateTime(1000) AND min_timestamp <= toDateTime(2000)",
	}, sqls)
}

func TestEstimate_TableReadTwiceIsQueriedOnceAndCountedTwice(t *testing.T) {
	fixture := &estimateFixture{catalogFn: countsByTable(map[string]catalogCounts{"t": {3, 1000, 1 << 20}})}
	query := validationQuery("SELECT * FROM t WHERE $__timeFilter(ts) UNION ALL SELECT * FROM t WHERE $__timeFilter(ts)")

	result, err := newTestEstimator(fixture).Estimate(context.Background(), query)

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Rows: 2000, Partitions: 6, Bytes: 2 << 20, Tier: models.TierCheap}, result)
	assert.Len(t, fixture.catalogRequests(), 1)
}

func TestEstimate_RoundsTheWindowAsTheMacroDoes(t *testing.T) {
	tests := []struct {
		name         string
		round        string
		defaultRound string
		want         string
	}{
		{"query round", "1m", "", "toDateTime(1020) AND min_timestamp <= toDateTime(1980)"},
		{"default round", "", "1m", "toDateTime(1020) AND min_timestamp <= toDateTime(1980)"},
		{"round 0 turns the default off", "0", "1m", "toDateTime(1000) AND min_timestamp <= toDateTime(2001)"},
		{"no round", "", "", "toDateTime(1000) AND min_timestamp <= toDateTime(2001)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &estimateFixture{catalogFn: countsByTable(map[string]catalogCounts{"t": {1, 1, 1}})}
			estimator := newTestEstimator(fixture)
			estimator.interpolator.defaultRound = tt.defaultRound
			query := validationQuery("SELECT * FROM t WHERE $__timeFilter(ts)")
			query.TimeRange = readsRange
			query.Round = tt.round

			_, err := estimator.Estimate(context.Background(), query)

			require.NoError(t, err)
			requests := fixture.catalogRequests()
			require.Len(t, requests, 1)
			var payload map[string]any
			require.NoError(t, json.Unmarshal(requests[0].Queries[0].JSON, &payload))
			assert.Equal(t, "SELECT count() AS partitions, sum(rows) AS rows, sum(data_size) AS bytes FROM `t#.catalog` "+
				"WHERE max_timestamp >= "+tt.want, payload["rawSql"])
		})
	}
}

func TestEstimate_DateAliasOfTheKeyWidensByDays(t *testing.T) {
	fixture := &estimateFixture{
		catalogFn: countsByTable(map[string]catalogCounts{"t": {1, 1, 1}}),
		describe: frameOf(
			[]string{"ts", "day", "minute"},
			[]string{"DateTime", "Date", "DateTime64(3)"},
			[]string{"", "ALIAS", "ALIAS"},
			[]string{"", "ts", "ts"}),
	}
	estimator := newTestEstimator(fixture)
	query := validationQuery("SELECT * FROM t WHERE $__timeFilter(day) UNION ALL SELECT * FROM t WHERE $__timeFilter(minute)")

	result, err := estimator.Estimate(context.Background(), query)

	require.NoError(t, err)
	assert.True(t, result.WholeTable)
	var sqls []string
	for _, req := range fixture.catalogRequests() {
		var payload map[string]any
		require.NoError(t, json.Unmarshal(req.Queries[0].JSON, &payload))
		sqls = append(sqls, payload["rawSql"].(string))
	}
	catalogFrom := "SELECT count() AS partitions, sum(rows) AS rows, sum(data_size) AS bytes FROM `t#.catalog`"
	assert.ElementsMatch(t, []string{
		catalogFrom + " WHERE " + catalogWindow(estimator.interpolator.macroTimeRange(&query), true),
		catalogFrom,
	}, sqls)
}

func TestReadCatalogCounts_MissingValueIsAnError(t *testing.T) {
	frame := data.NewFrame("",
		data.NewField("partitions", nil, []uint64{3}),
		data.NewField("rows", nil, []uint64{}),
		data.NewField("bytes", nil, []uint64{}))

	_, err := readCatalogCounts(frame)

	assert.Error(t, err)
}

func TestEstimate_EmptyWindowIsCheap(t *testing.T) {
	fixture := &estimateFixture{catalogFn: countsByTable(map[string]catalogCounts{"t": {}})}

	result, err := newTestEstimator(fixture).Estimate(context.Background(), validationQuery("SELECT * FROM t WHERE $__timeFilter(ts)"))

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Tier: models.TierCheap}, result)
}

func TestEstimate_NullSumsOfAnEmptyWindowAreCheap(t *testing.T) {
	fixture := &estimateFixture{nullSums: true, catalogFn: countsByTable(map[string]catalogCounts{"t": {}})}

	result, err := newTestEstimator(fixture).Estimate(context.Background(), validationQuery("SELECT * FROM t WHERE $__timeFilter(ts)"))

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Tier: models.TierCheap}, result)
}

func TestEstimate_NullSumsOverPartitionsAreUnavailable(t *testing.T) {
	fixture := &estimateFixture{nullSums: true, catalogFn: countsByTable(map[string]catalogCounts{"t": {partitions: 4}})}

	result, err := newTestEstimator(fixture).Estimate(context.Background(), validationQuery("SELECT * FROM t WHERE $__timeFilter(ts)"))

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Unavailable: "catalog row sum is NULL"}, result)
}

func TestEstimate_NullPartitionCountIsUnavailable(t *testing.T) {
	fixture := &estimateFixture{nullSums: true, nullCount: true, catalogFn: countsByTable(map[string]catalogCounts{"t": {}})}

	result, err := newTestEstimator(fixture).Estimate(context.Background(), validationQuery("SELECT * FROM t WHERE $__timeFilter(ts)"))

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Unavailable: "catalog partition count is NULL"}, result)
}

func TestReadCatalogCounts_NullByteSumOverPartitionsIsAnError(t *testing.T) {
	rows := uint64(10)
	frame := data.NewFrame("",
		data.NewField("partitions", nil, []uint64{2}),
		data.NewField("rows", nil, []*uint64{&rows}),
		data.NewField("bytes", nil, []*uint64{nil}))

	_, err := readCatalogCounts(frame)

	assert.EqualError(t, err, "catalog byte sum is NULL")
}

func TestEstimate_PanickingCatalogQueryIsUnavailable(t *testing.T) {
	fixture := &estimateFixture{catalogFn: func(context.Context, string) (catalogCounts, error) {
		panic("driver bug")
	}}

	result, err := newTestEstimator(fixture).Estimate(context.Background(), validationQuery("SELECT * FROM t"))

	require.NoError(t, err)
	assert.Contains(t, result.Unavailable, "driver bug")
}

func TestEstimate_WholeTable(t *testing.T) {
	fixture := &estimateFixture{catalogFn: countsByTable(map[string]catalogCounts{"t": {5, 10, 100}})}

	result, err := newTestEstimator(fixture).Estimate(context.Background(), validationQuery("SELECT * FROM t"))

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Rows: 10, Partitions: 5, Bytes: 100, WholeTable: true, Tier: models.TierCheap}, result)
	requests := fixture.catalogRequests()
	require.Len(t, requests, 1)
	assert.NotContains(t, string(requests[0].Queries[0].JSON), "WHERE")
}

func TestEstimate_OneFailureIsUnavailable(t *testing.T) {
	fixture := &estimateFixture{catalogFn: func(_ context.Context, sql string) (catalogCounts, error) {
		if strings.Contains(sql, "`b#.catalog`") {
			return catalogCounts{}, errors.New("Not enough privileges")
		}
		return catalogCounts{3, 1000, 1 << 20}, nil
	}}

	result, err := newTestEstimator(fixture).Estimate(context.Background(), validationQuery("SELECT * FROM a UNION ALL SELECT * FROM b"))

	require.NoError(t, err)
	assert.Contains(t, result.Unavailable, "Not enough privileges")
	assert.Zero(t, result.Rows)
	assert.Zero(t, result.Partitions)
	assert.Empty(t, result.Tier)
}

func TestEstimate_TimeoutFromQuerySetting(t *testing.T) {
	fixture := &estimateFixture{catalogFn: func(ctx context.Context, _ string) (catalogCounts, error) {
		<-ctx.Done()
		return catalogCounts{}, ctx.Err()
	}}
	query := validationQuery("SELECT * FROM t")
	query.QuerySettings = []models.QuerySetting{{Setting: "hdx_query_catalog_timeout_ms", Value: "50"}}

	start := time.Now()
	result, err := newTestEstimator(fixture).Estimate(context.Background(), query)

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Unavailable: "timed out"}, result)
	assert.Less(t, time.Since(start), time.Second)
}

func TestEstimate_MetadataFailuresAreUnavailable(t *testing.T) {
	tests := []struct {
		name    string
		fixture *estimateFixture
		sql     string
	}{
		{
			name:    "primary-key lookup",
			fixture: &estimateFixture{pkFn: func(context.Context) error { return errors.New("cluster unreachable") }},
			sql:     "SELECT * FROM t WHERE $__timeFilter(ts)",
		},
		{
			name:    "alias DESCRIBE",
			fixture: &estimateFixture{describeFn: func(context.Context) error { return errors.New("cluster unreachable") }},
			sql:     "SELECT * FROM t WHERE $__timeFilter(day)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.fixture.catalogFn = countsByTable(map[string]catalogCounts{"t": {1, 1, 1}})

			result, err := newTestEstimator(tt.fixture).Estimate(context.Background(), validationQuery(tt.sql))

			require.NoError(t, err)
			assert.Contains(t, result.Unavailable, "cluster unreachable")
			assert.Equal(t, models.EstimateResult{Unavailable: result.Unavailable}, result)
			assert.Empty(t, tt.fixture.catalogRequests())
		})
	}
}

func TestEstimate_PrimaryKeyLookupPastTheTimeoutIsUnavailable(t *testing.T) {
	fixture := &estimateFixture{
		catalogFn: countsByTable(nil),
		pkFn: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}
	query := validationQuery("SELECT * FROM t WHERE $__timeFilter(ts)")
	query.QuerySettings = []models.QuerySetting{{Setting: "hdx_query_catalog_timeout_ms", Value: "50"}}

	start := time.Now()
	result, err := newTestEstimator(fixture).Estimate(context.Background(), query)

	require.NoError(t, err)
	assert.Equal(t, models.EstimateResult{Unavailable: "timed out"}, result)
	assert.Less(t, time.Since(start), time.Second)
}

func TestEstimate_ExceedsMaxPartitions(t *testing.T) {
	for _, tt := range []struct {
		name       string
		partitions uint64
		want       uint64
	}{
		{"over the limit", 101, 100},
		{"at the limit", 100, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := &estimateFixture{catalogFn: countsByTable(map[string]catalogCounts{"t": {tt.partitions, 1, 1}})}
			query := validationQuery("SELECT * FROM t")
			query.QuerySettings = []models.QuerySetting{{Setting: "hdx_query_max_partitions", Value: "100"}}

			result, err := newTestEstimator(fixture).Estimate(context.Background(), query)

			require.NoError(t, err)
			assert.Equal(t, tt.want, result.MaxPartitions)
		})
	}
}

func TestEstimate_SkipsUnestimable(t *testing.T) {
	for _, sql := range []string{
		"SELECT * FROM numbers(3)",
		"SHOW TABLES",
		"SELECT * FROM t WHERE",
		"SELECT * FROM t; SELECT * FROM u",
		"INSERT INTO t SELECT * FROM u",
	} {
		t.Run(sql, func(t *testing.T) {
			fixture := &estimateFixture{catalogFn: countsByTable(nil)}

			result, err := newTestEstimator(fixture).Estimate(context.Background(), validationQuery(sql))

			require.NoError(t, err)
			assert.Equal(t, models.EstimateResult{Skipped: true}, result)
			assert.Empty(t, fixture.catalogRequests())
		})
	}
}

func TestEstimate_CallerCancelled(t *testing.T) {
	fixture := &estimateFixture{catalogFn: func(ctx context.Context, _ string) (catalogCounts, error) {
		<-ctx.Done()
		return catalogCounts{}, ctx.Err()
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := newTestEstimator(fixture).Estimate(ctx, validationQuery("SELECT * FROM t"))

	assert.ErrorIs(t, err, context.Canceled)
}

// logCapture records the estimator's Warn and Debug calls; every other method
// is the wrapped logger's.
type logCapture struct {
	log.Logger
	mu      sync.Mutex
	entries []capturedLog
}

type capturedLog struct {
	level, message string
	args           map[string]any
}

func (capture *logCapture) record(level, message string, args []any) {
	fields := map[string]any{}
	for index := 0; index+1 < len(args); index += 2 {
		fields[fmt.Sprint(args[index])] = args[index+1]
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.entries = append(capture.entries, capturedLog{level: level, message: message, args: fields})
}

func (capture *logCapture) Warn(message string, args ...any)  { capture.record("warn", message, args) }
func (capture *logCapture) Debug(message string, args ...any) { capture.record("debug", message, args) }

// estimateLogs returns the entries logged as message.
func (capture *logCapture) estimateLogs(message string) []capturedLog {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	var matching []capturedLog
	for _, entry := range capture.entries {
		if entry.message == message {
			matching = append(matching, entry)
		}
	}
	return matching
}

func captureLogs(t *testing.T) *logCapture {
	t.Helper()
	capture := &logCapture{Logger: log.DefaultLogger}
	previous := log.DefaultLogger
	log.DefaultLogger = capture
	t.Cleanup(func() { log.DefaultLogger = previous })
	return capture
}

func TestEstimate_LogsUnavailable(t *testing.T) {
	tests := []struct {
		name         string
		catalogFn    func(ctx context.Context, sql string) (catalogCounts, error)
		settings     []models.QuerySetting
		wantError    string
		wantTimedOut bool
	}{
		{
			name: "failure",
			catalogFn: func(context.Context, string) (catalogCounts, error) {
				return catalogCounts{}, errors.New("Not enough privileges")
			},
			wantError: "Not enough privileges",
		},
		{
			name: "timeout",
			catalogFn: func(ctx context.Context, _ string) (catalogCounts, error) {
				<-ctx.Done()
				return catalogCounts{}, ctx.Err()
			},
			settings:     []models.QuerySetting{{Setting: "hdx_query_catalog_timeout_ms", Value: "20"}},
			wantTimedOut: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			capture := captureLogs(t)
			query := validationQuery("SELECT * FROM t WHERE secret_column = 'hunter2'")
			query.QuerySettings = tt.settings
			query.Headers = http.Header{"Authorization": []string{"Bearer user-token"}}

			_, err := newTestEstimator(&estimateFixture{catalogFn: tt.catalogFn}).Estimate(context.Background(), query)

			require.NoError(t, err)
			logs := capture.estimateLogs("scan estimate unavailable")
			require.Len(t, logs, 1)
			assert.Equal(t, "warn", logs[0].level)
			assert.Equal(t, tt.wantTimedOut, logs[0].args["timedOut"])
			if tt.wantError != "" {
				assert.Contains(t, logs[0].args["error"], tt.wantError)
			}
			logged := fmt.Sprint(logs[0].args)
			assert.NotContains(t, logged, "hunter2")
			assert.NotContains(t, logged, "user-token")
		})
	}
}

func TestEstimate_LogsWhySkippedWithoutSQL(t *testing.T) {
	tests := []struct {
		sql        string
		wantReason string
	}{
		{"SELECT * FROM t WHERE x = 'hunter2' AND", "parse error at line 1:"},
		{"SELECT 'hunter2'; SELECT 1", "not a single SELECT statement"},
		{"SELECT * FROM url('https://user:hunter2@host/data.csv')", "query cannot be estimated"},
		{"SELECT * FROM a JOIN b ON a.secret = 'hunter2'", "query cannot be estimated"},
	}
	for _, tt := range tests {
		t.Run(tt.sql, func(t *testing.T) {
			capture := captureLogs(t)

			result, err := newTestEstimator(&estimateFixture{catalogFn: countsByTable(nil)}).Estimate(context.Background(), validationQuery(tt.sql))

			require.NoError(t, err)
			require.True(t, result.Skipped)
			logs := capture.estimateLogs("scan estimate skipped")
			require.Len(t, logs, 1)
			assert.Equal(t, "debug", logs[0].level)
			assert.Contains(t, logs[0].args["reason"], tt.wantReason)
			assert.NotContains(t, logs[0].args["reason"], "hunter2")
		})
	}
}

func TestCatalogSQL_QuotesIdentifiers(t *testing.T) {
	tests := []struct {
		name string
		read tableRead
		want string
	}{
		{"plain names", tableRead{database: "db", table: "t"}, "FROM `db`.`t#.catalog`"},
		{"trailing backslash cannot end the quote", tableRead{database: `x\`, table: "a UNION ALL SELECT 1, 2, 3 FROM system.one -- "},
			"FROM `x\\\\`.`a UNION ALL SELECT 1, 2, 3 FROM system.one -- #.catalog`"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sql, err := catalogSQL(test.read)
			require.NoError(t, err)
			assert.True(t, strings.HasSuffix(sql, test.want), sql)
		})
	}
	_, err := catalogSQL(tableRead{table: "we`ird"})
	assert.Error(t, err, "a backtick cannot be quoted the same way for both parsers")
}

func TestEstimate_BackslashTerminatedDatabaseStaysQuoted(t *testing.T) {
	reads, err := tableReads(context.Background(), parseSelect(t,
		"SELECT count() FROM `x\\`.`a UNION ALL SELECT 1, 2, 3 FROM system.one -- ` WHERE $__timeFilter(ts)"),
		backend.TimeRange{From: time.Unix(1000, 0), To: time.Unix(2000, 0)}, nil, tsKey, noColumns)
	require.NoError(t, err)
	require.Len(t, reads, 1)
	sql, err := catalogSQL(reads[0])
	require.NoError(t, err)
	assert.Equal(t, "SELECT count() AS partitions, sum(rows) AS rows, sum(data_size) AS bytes FROM `x\\\\`.`a UNION ALL SELECT 1, 2, 3 FROM system.one -- #.catalog` "+
		"WHERE max_timestamp >= toDateTime(1000) AND min_timestamp <= toDateTime(2000)", sql)
}
