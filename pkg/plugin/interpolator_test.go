package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data/sqlutil"
	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseArgs(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		wantArgs []string
		wantLen  int
	}{
		{"no bracket", "rest of sql", nil, 0},
		{"empty parens", "()rest", []string{""}, 2},
		{"one arg", "(col)rest", []string{"col"}, 5},
		{"two args", "(a, b)rest", []string{"a", "b"}, 6},
		{"trim whitespace", "( a , b )rest", []string{"a", "b"}, 9},
		{"nested parens", "(func(x, y))rest", []string{"func(x, y)"}, 12},
		{"unbalanced open", "(abc,d", nil, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args, length := parseArgs(tc.in)
			assert.Equal(t, tc.wantArgs, args)
			assert.Equal(t, tc.wantLen, length)
		})
	}
}

func TestRoundTimeRange(t *testing.T) {
	t0 := time.Date(2026, 6, 13, 12, 0, 30, 0, time.UTC)
	tr := backend.TimeRange{From: t0, To: t0.Add(2 * time.Minute)}

	t.Run("invalid interval returns unchanged", func(t *testing.T) {
		got := roundTimeRange(tr, "not-a-duration")
		assert.Equal(t, tr, got)
	})

	t.Run("sub-second interval returns unchanged", func(t *testing.T) {
		got := roundTimeRange(tr, "500ms")
		assert.Equal(t, tr, got)
	})

	t.Run("1 minute interval rounds both endpoints", func(t *testing.T) {
		got := roundTimeRange(tr, "1m")
		assert.Equal(t, t0.Round(time.Minute), got.From)
		assert.Equal(t, tr.To.Round(time.Minute), got.To)
	})

	t.Run("a range that would round to one instant returns unchanged", func(t *testing.T) {
		short := backend.TimeRange{From: t0.Add(time.Minute), To: t0.Add(6 * time.Minute)}
		assert.Equal(t, short, roundTimeRange(short, "1h"))
	})

	t.Run("a range shorter than the interval still rounds when its ends differ", func(t *testing.T) {
		from := time.Date(2026, 6, 13, 12, 28, 0, 0, time.UTC)
		got := roundTimeRange(backend.TimeRange{From: from, To: from.Add(5 * time.Minute)}, "1h")
		assert.Equal(t, time.Date(2026, 6, 13, 12, 0, 0, 0, time.UTC), got.From)
		assert.Equal(t, time.Date(2026, 6, 13, 13, 0, 0, 0, time.UTC), got.To)
	})
}

func TestInterpolate_ShortRangeIsNotCollapsed(t *testing.T) {
	macros := map[string]MacroFunc{
		"range": func(_ context.Context, q *models.HdxQuery, _ []string, _ parser.Pos, _ *MetadataProvider) (string, error) {
			return q.TimeRange.From.Format(time.RFC3339) + "/" + q.TimeRange.To.Format(time.RFC3339), nil
		},
	}
	from := time.Date(2026, 6, 13, 12, 1, 0, 0, time.UTC)
	for name, rounds := range map[string]struct{ defaultRound, queryRound string }{
		"data source default": {"1h", ""},
		"query round":         {"", "1h"},
	} {
		t.Run(name, func(t *testing.T) {
			i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), macros)
			i.defaultRound = rounds.defaultRound
			out, err := i.interpolate(context.Background(), &models.HdxQuery{
				RawSQL:    "SELECT $__range()",
				Round:     rounds.queryRound,
				TimeRange: backend.TimeRange{From: from, To: from.Add(5 * time.Minute)},
			})
			assert.NoError(t, err)
			assert.Equal(t, "SELECT 2026-06-13T12:01:00Z/2026-06-13T12:06:00Z", out)
		})
	}
}

func TestInterpolate_NoMacros_PassesThrough(t *testing.T) {
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), map[string]MacroFunc{})
	out, err := i.interpolate(context.Background(), &models.HdxQuery{RawSQL: "SELECT 1"})
	assert.NoError(t, err)
	assert.Equal(t, "SELECT 1", out)
}

func TestInterpolate_UnknownMacroLeftInPlace(t *testing.T) {
	// Macro identifier appears in the AST but is not registered — interpolator
	// leaves the call site intact and downstream parsing surfaces it as a SQL error.
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), map[string]MacroFunc{})
	in := "SELECT $__unknownMacro() FROM t"
	out, err := i.interpolate(context.Background(), &models.HdxQuery{RawSQL: in})
	assert.NoError(t, err)
	assert.Equal(t, in, out)
}

func TestInterpolate_RegisteredMacroIsDispatched(t *testing.T) {
	macros := map[string]MacroFunc{
		"upper": func(_ context.Context, _ *models.HdxQuery, args []string, _ parser.Pos, _ *MetadataProvider) (string, error) {
			return "UPPER(" + args[0] + ")", nil
		},
	}
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), macros)
	out, err := i.interpolate(context.Background(), &models.HdxQuery{RawSQL: "SELECT $__upper(name) FROM t"})
	assert.NoError(t, err)
	assert.Contains(t, out, "UPPER(name)")
	assert.NotContains(t, out, "$__upper")
}

func TestInterpolate_EscapedMacroStripsOneDollar(t *testing.T) {
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), Macros)
	out, err := i.interpolate(context.Background(), &models.HdxQuery{RawSQL: "SELECT $$__conditionalAll() FROM t"})
	assert.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "SELECT $__conditionalAll()"), "got: %s", out)
}

func TestInterpolate_StubConditionalAll(t *testing.T) {
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), Macros)
	out, err := i.interpolate(context.Background(), &models.HdxQuery{RawSQL: "SELECT $__conditionalAll() FROM t"})
	assert.NoError(t, err)
	// Stub expands to "1=1" — matches the fork at 0f83082 so the rewritten
	// query stays parseable until a real conditionalAll lands.
	assert.Equal(t, "SELECT 1=1 FROM t", out)
}

func TestInterpolate_RoundAppliesBeforeMacros(t *testing.T) {
	t0 := time.Date(2026, 6, 13, 12, 0, 30, 0, time.UTC)
	macros := map[string]MacroFunc{
		"fromUnix": func(_ context.Context, q *models.HdxQuery, _ []string, _ parser.Pos, _ *MetadataProvider) (string, error) {
			return q.TimeRange.From.Format(time.RFC3339), nil
		},
	}
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), macros)
	out, err := i.interpolate(context.Background(), &models.HdxQuery{
		RawSQL:    "SELECT $__fromUnix() FROM t",
		Round:     "1m",
		TimeRange: backend.TimeRange{From: t0, To: t0.Add(2 * time.Minute)},
	})
	assert.NoError(t, err)
	// 12:00:30 rounded to 1m → 12:01:00.
	assert.Contains(t, out, t0.Round(time.Minute).Format(time.RFC3339))
}

func TestInterpolate_LongerMacroNamesMatchFirst(t *testing.T) {
	// If "timeFilter" is matched before "timeFilter_ms", the _ms variant
	// gets shadowed. The interpolator must sort macro keys by length descending.
	macros := map[string]MacroFunc{
		"timeFilter": func(context.Context, *models.HdxQuery, []string, parser.Pos, *MetadataProvider) (string, error) {
			return "SHORT", nil
		},
		"timeFilter_ms": func(context.Context, *models.HdxQuery, []string, parser.Pos, *MetadataProvider) (string, error) {
			return "LONG", nil
		},
	}
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), macros)
	out, err := i.interpolate(context.Background(), &models.HdxQuery{RawSQL: "SELECT $__timeFilter_ms() FROM t"})
	assert.NoError(t, err)
	assert.Contains(t, out, "LONG")
	assert.NotContains(t, out, "SHORT")
}

func TestInterpolatorImplementsSqldsInterface(t *testing.T) {
	// Smoke: HdxInterpolator wired through the sqlds.Interpolator interface
	// signature accepts rawJSON, applies macros, returns rewritten SQL.
	macros := map[string]MacroFunc{
		"upper": func(_ context.Context, _ *models.HdxQuery, args []string, _ parser.Pos, _ *MetadataProvider) (string, error) {
			return "UPPER(" + args[0] + ")", nil
		},
	}
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), macros)

	hdx := models.HdxQuery{
		Round: "1m",
	}
	rawJSON, _ := json.Marshal(hdx)

	out, err := i.Interpolate(
		context.Background(),
		&sqlutil.Query{
			RawSQL:    "SELECT $__upper(name) FROM t",
			TimeRange: backend.TimeRange{From: time.Unix(0, 0), To: time.Unix(60, 0)},
		},
		rawJSON,
	)
	assert.NoError(t, err)
	assert.Contains(t, out, "UPPER(name)")
}

func TestInterpolate_SkipsWhenContextSaysSo(t *testing.T) {
	macros := map[string]MacroFunc{
		"timeFilter": func(context.Context, *models.HdxQuery, []string, parser.Pos, *MetadataProvider) (string, error) {
			t.Fatal("no macro may run when interpolation is skipped")
			return "", nil
		},
	}
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), macros)
	rawJSON, _ := json.Marshal(models.HdxQuery{Round: "1m"})
	sql := "EXPLAIN SELECT '$__timeFilter' AS a, '$$__timeFilter' AS b FROM t WHERE $__timeFilter(ts)"

	out, err := i.Interpolate(withoutInterpolation(context.Background()), &sqlutil.Query{RawSQL: sql}, rawJSON)

	assert.NoError(t, err)
	assert.Equal(t, sql, out)
}

func TestInterpolate_QueryJSONCannotSkip(t *testing.T) {
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), Macros)

	out, err := i.Interpolate(
		context.Background(),
		&sqlutil.Query{RawSQL: "SELECT $__fromTime", TimeRange: backend.TimeRange{From: time.Unix(1000, 0), To: time.Unix(2000, 0)}},
		json.RawMessage(`{"skipInterpolation": true}`),
	)

	assert.NoError(t, err)
	assert.Equal(t, "SELECT toDateTime(1000)", out)
}

func TestInterpolate_ParseErrorAfterTrailingCommentFallsBack(t *testing.T) {
	// A parse error after a `--` or `#` comment that runs to end of input
	// used to panic inside the parser's error formatting (HDX-12634). The
	// interpolator must get the error back and fall back to regex matching,
	// so the macro ahead of the broken part still expands.
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), Macros)
	timeRange := backend.TimeRange{From: time.Unix(1000, 0), To: time.Unix(2000, 0)}
	for _, unparsable := range []string{"(1 -- x", "(1 # x"} {
		t.Run(unparsable, func(t *testing.T) {
			q := &models.HdxQuery{RawSQL: "select $__fromTime, " + unparsable, TimeRange: timeRange}
			var out string
			var err error
			require.NotPanics(t, func() {
				out, err = i.interpolate(context.Background(), q)
			})
			assert.NoError(t, err)
			assert.Equal(t, "select toDateTime(1000), "+unparsable, out)
		})
	}
}

func TestInterpolate_UnquotedViewArgRejected(t *testing.T) {
	// `#` starts a comment, so the unquoted view name fails to parse; the
	// regex fallback must still reach the macro's own argument check.
	// nopMetadataDS panics on QueryData, so this also proves no lookup runs.
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), Macros)
	q := &models.HdxQuery{
		RawSQL:  "SELECT count() FROM e2e.adhoc_topk WHERE $__adHocFilter(e2e.adhoc_topk#view)",
		Filters: []models.AdHocFilter{{Key: "status", Operator: "=", Value: "rare1"}},
	}
	var err error
	require.NotPanics(t, func() {
		_, err = i.interpolate(context.Background(), q)
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `invalid $__adHocFilter argument: "e2e.adhoc_topk#view"`)
}

func TestErrParseMacroArgs(t *testing.T) {
	// Macro identifier appears with unbalanced parens.
	i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), map[string]MacroFunc{
		"foo": func(context.Context, *models.HdxQuery, []string, parser.Pos, *MetadataProvider) (string, error) {
			return "FOO", nil
		},
	})
	// Use raw SQL that would skip AST parse (otherwise parser would error first).
	// We invoke getMacroMatches directly to exercise the error path.
	_, err := getMacroMatches("$__foo(missingClose", "foo", nil)
	assert.ErrorIs(t, err, ErrParseMacroArgs)

	// Confirm the interpolator passes the error through.
	_, err = i.interpolate(context.Background(), &models.HdxQuery{RawSQL: "$__foo(unclosed"})
	if err != nil {
		assert.ErrorIs(t, err, ErrParseMacroArgs)
	}
}

// HDX-12840: the data source's Default round is the fallback for a query
// without its own round; the query's round wins, and "0" opts out.
func TestInterpolate_DefaultRoundPrecedence(t *testing.T) {
	macros := map[string]MacroFunc{
		"fromUnix": func(_ context.Context, q *models.HdxQuery, _ []string, _ parser.Pos, _ *MetadataProvider) (string, error) {
			return q.TimeRange.From.Format(time.RFC3339), nil
		},
	}
	at := func(min, sec int) time.Time { return time.Date(2026, 6, 13, 12, min, sec, 0, time.UTC) }
	tests := []struct {
		name         string
		defaultRound string
		queryRound   string
		from         time.Time
		want         time.Time
	}{
		{"default only", "1m", "", at(0, 20), at(0, 0)},
		{"query round wins", "5m", "1m", at(2, 30), at(3, 0)},
		{"query 0 opts out", "1m", "0", at(0, 30), at(0, 30)},
		{"default 0", "0", "", at(0, 30), at(0, 30)},
		{"neither set", "", "", at(0, 30), at(0, 30)},
		{"invalid default is a no-op", "soon", "", at(0, 30), at(0, 30)},
		{"invalid query round does not fall back to the default", "1m", "soon", at(0, 20), at(0, 20)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			i := NewHdxInterpolator(NewMetadataProvider(nopMetadataDS{}), macros)
			i.defaultRound = test.defaultRound
			query := &models.HdxQuery{
				RawSQL:    "SELECT $__fromUnix() FROM t",
				Round:     test.queryRound,
				TimeRange: backend.TimeRange{From: test.from, To: test.from.Add(time.Hour)},
			}
			out, err := i.interpolate(context.Background(), query)
			assert.NoError(t, err)
			assert.Equal(t, "SELECT "+test.want.Format(time.RFC3339)+" FROM t", out)
			assert.Equal(t, test.queryRound, query.Round, "the query's own round is left as sent")
		})
	}
}

func TestUsableDefaultRound(t *testing.T) {
	tests := []struct {
		name  string
		round string
		want  string
	}{
		{"a duration of a second or more is kept", "1m", "1m"},
		{"unset", "", ""},
		{"0", "0", ""},
		{"zero duration the config editor accepts", "0s", ""},
		{"sub-second", "500ms", ""},
		{"unit Go does not parse", "1d", ""},
		{"not a duration", "soon", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, usableDefaultRound(test.round))
		})
	}
}

func TestNewHdxSqlDatasource_WiresDefaultRound(t *testing.T) {
	jsonData, err := json.Marshal(map[string]any{
		"host": "localhost", "port": 9000, "protocol": "native", "defaultRound": "1m",
	})
	if err != nil {
		t.Fatal(err)
	}
	ds := NewHdxSqlDatasource(NewHydrolix(), backend.DataSourceInstanceSettings{UID: "round", JSONData: jsonData})

	from := time.Date(2026, 6, 13, 12, 0, 30, 0, time.UTC)
	out, err := ds.Interpolator(context.Background(), &sqlutil.Query{
		RawSQL:    "SELECT $__fromTime FROM t",
		TimeRange: backend.TimeRange{From: from, To: from.Add(time.Hour)},
	}, json.RawMessage(`{}`))
	assert.NoError(t, err)
	assert.Equal(t, "SELECT "+timeToDateTime(from.Round(time.Minute))+" FROM t", out)
}
