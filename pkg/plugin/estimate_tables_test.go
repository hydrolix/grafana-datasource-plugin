package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/hydrolix/plugin/pkg/plugin/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readsRange is the dashboard range the table-read tests use: 1000.4s to 2000.6s.
var readsRange = backend.TimeRange{
	From: time.Unix(1000, 400_000_000).UTC(),
	To:   time.Unix(2000, 600_000_000).UTC(),
}

// readsWindow is readsRange widened to whole seconds.
const readsWindow = "max_timestamp >= toDateTime(1000) AND min_timestamp <= toDateTime(2001)"

func tsKey(context.Context, http.Header, string, string) (string, error) { return "ts", nil }

func noColumns(context.Context, http.Header, string, string) (tableColumns, error) {
	return tableColumns{}, nil
}

func TestTableReads(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		want []tableRead
	}{
		{
			name: "time macro on the key",
			sql:  "SELECT count() FROM t WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "time macro qualified by the table alias",
			sql:  "SELECT count() FROM db.t AS x WHERE x.status = 200 AND $__timeFilter(x.ts)",
			want: []tableRead{{database: "db", table: "t", filter: readsWindow}},
		},
		{
			name: "time macro qualified by the table name",
			sql:  "SELECT count() FROM db.t WHERE $__timeFilter(t.ts)",
			want: []tableRead{{database: "db", table: "t", filter: readsWindow}},
		},
		{
			name: "millisecond macro in PREWHERE",
			sql:  "SELECT count() FROM t PREWHERE $__timeFilter_ms(ts) WHERE status = 200",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "argumentless macro filters the key",
			sql:  "SELECT count() FROM t WHERE $__timeFilter",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "macro with empty parentheses filters the key",
			sql:  "SELECT count() FROM t WHERE $__timeFilter()",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "dateTimeFilter on the key",
			sql:  "SELECT count() FROM t WHERE $__dt(day, ts)",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "macro on another column reads the whole table",
			sql:  "SELECT count() FROM t WHERE $__timeFilter(other)",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "macro qualified by another name reads the whole table",
			sql:  "SELECT count() FROM t WHERE $__timeFilter(u.ts)",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "macro on a SELECT alias reusing the key name reads the whole table",
			sql:  "SELECT toStartOfDay(ts) AS ts, count() FROM db.t WHERE $__timeFilter(ts) GROUP BY ts",
			want: []tableRead{{database: "db", table: "t"}},
		},
		{
			name: "macro on a WITH alias reusing the key name reads the whole table",
			sql:  "WITH toStartOfDay(ts) AS ts SELECT count() FROM t WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "macro on an inline alias reusing the key name reads the whole table",
			sql:  "SELECT count(), (toStartOfDay(ts) AS ts) + 1 FROM t WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "macro on an ORDER BY alias reusing the key name reads the whole table",
			sql:  "SELECT v FROM db.t WHERE $__timeFilter(ts) ORDER BY toStartOfDay(ts) AS ts",
			want: []tableRead{{database: "db", table: "t"}},
		},
		{
			name: "macro on a window ORDER BY alias reusing the key name reads the whole table",
			sql:  "SELECT v, row_number() OVER (ORDER BY toStartOfDay(ts) AS ts) FROM t WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "key aliased to itself in ORDER BY",
			sql:  "SELECT v FROM t WHERE $__timeFilter(ts) ORDER BY ts AS ts",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "argumentless macro under an alias of the key name reads the whole table",
			sql:  "SELECT toStartOfDay(ts) AS ts FROM t WHERE $__timeFilter",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "alias reusing the key name in another SELECT reads the whole table",
			sql:  "SELECT * FROM t WHERE $__timeFilter(ts) UNION ALL SELECT toStartOfDay(ts) AS ts FROM u",
			want: []tableRead{{table: "t"}, {table: "u"}},
		},
		{
			name: "qualified macro under an alias of the key name",
			sql:  "SELECT toStartOfDay(ts) AS ts FROM t WHERE $__timeFilter(t.ts)",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "key aliased to itself",
			sql:  "SELECT ts AS ts, count() FROM t WHERE $__timeFilter(ts) GROUP BY ts",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "table alias named like the key",
			sql:  "SELECT count() FROM t AS ts WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "hard-coded range reads the whole table",
			sql:  "SELECT count() FROM t WHERE ts > now() - INTERVAL 30 DAY",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "macro inside OR reads the whole table",
			sql:  "SELECT count() FROM t WHERE $__timeFilter(ts) OR status = 500",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "macro only in the outer query of a WITH alias",
			sql:  "WITH c AS (SELECT * FROM t) SELECT count() FROM c WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "macro only in the outer query of a subquery",
			sql:  "SELECT count() FROM (SELECT * FROM t) WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "macro inside the WITH alias body",
			sql:  "WITH c AS (SELECT * FROM t WHERE $__timeFilter(ts)) SELECT count() FROM c",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "WITH alias read twice runs twice",
			sql:  "WITH c AS (SELECT * FROM t WHERE $__timeFilter(ts)) SELECT * FROM c UNION ALL SELECT * FROM c",
			want: []tableRead{{table: "t", filter: readsWindow}, {table: "t", filter: readsWindow}},
		},
		{
			name: "unread WITH alias reads nothing",
			sql:  "WITH c AS (SELECT * FROM u) SELECT count() FROM t WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t", filter: readsWindow}},
		},
		{
			name: "WITH alias reading an earlier one",
			sql:  "WITH a AS (SELECT * FROM t), b AS (SELECT * FROM a) SELECT count() FROM b",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "UNION ALL of two bounded selects",
			sql:  "SELECT ts FROM t WHERE $__timeFilter(ts) UNION ALL SELECT ts FROM db.u WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "t", filter: readsWindow}, {database: "db", table: "u", filter: readsWindow}},
		},
		{
			name: "EXCEPT branch counts once",
			sql:  "SELECT ts FROM t EXCEPT SELECT ts FROM u",
			want: []tableRead{{table: "t"}, {table: "u"}},
		},
		{
			name: "scalar WITH subquery is its own select",
			sql:  "WITH (SELECT max(ts) FROM u) AS m SELECT count() FROM t WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "u"}, {table: "t", filter: readsWindow}},
		},
		{
			name: "scalar WITH subquery named like the key shadows it",
			sql:  "WITH (SELECT max(ts) FROM u) AS ts SELECT count() FROM t WHERE $__timeFilter(ts)",
			want: []tableRead{{table: "u"}, {table: "t"}},
		},
		{
			name: "scalar and IN subqueries are their own selects",
			sql: "SELECT (SELECT max(ts) FROM u) FROM t WHERE $__timeFilter(ts) " +
				"AND id IN (SELECT id FROM v WHERE $__timeFilter(ts))",
			want: []tableRead{{table: "t", filter: readsWindow}, {table: "u"}, {table: "v", filter: readsWindow}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tableReads(context.Background(), parseSelect(t, tt.sql), readsRange, nil, tsKey, noColumns)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTableReads_DateMacrosWidenByTwoDays(t *testing.T) {
	zone := time.FixedZone("UTC+14", 14*60*60)
	tests := []struct {
		name     string
		location *time.Location
	}{
		{"UTC", time.UTC},
		{"UTC+14", zone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			timeRange := backend.TimeRange{
				From: time.Date(2026, 12, 16, 10, 0, 0, 0, tt.location),
				To:   time.Date(2026, 12, 17, 3, 0, 0, 0, tt.location),
			}
			dayWindow := fmt.Sprintf("max_timestamp >= toDateTime(%d) AND min_timestamp <= toDateTime(%d)",
				time.Date(2026, 12, 14, 0, 0, 0, 0, tt.location).Unix(), time.Date(2026, 12, 20, 0, 0, 0, 0, tt.location).Unix())
			secondWindow := fmt.Sprintf("max_timestamp >= toDateTime(%d) AND min_timestamp <= toDateTime(%d)",
				timeRange.From.Unix(), timeRange.To.Unix())
			for sql, want := range map[string]string{
				"SELECT count() FROM t WHERE $__dateFilter(ts)":            dayWindow,
				"SELECT count() FROM t WHERE $__dateTimeFilter(ts, other)": dayWindow,
				"SELECT count() FROM t WHERE $__dateTimeFilter(ts, ts)":    secondWindow,
			} {
				got, err := tableReads(context.Background(), parseSelect(t, sql), timeRange, nil, tsKey, noColumns)
				require.NoError(t, err)
				assert.Equal(t, []tableRead{{table: "t", filter: want}}, got, sql)
			}
		})
	}
}

func TestTableReads_SummaryTableKeyAlias(t *testing.T) {
	summaryKey := func(context.Context, http.Header, string, string) (string, error) {
		return "`toStartOfDay(reqTimeSec)`", nil
	}
	tests := []struct {
		name      string
		sql       string
		wantCalls int
		want      []tableRead
	}{
		{
			name:      "macro on the identity alias",
			sql:       "SELECT count() FROM summary WHERE $__timeFilter(reqTimeSec)",
			wantCalls: 1,
			want:      []tableRead{{table: "summary", filter: readsWindow}},
		},
		{
			name:      "macro on the key column itself needs no aliases",
			sql:       "SELECT count() FROM summary WHERE $__timeFilter(`toStartOfDay(reqTimeSec)`)",
			wantCalls: 0,
			want:      []tableRead{{table: "summary", filter: readsWindow}},
		},
		{
			name:      "identity alias name redefined in the SELECT",
			sql:       "SELECT toStartOfHour(reqTimeSec) AS reqTimeSec FROM summary WHERE $__timeFilter(reqTimeSec)",
			wantCalls: 0,
			want:      []tableRead{{table: "summary"}},
		},
		{
			name:      "macro on an alias of another expression",
			sql:       "SELECT count() FROM summary WHERE $__timeFilter(hour)",
			wantCalls: 1,
			want:      []tableRead{{table: "summary"}},
		},
		{
			name:      "no macro looks nothing up",
			sql:       "SELECT count() FROM summary WHERE reqTimeSec > now()",
			wantCalls: 0,
			want:      []tableRead{{table: "summary"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			resolveColumns := func(context.Context, http.Header, string, string) (tableColumns, error) {
				calls++
				return tableColumns{
					types: map[string]string{
						"toStartOfDay(reqTimeSec)": "DateTime",
						"reqTimeSec":               "DateTime",
						"hour":                     "DateTime",
					},
					aliases: map[string]string{
						"reqTimeSec": "`toStartOfDay(reqTimeSec)`",
						"hour":       "toStartOfHour(`toStartOfDay(reqTimeSec)`)",
					},
				}, nil
			}
			got, err := tableReads(context.Background(), parseSelect(t, tt.sql), readsRange, nil, summaryKey, resolveColumns)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantCalls, calls)
		})
	}
}

func TestTableReads_IdentityAliasType(t *testing.T) {
	keyAliasOfType := func(aliasType string) columnResolver {
		return func(context.Context, http.Header, string, string) (tableColumns, error) {
			return tableColumns{
				types:   map[string]string{"ts": "DateTime", "alias": aliasType},
				aliases: map[string]string{"alias": "ts"},
			}, nil
		}
	}
	dayWindow := catalogWindow(readsRange, true)
	tests := []struct {
		aliasType string
		want      string
	}{
		{"DateTime", readsWindow},
		{"Date", dayWindow},
		{"Date32", dayWindow},
		{"Nullable(Date)", dayWindow},
		{"LowCardinality(Nullable(Date32))", dayWindow},
		{"DateTime64(3)", ""},
		{"Nullable(DateTime)", ""},
		{"UInt32", ""},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.aliasType, func(t *testing.T) {
			got, err := tableReads(context.Background(), parseSelect(t, "SELECT count() FROM t WHERE $__timeFilter(alias)"),
				readsRange, nil, tsKey, keyAliasOfType(tt.aliasType))
			require.NoError(t, err)
			assert.Equal(t, []tableRead{{table: "t", filter: tt.want}}, got)
		})
	}
}

func TestTableReads_AliasOfUnknownKeyTypeIsNoBound(t *testing.T) {
	resolveColumns := func(context.Context, http.Header, string, string) (tableColumns, error) {
		return tableColumns{types: map[string]string{"alias": ""}, aliases: map[string]string{"alias": "ts"}}, nil
	}

	got, err := tableReads(context.Background(), parseSelect(t, "SELECT count() FROM t WHERE $__timeFilter(alias)"),
		readsRange, nil, tsKey, resolveColumns)

	require.NoError(t, err)
	assert.Equal(t, []tableRead{{table: "t"}}, got)
}

func TestTableReads_AliasLookupErrorIsReturned(t *testing.T) {
	denied := errors.New("denied")
	resolveColumns := func(context.Context, http.Header, string, string) (tableColumns, error) {
		return tableColumns{}, denied
	}

	_, err := tableReads(context.Background(), parseSelect(t, "SELECT * FROM t WHERE $__timeFilter(day)"),
		readsRange, nil, tsKey, resolveColumns)

	assert.ErrorIs(t, err, denied)
}

func TestTableReads_Unestimable(t *testing.T) {
	for _, sql := range []string{
		"SELECT * FROM a JOIN b ON a.id = b.id WHERE $__timeFilter(a.ts)",
		"SELECT * FROM a LEFT JOIN b USING id",
		"SELECT * FROM a, b",
		"SELECT * FROM a ARRAY JOIN tags",
		"SELECT * FROM numbers(10)",
		"SELECT * FROM (SELECT * FROM a JOIN b ON a.id = b.id)",
		"SELECT * FROM system.tables",
		"SELECT * FROM information_schema.tables",
		"SELECT * FROM `t#.catalog`",
		"SELECT * FROM `db#x`.t",
		"SELECT * FROM t WHERE id IN db.u",
		"SELECT * FROM t WHERE id NOT IN u",
		"SELECT * FROM t WHERE globalIn(id, u)",
		"SELECT * FROM t WHERE id IN c",
		"SELECT dictGet('dict', 'name', id) FROM t",
		"SELECT joinGet('j', 'name', id) FROM t",
		"SELECT * FROM t WHERE dictHas('dict', id)",
		"SELECT 1",
		"WITH c AS (SELECT * FROM t) SELECT 1",
		"SELECT * FROM (WITH c AS (SELECT * FROM t) SELECT * FROM c) UNION ALL SELECT * FROM c",
		"WITH c AS (SELECT * FROM c) SELECT * FROM c",
		"WITH a AS (SELECT * FROM b), b AS (SELECT * FROM t) SELECT * FROM a",
	} {
		t.Run(sql, func(t *testing.T) {
			_, err := tableReads(context.Background(), parseSelect(t, sql), readsRange, nil, tsKey, noColumns)
			assert.ErrorIs(t, err, errUnestimable)
		})
	}
}

func TestTableReads_PrimaryKey(t *testing.T) {
	lookupFailed := errors.New("lookup failed")
	tests := []struct {
		name    string
		pk      pkResolver
		wantErr error
	}{
		{
			name:    "not found",
			pk:      func(context.Context, http.Header, string, string) (string, error) { return "", ErrPrimaryKeyNotFound },
			wantErr: errUnestimable,
		},
		{
			name:    "keyless",
			pk:      func(context.Context, http.Header, string, string) (string, error) { return "", nil },
			wantErr: errUnestimable,
		},
		{
			name: "leading expression",
			pk: func(context.Context, http.Header, string, string) (string, error) {
				return "toStartOfHour(ts), id", nil
			},
			wantErr: errUnestimable,
		},
		{
			name:    "lookup error",
			pk:      func(context.Context, http.Header, string, string) (string, error) { return "", lookupFailed },
			wantErr: lookupFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tableReads(context.Background(), parseSelect(t, "SELECT * FROM t WHERE $__timeFilter(ts)"),
				readsRange, nil, tt.pk, noColumns)
			assert.ErrorIs(t, err, tt.wantErr)
			if tt.wantErr == lookupFailed {
				assert.NotErrorIs(t, err, errUnestimable)
			}
		})
	}
}

func TestTableReads_LooksAliasesUpOncePerTable(t *testing.T) {
	aliasCalls := map[string]int{}
	resolveColumns := func(_ context.Context, _ http.Header, _ string, table string) (tableColumns, error) {
		aliasCalls[table]++
		return tableColumns{
			types:   map[string]string{"ts": "DateTime", "day": "DateTime"},
			aliases: map[string]string{"day": "ts"},
		}, nil
	}
	sql := "SELECT * FROM t WHERE $__timeFilter(day) UNION ALL SELECT * FROM t WHERE $__timeFilter(day) " +
		"UNION ALL SELECT * FROM u WHERE $__timeFilter(day)"

	got, err := tableReads(context.Background(), parseSelect(t, sql), readsRange, nil, tsKey, resolveColumns)

	require.NoError(t, err)
	assert.Equal(t, []tableRead{
		{table: "t", filter: readsWindow}, {table: "t", filter: readsWindow}, {table: "u", filter: readsWindow},
	}, got)
	assert.Equal(t, map[string]int{"t": 1, "u": 1}, aliasCalls)
}

func TestTableReads_SelectRunsCap(t *testing.T) {
	definitions := []string{"c0 AS (SELECT * FROM t WHERE $__timeFilter(ts))"}
	for level := 1; level <= 11; level++ {
		definitions = append(definitions, fmt.Sprintf("c%d AS (SELECT * FROM c%d UNION ALL SELECT * FROM c%d)", level, level-1, level-1))
	}
	sql := "WITH " + strings.Join(definitions, ", ") + " SELECT count() FROM c11"

	start := time.Now()
	_, err := tableReads(context.Background(), parseSelect(t, sql), readsRange, nil, tsKey, noColumns)

	assert.ErrorIs(t, err, errUnestimable)
	assert.Less(t, time.Since(start), time.Second)
}

var (
	dateTimeLiteral   = regexp.MustCompile(`toDateTime\((-?\d+)\)`)
	dateTime64Literal = regexp.MustCompile(`fromUnixTimestamp64Milli\((-?\d+)\)`)
	dateLiteral       = regexp.MustCompile(`toDate\('(\d{4}-\d{2}-\d{2})'\)`)
)

// literalBounds returns the earliest and latest instant each time literal in
// sql can match. A Date matches its whole day in any timezone from UTC-12 to
// UTC+14.
func literalBounds(t *testing.T, sql string) (earliest, latest []time.Time) {
	t.Helper()
	for _, match := range dateTimeLiteral.FindAllStringSubmatch(sql, -1) {
		seconds, err := strconv.ParseInt(match[1], 10, 64)
		require.NoError(t, err)
		earliest, latest = append(earliest, time.Unix(seconds, 0)), append(latest, time.Unix(seconds, 0))
	}
	for _, match := range dateTime64Literal.FindAllStringSubmatch(sql, -1) {
		millis, err := strconv.ParseInt(match[1], 10, 64)
		require.NoError(t, err)
		earliest, latest = append(earliest, time.UnixMilli(millis)), append(latest, time.UnixMilli(millis))
	}
	for _, match := range dateLiteral.FindAllStringSubmatch(sql, -1) {
		day, err := time.Parse("2006-01-02", match[1])
		require.NoError(t, err)
		earliest, latest = append(earliest, day.Add(-14*time.Hour)), append(latest, day.AddDate(0, 0, 1).Add(12*time.Hour))
	}
	return earliest, latest
}

var catalogWindowBounds = regexp.MustCompile(`^max_timestamp >= toDateTime\((-?\d+)\) AND min_timestamp <= toDateTime\((-?\d+)\)$`)

// The catalog window must contain every bound the expanded macro compares the
// key with, or the estimate undercounts.
func TestTableReads_WindowContainsTheExpandedMacro(t *testing.T) {
	zone := time.FixedZone("UTC-11", -11*60*60)
	tests := []struct {
		sql, keyColumn string
	}{
		{"SELECT count() FROM t WHERE $__timeFilter(ts)", "ts"},
		{"SELECT count() FROM t WHERE $__timeFilter_ms(ts)", "ts"},
		{"SELECT count() FROM t WHERE $__timeFilter", "ts"},
		{"SELECT count() FROM t WHERE $__dateFilter(d)", "d"},
		{"SELECT count() FROM t WHERE $__dt(d, ts)", "ts"},
		{"SELECT count() FROM t WHERE $__dt(d, ts)", "d"},
	}
	for _, location := range []*time.Location{time.UTC, zone} {
		timeRange := backend.TimeRange{
			From: time.Date(2026, 12, 16, 10, 0, 0, 400_000_000, location),
			To:   time.Date(2026, 12, 16, 23, 59, 59, 700_000_000, location),
		}
		for _, round := range []string{"", "1m", "1h"} {
			for _, tt := range tests {
				name := fmt.Sprintf("%s/%s/round %q/key %s", location, tt.sql, round, tt.keyColumn)
				t.Run(name, func(t *testing.T) {
					fixture := &estimateFixture{pk: tt.keyColumn}
					interpolator := newTestEstimator(fixture).interpolator
					query := models.HdxQuery{RawSQL: tt.sql, TimeRange: timeRange, Round: round}
					resolveKey := func(context.Context, http.Header, string, string) (string, error) { return tt.keyColumn, nil }

					reads, err := tableReads(context.Background(), parseSelect(t, tt.sql), interpolator.macroTimeRange(&query), nil, resolveKey, noColumns)
					require.NoError(t, err)
					require.Len(t, reads, 1)
					window := catalogWindowBounds.FindStringSubmatch(reads[0].filter)
					require.NotNil(t, window, reads[0].filter)
					windowFrom, err := strconv.ParseInt(window[1], 10, 64)
					require.NoError(t, err)
					windowTo, err := strconv.ParseInt(window[2], 10, 64)
					require.NoError(t, err)

					expanded, err := interpolator.interpolate(context.Background(), &query)
					require.NoError(t, err)
					otherColumnLiteral := dateLiteral
					if tt.keyColumn != "ts" {
						otherColumnLiteral = dateTimeLiteral
					}
					earliest, latest := literalBounds(t, otherColumnLiteral.ReplaceAllString(expanded, ""))
					require.NotEmpty(t, earliest, expanded)
					for _, bound := range earliest {
						assert.LessOrEqual(t, windowFrom*1000, bound.UnixMilli(), "lower bound %s of %s", bound.UTC(), expanded)
					}
					for _, bound := range latest {
						assert.GreaterOrEqual(t, windowTo*1000, bound.UnixMilli(), "upper bound %s of %s", bound.UTC(), expanded)
					}
				})
			}
		}
	}
}
