package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schemaFake answers DESCRIBE for the tables it knows, optionally per
// forwarded user, fails the ones marked failing, and counts lookups per table.
type schemaFake struct {
	mu      sync.Mutex
	columns map[string][]string            // table → columns
	perUser map[string]map[string][]string // bearer token → table → columns
	failing map[string]bool
	lookups map[string]int
}

func newSchemaFake(columns map[string][]string) *schemaFake {
	return &schemaFake{
		columns: columns,
		perUser: map[string]map[string][]string{},
		failing: map[string]bool{},
		lookups: map[string]int{},
	}
}

func (f *schemaFake) QueryData(_ context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	var body struct {
		RawSQL string `json:"rawSql"`
	}
	if err := json.Unmarshal(req.Queries[0].JSON, &body); err != nil {
		return nil, err
	}
	sql := strings.ReplaceAll(body.RawSQL, "`", "")

	f.mu.Lock()
	defer f.mu.Unlock()
	columns := f.columns
	if byUser, ok := f.perUser[req.GetHTTPHeader(backend.OAuthIdentityTokenHeaderName)]; ok {
		columns = byUser
	}
	for table, names := range columns {
		if !strings.HasSuffix(sql, " "+table) {
			continue
		}
		f.lookups[table]++
		if f.failing[table] {
			return nil, errors.New("cluster unavailable")
		}
		types := make([]string, len(names))
		for i := range types {
			types[i] = "String"
		}
		return respondWith(frameOf(names, types), req.Queries[0].RefID), nil
	}
	return nil, errors.New("unknown table in " + body.RawSQL)
}

func (f *schemaFake) InstanceSettings() backend.DataSourceInstanceSettings {
	return backend.DataSourceInstanceSettings{}
}

func (f *schemaFake) DefaultDatabase() string { return "" }

func (f *schemaFake) lookupsOf(table string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookups[table]
}

func (f *schemaFake) publish(table, column string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.columns[table] = append(f.columns[table], column)
}

// filterOn runs $__adHocFilter over macroTable for one filter on key, with a
// recorder for refID "A" unless rec is nil.
func filterOn(t *testing.T, provider *MetadataProvider, rec *skippedFilters, headers http.Header, macroTable, adHocTable, key string) string {
	t.Helper()
	ctx := context.Background()
	if rec != nil {
		ctx = recordingContext(rec, "A")
	}
	query := &models.HdxQuery{
		Filters:    []models.AdHocFilter{{Key: key, Operator: "=", Value: "x"}},
		AdHocTable: adHocTable,
		Headers:    headers,
	}
	got, err := AdHocFilterMacro(ctx, query, []string{macroTable}, parser.Pos(0), provider)
	require.NoError(t, err)
	return got
}

func TestARemovedNameIsRecorded(t *testing.T) {
	fake := newSchemaFake(map[string][]string{"db.logs": {"UA"}})
	rec := newSkippedFilters()

	got := filterOn(t, NewMetadataProvider(fake), rec, nil, "db.logs", "db.logs", "userAgent")

	assert.Equal(t, "1=1", got)
	keys, table := rec.report("A")
	assert.Equal(t, []string{"userAgent"}, keys)
	assert.Equal(t, "db.logs", table)
	assert.Equal(t, 1, fake.lookupsOf("db.logs"), "the macro's own map is the ad hoc table's")
}

func TestAFilterSkippedByDesignIsNotRecorded(t *testing.T) {
	fake := newSchemaFake(map[string][]string{"db.logs": {"UA"}, "db.other": {"status"}})
	rec := newSkippedFilters()

	got := filterOn(t, NewMetadataProvider(fake), rec, nil, "db.other", "db.logs", "UA")

	assert.Equal(t, "1=1", got)
	keys, _ := rec.report("A")
	assert.Empty(t, keys, "UA is a column of the ad hoc table: this panel's table just lacks it")
}

func TestNoUsableAdHocTableMeansNoLookup(t *testing.T) {
	for name, adHocTable := range map[string]string{
		"missing": "",
		"invalid": "db.logs; DROP TABLE x",
	} {
		t.Run(name, func(t *testing.T) {
			fake := newSchemaFake(map[string][]string{"db.other": {"status"}})
			rec := newSkippedFilters()

			got := filterOn(t, NewMetadataProvider(fake), rec, nil, "db.other", adHocTable, "userAgent")

			assert.Equal(t, "1=1", got)
			keys, _ := rec.report("A")
			assert.Empty(t, keys)
			assert.Equal(t, 1, fake.lookupsOf("db.other"), "only the macro's own table is read")
		})
	}
}

func TestAFailedAdHocTableLookupRecordsNothing(t *testing.T) {
	fake := newSchemaFake(map[string][]string{"db.logs": {"UA"}, "db.other": {"status"}})
	fake.failing["db.logs"] = true
	rec := newSkippedFilters()

	got := filterOn(t, NewMetadataProvider(fake), rec, nil, "db.other", "db.logs", "userAgent")

	assert.Equal(t, "1=1", got, "the SQL and the absence of an error are unchanged")
	keys, _ := rec.report("A")
	assert.Empty(t, keys)
}

// hangingTable is a schemaFake whose DESCRIBE of one table answers only when
// its context ends.
type hangingTable struct {
	*schemaFake
	table string
}

func (h *hangingTable) QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error) {
	if strings.Contains(strings.ReplaceAll(string(req.Queries[0].JSON), "`", ""), h.table) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.schemaFake.QueryData(ctx, req)
}

func TestAHangingAdHocTableLookupHoldsThePanelBriefly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := newSchemaFake(map[string][]string{"db.other": {"status"}})
		provider := NewMetadataProvider(&hangingTable{schemaFake: fake, table: "db.logs"})
		synctest.Wait() // both sweep goroutines are running, so Stop reaches them
		defer provider.pkCache.Stop()
		defer provider.keyCache.Stop()
		rec := newSkippedFilters()

		start := time.Now()
		got := filterOn(t, provider, rec, nil, "db.other", "db.logs", "userAgent")

		assert.Equal(t, "1=1", got, "the panel's query still runs")
		assert.Equal(t, adHocCheckTimeout, time.Since(start))
		keys, _ := rec.report("A")
		assert.Empty(t, keys, "a check that timed out reports nothing")

		time.Sleep(keysFlightCeiling) // let the detached lookup end
	})
}

func TestFiltersThatAllApplyCostNoLookup(t *testing.T) {
	fake := newSchemaFake(map[string][]string{"db.logs": {"UA"}, "db.other": {"status"}})
	rec := newSkippedFilters()

	got := filterOn(t, NewMetadataProvider(fake), rec, nil, "db.logs", "db.other", "UA")

	assert.Contains(t, got, "UA")
	assert.Zero(t, fake.lookupsOf("db.other"), "nothing was left out, so the ad hoc table is not read")
	keys, _ := rec.report("A")
	assert.Empty(t, keys)
}

func TestEachUserIsCheckedAgainstTheirOwnColumnMap(t *testing.T) {
	alice, bob := forwardedHeaders("user-alice"), forwardedHeaders("user-bob")
	fake := newSchemaFake(map[string][]string{"db.logs": {"UA"}, "db.other": {"status"}})
	fake.perUser[bob.Get(backend.OAuthIdentityTokenHeaderName)] = map[string][]string{
		"db.logs": {"UA", "userAgent"}, "db.other": {"status"},
	}
	provider := NewMetadataProvider(fake)

	aliceRec, bobRec := newSkippedFilters(), newSkippedFilters()
	filterOn(t, provider, aliceRec, alice, "db.other", "db.logs", "userAgent")
	filterOn(t, provider, bobRec, bob, "db.other", "db.logs", "userAgent")

	aliceKeys, _ := aliceRec.report("A")
	bobKeys, _ := bobRec.report("A")
	assert.Equal(t, []string{"userAgent"}, aliceKeys, "Alice's map lacks userAgent")
	assert.Empty(t, bobKeys, "Bob's map has it, and he is checked against his own")
}

func TestANameMissingFromTheAlreadyFetchedMapIsReported(t *testing.T) {
	fake := newSchemaFake(map[string][]string{"db.logs": {"UA"}, "db.other": {"status"}})
	provider := NewMetadataProvider(fake)
	filterOn(t, provider, newSkippedFilters(), nil, "db.other", "db.logs", "userAgent")

	fake.publish("db.logs", "userAgent")
	rec := newSkippedFilters()
	filterOn(t, provider, rec, nil, "db.other", "db.logs", "userAgent")

	keys, _ := rec.report("A")
	assert.Equal(t, []string{"userAgent"}, keys, "the check reads the same map the macro does")
}

func TestRecordingDoesNotChangeTheSQL(t *testing.T) {
	for _, tc := range []struct{ macroTable, key string }{
		{"db.logs", "UA"},
		{"db.logs", "userAgent"},
		{"db.other", "UA"},
	} {
		fake := newSchemaFake(map[string][]string{"db.logs": {"UA"}, "db.other": {"status"}})
		provider := NewMetadataProvider(fake)
		without := filterOn(t, provider, nil, nil, tc.macroTable, "db.logs", tc.key)
		with := filterOn(t, provider, newSkippedFilters(), nil, tc.macroTable, "db.logs", tc.key)
		assert.Equal(t, without, with, "%s on %s", tc.key, tc.macroTable)
	}
}
