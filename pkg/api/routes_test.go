package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/data/sqlutil"
	"github.com/grafana/sqlds/v5"
	"github.com/hydrolix/plugin/pkg/plugin/cte"
	"github.com/hydrolix/plugin/pkg/plugin/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	rangeFrom = time.Date(2026, 6, 13, 12, 0, 0, 0, time.UTC)
	rangeTo   = time.Date(2026, 6, 13, 13, 0, 0, 0, time.UTC)
)

// stubInterpolator records the rawJSON it receives and returns a canned
// rewrite. Lets the Interpolate handler test assert on what the API layer
// hands to the interpolator without spinning up the real macro pipeline.
type stubInterpolator struct {
	calls    int
	gotJSON  json.RawMessage
	gotQuery *sqlutil.Query
	out      string
	err      error
}

func (s *stubInterpolator) Interpolate(_ context.Context, q *sqlutil.Query, raw json.RawMessage) (string, error) {
	s.calls++
	s.gotJSON = raw
	s.gotQuery = q
	return s.out, s.err
}

// stubValidator records the query it receives and returns a canned result.
type stubValidator struct {
	calls  int
	gotCtx context.Context
	got    models.HdxQuery
	out    models.ValidationResult
	err    error
}

func (s *stubValidator) Validate(ctx context.Context, q models.HdxQuery) (models.ValidationResult, error) {
	s.calls++
	s.gotCtx = ctx
	s.got = q
	return s.out, s.err
}

func postJSON(t *testing.T, handler http.HandlerFunc, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler(rr, req)
	return rr
}

func decodeResponse[T any](t *testing.T, rr *httptest.ResponseRecorder) Response[T] {
	t.Helper()
	body, err := io.ReadAll(rr.Body)
	require.NoError(t, err)
	var resp Response[T]
	require.NoError(t, json.Unmarshal(body, &resp))
	return resp
}

func TestAST_ValidQueryReturnsParsedExprs(t *testing.T) {
	rr := postJSON(t, AST, Request[ASTData]{Data: ASTData{Query: "SELECT 1 FROM t"}})

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "application/json", rr.Header().Get("Content-Type"))

	// AST returns []parser.Expr — round-trip via map[string]any so the
	// test stays decoupled from concrete AST node types.
	var resp Response[[]map[string]any]
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	assert.False(t, resp.Error)
	assert.NotEmpty(t, resp.Data)
}

func TestAST_InvalidJSONIsReportedAsError(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not-json"))
	rr := httptest.NewRecorder()
	AST(rr, req)

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.NotEmpty(t, resp.ErrorMessage)
}

func TestAST_InvalidSQLIsReportedAsError(t *testing.T) {
	rr := postJSON(t, AST, Request[ASTData]{Data: ASTData{Query: "SELEC FROM :: bad"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.NotEmpty(t, resp.ErrorMessage)
}

func TestInterpolate_HappyPath(t *testing.T) {
	stub := &stubInterpolator{out: "SELECT 1 AND col >= toDateTime(0) AND col <= toDateTime(60)"}
	ds := &sqlds.SQLDatasource{Interpolator: stub.Interpolate}

	body := Request[QueryData]{
		Data: QueryData{
			RawSql:   "SELECT 1 AND $__timeFilter(col)",
			Round:    "1m",
			Filters:  []models.AdHocFilter{{Key: "host", Operator: "=", Value: "prod-1"}},
			Range:    Range{From: rangeFrom, To: rangeTo},
			Interval: "30s",
		},
	}
	rr := postJSON(t, func(w http.ResponseWriter, r *http.Request) { Interpolate(ds, w, r) }, body)

	assert.Equal(t, http.StatusOK, rr.Code)
	resp := decodeResponse[string](t, rr)
	assert.False(t, resp.Error)
	assert.Equal(t, stub.out, resp.Data)

	require.Equal(t, 1, stub.calls)
	assert.Equal(t, body.Data.RawSql, stub.gotQuery.RawSQL)
	assert.Equal(t, body.Data.Range.From, stub.gotQuery.TimeRange.From)
	assert.Equal(t, body.Data.Range.To, stub.gotQuery.TimeRange.To)

	// The handler should have round-tripped the request through HdxQuery so
	// the rawJSON the interpolator sees carries the Hydrolix-only fields
	// (round, filters) plus the time range.
	var forwarded models.HdxQuery
	require.NoError(t, json.Unmarshal(stub.gotJSON, &forwarded))
	assert.Equal(t, body.Data.RawSql, forwarded.RawSQL)
	assert.Equal(t, body.Data.Round, forwarded.Round)
	assert.Equal(t, body.Data.Filters, forwarded.Filters)
}

func TestInterpolate_NilInterpolatorIsReportedAsError(t *testing.T) {
	// ds.Interpolator is now a func field. A bare &sqlds.SQLDatasource{}
	// (not built through NewHdxSqlDatasource) has a nil field; the handler
	// detects this and returns a well-formed error rather than calling a
	// nil func. In production the field is always installed, so nil here
	// signals a construction bug, not a degraded-but-valid path.
	ds := &sqlds.SQLDatasource{}

	body := Request[QueryData]{
		Data: QueryData{
			RawSql:   "SELECT 1",
			Range:    Range{From: rangeFrom, To: rangeTo},
			Interval: "30s",
		},
	}
	rr := postJSON(t, func(w http.ResponseWriter, r *http.Request) { Interpolate(ds, w, r) }, body)

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Contains(t, resp.ErrorMessage, "interpolator not configured")
}

func TestInterpolate_InvalidJSONIsReportedAsError(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not-json"))
	rr := httptest.NewRecorder()
	Interpolate(&sqlds.SQLDatasource{}, rr, req)

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.NotEmpty(t, resp.ErrorMessage)
}

func TestInterpolate_BadIntervalIsReportedAsError(t *testing.T) {
	rr := postJSON(t, func(w http.ResponseWriter, r *http.Request) { Interpolate(&sqlds.SQLDatasource{}, w, r) },
		Request[QueryData]{Data: QueryData{
			RawSql:   "SELECT 1",
			Range:    Range{From: rangeFrom, To: rangeTo},
			Interval: "not-a-duration",
		}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Contains(t, resp.ErrorMessage, "not-a-duration")
}

func TestInterpolate_InterpolatorErrorIsReported(t *testing.T) {
	stub := &stubInterpolator{err: errors.New("boom")}
	ds := &sqlds.SQLDatasource{Interpolator: stub.Interpolate}

	rr := postJSON(t, func(w http.ResponseWriter, r *http.Request) { Interpolate(ds, w, r) },
		Request[QueryData]{Data: QueryData{
			RawSql:   "SELECT 1",
			Range:    Range{From: rangeFrom, To: rangeTo},
			Interval: "30s",
		}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Equal(t, "boom", resp.ErrorMessage)
}

func TestMacroCTEs_ReturnsCTEsForKnownMacros(t *testing.T) {
	rr := postJSON(t, MacroCTEs, Request[ASTData]{Data: ASTData{Query: "SELECT $__timeFilter FROM mydb.events"}})

	assert.Equal(t, http.StatusOK, rr.Code)
	resp := decodeResponse[[]cte.CTE](t, rr)
	assert.False(t, resp.Error)
	require.Len(t, resp.Data, 1)
	got := resp.Data[0]
	assert.Equal(t, "$__timeFilter", got.Macro)
	assert.Equal(t, "events", got.Table)
	assert.Equal(t, "mydb", got.Database)
}

func TestMacroCTEs_NoMacrosYieldsEmptySet(t *testing.T) {
	rr := postJSON(t, MacroCTEs, Request[ASTData]{Data: ASTData{Query: "SELECT 1 FROM t"}})

	resp := decodeResponse[[]cte.CTE](t, rr)
	assert.False(t, resp.Error)
	assert.Empty(t, resp.Data)
}

func TestMacroCTEs_InvalidJSONIsReportedAsError(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not-json"))
	rr := httptest.NewRecorder()
	MacroCTEs(rr, req)

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.NotEmpty(t, resp.ErrorMessage)
}

func TestMacroCTEs_InvalidSQLIsReportedAsError(t *testing.T) {
	rr := postJSON(t, MacroCTEs, Request[ASTData]{Data: ASTData{Query: "SELEC FROM :: bad"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.NotEmpty(t, resp.ErrorMessage)
}

func TestRoutes_ExposesExpectedKeysAndWiresInterpolate(t *testing.T) {
	stub := &stubInterpolator{out: "rewritten"}
	ds := &sqlds.SQLDatasource{Interpolator: stub.Interpolate}

	routes := Routes(ds, &stubValidator{}, &stubEstimator{})
	assert.ElementsMatch(t, []string{"/ast", "/interpolate", "/macroCTE", "/validate", "/estimate"}, keysOf(routes))

	// Hit /interpolate through the factory-returned closure and confirm the
	// ds-bound interpolator is the one that runs.
	body, _ := json.Marshal(Request[QueryData]{Data: QueryData{
		RawSql:   "SELECT 1",
		Range:    Range{From: rangeFrom, To: rangeTo},
		Interval: "30s",
	}})
	req := httptest.NewRequest(http.MethodPost, "/interpolate", strings.NewReader(string(body)))
	rr := httptest.NewRecorder()
	routes["/interpolate"](rr, req)

	assert.Equal(t, 1, stub.calls, "interpolate closure should dispatch to ds.Interpolator")
	resp := decodeResponse[string](t, rr)
	assert.Equal(t, "rewritten", resp.Data)
}

func TestRoutes_ASTAndMacroCTEAreDirectHandlers(t *testing.T) {
	// /ast and /macroCTE are package-level functions in the map, not closures.
	// Driving them via the map exercises the wire-up the plugin's Routes call
	// installs into sqlds.CustomRoutes.
	routes := Routes(&sqlds.SQLDatasource{}, &stubValidator{}, &stubEstimator{})

	{
		body, _ := json.Marshal(Request[ASTData]{Data: ASTData{Query: "SELECT 1 FROM t"}})
		rr := httptest.NewRecorder()
		routes["/ast"](rr, httptest.NewRequest(http.MethodPost, "/ast", strings.NewReader(string(body))))
		assert.Equal(t, http.StatusOK, rr.Code)
	}
	{
		body, _ := json.Marshal(Request[ASTData]{Data: ASTData{Query: "SELECT 1 FROM t"}})
		rr := httptest.NewRecorder()
		routes["/macroCTE"](rr, httptest.NewRequest(http.MethodPost, "/macroCTE", strings.NewReader(string(body))))
		assert.Equal(t, http.StatusOK, rr.Code)
	}
}

func TestValidate_HappyPathForwardsQueryAndReturnsResult(t *testing.T) {
	stub := &stubValidator{out: models.ValidationResult{Warning: "unfiltered"}}
	body := Request[QueryData]{Data: QueryData{
		RawSql:        "SELECT 1 FROM t",
		Round:         "1m",
		Filters:       []models.AdHocFilter{{Key: "host", Operator: "=", Value: "prod-1"}},
		Range:         Range{From: rangeFrom, To: rangeTo},
		Interval:      "30s",
		QuerySettings: []models.QuerySetting{{Setting: "max_threads", Value: "4"}},
	}}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer token")
	rr := httptest.NewRecorder()
	Validate(stub, rr, req)

	resp := decodeResponse[models.ValidationResult](t, rr)
	assert.False(t, resp.Error)
	assert.Equal(t, stub.out, resp.Data)

	require.Equal(t, 1, stub.calls)
	assert.Equal(t, "SELECT 1 FROM t", stub.got.RawSQL)
	assert.Equal(t, "1m", stub.got.Round)
	assert.Equal(t, body.Data.Filters, stub.got.Filters)
	assert.Equal(t, body.Data.QuerySettings, stub.got.QuerySettings)
	assert.Equal(t, 30*time.Second, stub.got.Interval)
	assert.Equal(t, rangeFrom, stub.got.TimeRange.From)
	assert.Equal(t, rangeTo, stub.got.TimeRange.To)
	assert.Equal(t, "Bearer token", stub.got.Headers.Get("Authorization"))
}

func TestValidate_BadIntervalIsReportedAsError(t *testing.T) {
	stub := &stubValidator{}
	rr := postJSON(t, func(w http.ResponseWriter, r *http.Request) { Validate(stub, w, r) },
		Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "not-a-duration"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Contains(t, resp.ErrorMessage, "not-a-duration")
	assert.Zero(t, stub.calls)
}

func TestValidate_InvalidJSONIsReportedAsError(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not-json"))
	rr := httptest.NewRecorder()
	Validate(&stubValidator{}, rr, req)

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.NotEmpty(t, resp.ErrorMessage)
}

func TestValidate_ValidatorErrorIsReportedAsError(t *testing.T) {
	stub := &stubValidator{err: context.Canceled}
	rr := postJSON(t, func(w http.ResponseWriter, r *http.Request) { Validate(stub, w, r) },
		Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "30s"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Equal(t, context.Canceled.Error(), resp.ErrorMessage)
}

type panickingValidator struct{}

func (panickingValidator) Validate(context.Context, models.HdxQuery) (models.ValidationResult, error) {
	panic("boom")
}

func TestValidate_PanicIsReportedAsError(t *testing.T) {
	rr := postJSON(t, func(w http.ResponseWriter, r *http.Request) { Validate(panickingValidator{}, w, r) },
		Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "30s"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Equal(t, "internal error while validating query: boom", resp.ErrorMessage)
}

func TestValidate_MissingValidatorIsReportedAsError(t *testing.T) {
	rr := postJSON(t, func(w http.ResponseWriter, r *http.Request) { Validate(nil, w, r) },
		Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "30s"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Equal(t, "query validation is not configured", resp.ErrorMessage)
}

func TestRoutes_WiresValidate(t *testing.T) {
	stub := &stubValidator{}
	routes := Routes(&sqlds.SQLDatasource{}, stub, &stubEstimator{})

	body, _ := json.Marshal(Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "30s"}})
	rr := httptest.NewRecorder()
	routes["/validate"](rr, httptest.NewRequest(http.MethodPost, "/validate", strings.NewReader(string(body))))

	assert.Equal(t, 1, stub.calls, "validate closure should dispatch to the injected Validator")
	resp := decodeResponse[models.ValidationResult](t, rr)
	assert.False(t, resp.Error)
}

func keysOf(m map[string]func(http.ResponseWriter, *http.Request)) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

type stubEstimator struct {
	calls int
	got   models.HdxQuery
	out   models.EstimateResult
	err   error
}

func (stub *stubEstimator) Estimate(_ context.Context, query models.HdxQuery) (models.EstimateResult, error) {
	stub.calls++
	stub.got = query
	return stub.out, stub.err
}

type panickingEstimator struct{}

func (panickingEstimator) Estimate(context.Context, models.HdxQuery) (models.EstimateResult, error) {
	panic("boom")
}

func estimateHandler(estimator Estimator) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) { Estimate(estimator, writer, request) }
}

func TestEstimate_HappyPathForwardsQueryAndReturnsResult(t *testing.T) {
	stub := &stubEstimator{out: models.EstimateResult{Rows: 10, Partitions: 2, Bytes: 4096}}
	body := Request[QueryData]{Data: QueryData{
		RawSql:        "SELECT 1 FROM t",
		Round:         "1m",
		Filters:       []models.AdHocFilter{{Key: "host", Operator: "=", Value: "prod-1"}},
		Range:         Range{From: rangeFrom, To: rangeTo},
		Interval:      "30s",
		QuerySettings: []models.QuerySetting{{Setting: "max_threads", Value: "4"}},
	}}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer token")
	rr := httptest.NewRecorder()
	Estimate(stub, rr, req)

	resp := decodeResponse[models.EstimateResult](t, rr)
	assert.False(t, resp.Error)
	assert.Equal(t, stub.out, resp.Data)

	require.Equal(t, 1, stub.calls)
	assert.Equal(t, "SELECT 1 FROM t", stub.got.RawSQL)
	assert.Equal(t, "1m", stub.got.Round)
	assert.Equal(t, body.Data.Filters, stub.got.Filters)
	assert.Equal(t, body.Data.QuerySettings, stub.got.QuerySettings)
	assert.Equal(t, 30*time.Second, stub.got.Interval)
	assert.Equal(t, rangeFrom, stub.got.TimeRange.From)
	assert.Equal(t, rangeTo, stub.got.TimeRange.To)
	assert.Equal(t, "Bearer token", stub.got.Headers.Get("Authorization"))
}

func TestEstimate_BadIntervalIsReportedAsError(t *testing.T) {
	stub := &stubEstimator{}
	rr := postJSON(t, estimateHandler(stub),
		Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "not-a-duration"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Contains(t, resp.ErrorMessage, "not-a-duration")
	assert.Zero(t, stub.calls)
}

func TestEstimate_InvalidJSONIsReportedAsError(t *testing.T) {
	rr := httptest.NewRecorder()
	Estimate(&stubEstimator{}, rr, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not-json")))

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.NotEmpty(t, resp.ErrorMessage)
}

func TestEstimate_EstimatorErrorIsReportedAsError(t *testing.T) {
	rr := postJSON(t, estimateHandler(&stubEstimator{err: context.Canceled}),
		Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "30s"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Equal(t, context.Canceled.Error(), resp.ErrorMessage)
}

func TestEstimate_PanicIsReportedAsError(t *testing.T) {
	rr := postJSON(t, estimateHandler(panickingEstimator{}),
		Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "30s"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Equal(t, "internal error while estimating scan: boom", resp.ErrorMessage)
}

func TestEstimate_MissingEstimatorIsReportedAsError(t *testing.T) {
	rr := postJSON(t, estimateHandler(nil),
		Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "30s"}})

	resp := decodeResponse[any](t, rr)
	assert.True(t, resp.Error)
	assert.Equal(t, "scan estimate is not configured", resp.ErrorMessage)
}

func TestRoutes_WiresEstimate(t *testing.T) {
	stub := &stubEstimator{}
	routes := Routes(&sqlds.SQLDatasource{}, &stubValidator{}, stub)

	body, _ := json.Marshal(Request[QueryData]{Data: QueryData{RawSql: "SELECT 1", Interval: "30s"}})
	rr := httptest.NewRecorder()
	routes["/estimate"](rr, httptest.NewRequest(http.MethodPost, "/estimate", strings.NewReader(string(body))))

	assert.Equal(t, 1, stub.calls, "estimate closure should dispatch to the injected Estimator")
	resp := decodeResponse[models.EstimateResult](t, rr)
	assert.False(t, resp.Error)
}
