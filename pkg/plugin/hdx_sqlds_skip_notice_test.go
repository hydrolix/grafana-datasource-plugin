package plugin

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/grafana/grafana-plugin-sdk-go/data/sqlutil"
	"github.com/grafana/sqlds/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests drive the wrapper's QueryData through a real sqlds datasource and
// the real Hydrolix hooks (MutateQuery, the interpolator, $__adHocFilter and the
// nested DESCRIBE), with an in-memory database/sql connector in place of the
// cluster.

// memAnswer is what the in-memory cluster returns for one statement.
type memAnswer struct {
	columns []string
	rows    [][]string
}

type memCluster struct {
	answer       func(sql string) (memAnswer, error)
	panelQueries atomic.Int32
}

func (c *memCluster) Connect(context.Context) (driver.Conn, error) { return &memConn{cluster: c}, nil }
func (c *memCluster) Driver() driver.Driver                        { return nil }

type memConn struct{ cluster *memCluster }

func (m *memConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (m *memConn) Close() error                        { return nil }
func (m *memConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }

func (m *memConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.HasPrefix(query, "DESCRIBE") {
		m.cluster.panelQueries.Add(1)
	}
	answer, err := m.cluster.answer(query)
	if err != nil {
		return nil, err
	}
	return &memRows{answer: answer}, nil
}

type memRows struct {
	answer memAnswer
	next   int
}

func (r *memRows) Columns() []string { return r.answer.columns }
func (r *memRows) Close() error      { return nil }

func (r *memRows) Next(dest []driver.Value) error {
	if r.next >= len(r.answer.rows) {
		return io.EOF
	}
	for i, v := range r.answer.rows[r.next] {
		dest[i] = v
	}
	r.next++
	return nil
}

func (r *memRows) ColumnTypeScanType(int) reflect.Type   { return reflect.TypeOf("") }
func (r *memRows) ColumnTypeDatabaseTypeName(int) string { return "String" }

// memDriver is the Hydrolix driver with its connection replaced.
type memDriver struct {
	*Hydrolix
	db *sql.DB
}

func (d memDriver) Connect(context.Context, backend.DataSourceInstanceSettings, json.RawMessage) (*sql.DB, error) {
	return d.db, nil
}

func (d memDriver) Settings(context.Context, backend.DataSourceInstanceSettings) sqlds.DriverSettings {
	return sqlds.DriverSettings{}
}

func (d memDriver) Converters() []sqlutil.Converter { return nil }

// tablesCluster answers DESCRIBE from tables and every other statement with
// panel, counting the panel statements.
func tablesCluster(tables map[string][]string, panel func(sql string) (memAnswer, error)) *memCluster {
	return &memCluster{answer: func(query string) (memAnswer, error) {
		if !strings.HasPrefix(query, "DESCRIBE") {
			return panel(query)
		}
		target := strings.ReplaceAll(query, "`", "")
		for table, names := range tables {
			if strings.HasSuffix(target, " "+table) {
				answer := memAnswer{columns: []string{"name", "type"}}
				for _, name := range names {
					answer.rows = append(answer.rows, []string{name, "String"})
				}
				return answer, nil
			}
		}
		return memAnswer{}, errors.New("unknown table: " + query)
	}}
}

func countAnswer(string) (memAnswer, error) {
	return memAnswer{columns: []string{"cnt"}, rows: [][]string{{"3"}}}, nil
}

var memSettings = backend.DataSourceInstanceSettings{UID: "skip-notice", JSONData: json.RawMessage(`{}`)}

func newMemDatasource(t *testing.T, cluster *memCluster) *HdxSqlDatasource {
	t.Helper()
	ds := NewHdxSqlDatasource(memDriver{Hydrolix: NewHydrolix(), db: sql.OpenDB(cluster)}, memSettings)
	_, err := ds.NewDatasource(context.Background(), memSettings)
	require.NoError(t, err)
	t.Cleanup(ds.Dispose)
	return ds
}

type panelQuery struct {
	refID, sql, key, adHocTable string
	format                      int
}

func queryRequest(queries ...panelQuery) *backend.QueryDataRequest {
	settings := memSettings
	req := &backend.QueryDataRequest{PluginContext: backend.PluginContext{DataSourceInstanceSettings: &settings}}
	for _, query := range queries {
		body, _ := json.Marshal(map[string]any{
			"rawSql":     query.sql,
			"format":     query.format,
			"filters":    []map[string]string{{"key": query.key, "operator": "=", "value": "Mozilla"}},
			"adHocTable": query.adHocTable,
		})
		req.Queries = append(req.Queries, backend.DataQuery{RefID: query.refID, JSON: body})
	}
	return req
}

func noticesOf(t *testing.T, res backend.DataResponse) []data.Notice {
	t.Helper()
	var notices []data.Notice
	for _, frame := range res.Frames {
		if frame.Meta != nil {
			notices = append(notices, frame.Meta.Notices...)
		}
	}
	return notices
}

const logsPanel = "SELECT count() AS cnt FROM db.logs WHERE $__adHocFilter()"

func TestAFilterThatAppliesNowhereWarnsOnThePanel(t *testing.T) {
	ds := newMemDatasource(t, tablesCluster(map[string][]string{"db.logs": {"UA"}}, countAnswer))

	resp, err := ds.QueryData(context.Background(),
		queryRequest(panelQuery{refID: "A", sql: logsPanel, key: "userAgent", adHocTable: "db.logs", format: 1}))
	require.NoError(t, err)

	res := resp.Responses["A"]
	require.NoError(t, res.Error)
	notices := noticesOf(t, res)
	require.Len(t, notices, 1)
	assert.Equal(t, data.NoticeSeverityWarning, notices[0].Severity)
	assert.Equal(t, data.InspectTypeMeta, notices[0].Inspect)
	assert.Contains(t, notices[0].Text, `"userAgent"`)
	assert.Contains(t, notices[0].Text, "db.logs")
	assert.NotContains(t, notices[0].Text, "Mozilla", "filter values are not echoed")
	assert.Contains(t, res.Frames[0].Meta.ExecutedQueryString, "1=1", "sqlds' frame metadata is kept")
}

func TestNoticesStayWithTheirOwnQuery(t *testing.T) {
	ds := newMemDatasource(t, tablesCluster(map[string][]string{"db.logs": {"UA"}}, countAnswer))

	resp, err := ds.QueryData(context.Background(), queryRequest(
		panelQuery{refID: "A", sql: logsPanel, key: "userAgent", adHocTable: "db.logs", format: 1},
		panelQuery{refID: "B", sql: logsPanel, key: "UA", adHocTable: "db.logs", format: 1},
	))
	require.NoError(t, err)

	assert.Len(t, noticesOf(t, resp.Responses["A"]), 1)
	assert.Empty(t, noticesOf(t, resp.Responses["B"]), "B's filter applied")
}

func TestAKeyOneMacroAppliesIsNotReportedForAnother(t *testing.T) {
	tables := map[string][]string{"db.a": {"k"}, "db.b": {"other"}, "db.logs": {"UA"}}
	ds := newMemDatasource(t, tablesCluster(tables, countAnswer))
	sql := "SELECT count() AS cnt FROM db.a WHERE $__adHocFilter(db.a) " +
		"UNION ALL SELECT count() AS cnt FROM db.b WHERE $__adHocFilter(db.b)"

	resp, err := ds.QueryData(context.Background(),
		queryRequest(panelQuery{refID: "A", sql: sql, key: "k", adHocTable: "db.logs", format: 1}))
	require.NoError(t, err)

	require.NoError(t, resp.Responses["A"].Error)
	assert.Empty(t, noticesOf(t, resp.Responses["A"]))
}

func TestATimeSeriesQueryWithNoRowsStillWarns(t *testing.T) {
	noRows := func(string) (memAnswer, error) { return memAnswer{columns: []string{"time", "cnt"}}, nil }
	ds := newMemDatasource(t, tablesCluster(map[string][]string{"db.logs": {"UA"}}, noRows))

	resp, err := ds.QueryData(context.Background(),
		queryRequest(panelQuery{refID: "A", sql: logsPanel, key: "userAgent", adHocTable: "db.logs", format: 0}))
	require.NoError(t, err)

	res := resp.Responses["A"]
	require.NoError(t, res.Error)
	require.Len(t, res.Frames, 1, "one empty frame carries the notice")
	assert.Len(t, noticesOf(t, res), 1)
}

func TestAFailedQueryGetsNoNotice(t *testing.T) {
	failing := func(string) (memAnswer, error) { return memAnswer{}, errors.New("query failed") }
	ds := newMemDatasource(t, tablesCluster(map[string][]string{"db.logs": {"UA"}}, failing))

	resp, err := ds.QueryData(context.Background(),
		queryRequest(panelQuery{refID: "A", sql: logsPanel, key: "userAgent", adHocTable: "db.logs", format: 1}))
	require.NoError(t, err)

	res := resp.Responses["A"]
	require.Error(t, res.Error)
	assert.Empty(t, noticesOf(t, res))
}

func TestANestedQueryDataKeepsItsNoticesToItself(t *testing.T) {
	ds := newMemDatasource(t, tablesCluster(map[string][]string{"db.logs": {"UA"}}, countAnswer))
	outer := newSkippedFilters()
	panelCtx := recordingContext(outer, "A")

	resp, err := ds.QueryData(panelCtx,
		queryRequest(panelQuery{refID: "A", sql: logsPanel, key: "userAgent", adHocTable: "db.logs", format: 1}))
	require.NoError(t, err)

	assert.Len(t, noticesOf(t, resp.Responses["A"]), 1, "the nested call reports on its own response")
	keys, _ := outer.report("A")
	assert.Empty(t, keys, "and records nothing into the enclosing call's recorder")
}

func TestQueryDataReturnsTheUpstreamResultWhenNothingIsReported(t *testing.T) {
	cluster := tablesCluster(map[string][]string{"db.logs": {"UA"}}, countAnswer)
	ds := newMemDatasource(t, cluster)
	req := queryRequest(panelQuery{refID: "A", sql: logsPanel, key: "UA", adHocTable: "db.logs", format: 1})

	got, err := ds.QueryData(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, int32(1), cluster.panelQueries.Load(), "the embedded QueryData ran once")

	want, err := ds.SQLDatasource.QueryData(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestTheInterpolatorIsUnaffectedWithoutARecorder(t *testing.T) {
	ds := newMemDatasource(t, tablesCluster(map[string][]string{"db.logs": {"UA"}}, countAnswer))
	body, _ := json.Marshal(map[string]any{
		"filters":    []map[string]string{{"key": "userAgent", "operator": "=", "value": "x"}},
		"adHocTable": "db.logs",
	})

	got, err := ds.Interpolator(context.Background(), &sqlutil.Query{RawSQL: logsPanel}, body)
	require.NoError(t, err)
	assert.Equal(t, "SELECT count() AS cnt FROM db.logs WHERE 1=1", got)
}

func TestTheNoticeNamesAtMostFiveKeys(t *testing.T) {
	one := skipNotice([]string{"a"}, "db.logs")
	assert.Contains(t, one.Text, `Ad hoc filter "a" was not applied: db.logs has no such column.`)

	two := skipNotice([]string{"a", "b"}, "db.logs")
	assert.Contains(t, two.Text, `Ad hoc filters "a", "b" were not applied`)

	seven := skipNotice([]string{"a", "b", "c", "d", "e", "f", "g"}, "db.logs")
	assert.Contains(t, seven.Text, `"a", "b", "c", "d", "e" and 2 more were not applied`)
	assert.NotContains(t, seven.Text, `"f"`)
}
