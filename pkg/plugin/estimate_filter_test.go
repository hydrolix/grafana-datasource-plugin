package plugin

import (
	"testing"

	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// innermostSelectOn returns the last SELECT in graph order whose only source
// is the table named table.
func innermostSelectOn(t *testing.T, graph selectGraph, table string) *parser.SelectQuery {
	t.Helper()
	var found *parser.SelectQuery
	for _, sq := range graph.selects {
		if source := graph.baseTable(sq); source != nil && source.Table.Name == table {
			found = sq
		}
	}
	require.NotNil(t, found, "no SELECT reads %s", table)
	return found
}

func TestCatalogFilter(t *testing.T) {
	tsKey := keyColumns{column: "ts"}
	dayKeys := keyColumns{column: "ts", monotonic: map[string]monotonicCall{"day": {function: "toStartOfDay"}}}
	tests := []struct {
		name       string
		sql        string
		keys       keyColumns
		qualifiers []string
		joined     bool
		body       string // filter the body of this WITH alias instead of the innermost SELECT on t
		want       string
		wantErr    error
	}{
		{
			name: "lower and upper bound",
			sql:  "SELECT * FROM t WHERE ts >= toDateTime(1000) AND ts <= toDateTime(2000)",
			keys: tsKey,
			want: "(max_timestamp >= (toDateTime(1000))) AND (min_timestamp <= (toDateTime(2000)))",
		},
		{
			name: "key on the right flips the operator",
			sql:  "SELECT * FROM t WHERE toDateTime(1000) < ts",
			keys: tsKey,
			want: "(max_timestamp >= (toDateTime(1000)))",
		},
		{
			name: "equality bounds both sides",
			sql:  "SELECT * FROM t WHERE ts = toDateTime(5)",
			keys: tsKey,
			want: "(max_timestamp >= (toDateTime(5))) AND (min_timestamp <= (toDateTime(5)))",
		},
		{
			name: "double-equals bounds both sides",
			sql:  "SELECT * FROM t WHERE ts == toDateTime(5)",
			keys: tsKey,
			want: "(max_timestamp >= (toDateTime(5))) AND (min_timestamp <= (toDateTime(5)))",
		},
		{
			name: "NOT BETWEEN contributes nothing",
			sql:  "SELECT * FROM t WHERE ts NOT BETWEEN toDateTime(1) AND toDateTime(2)",
			keys: tsKey,
			want: "",
		},
		{
			name: "row-varying value contributes nothing",
			sql: "SELECT * FROM t WHERE ts >= now() - RAND() % 60 AND ts <= now() + randCanonical() " +
				"AND ts > toDateTime(rowNumberInAllBlocks()) AND ts < toDateTime(ROWNUMBERINBLOCK()) " +
				"AND ts >= toDateTime(blockNumber()) AND ts <= arrayJoin([now()]) AND ts = toDateTime(length(toString(generateUUIDv4())))",
			keys: tsKey,
			want: "",
		},
		{
			name: "between bounds both sides",
			sql:  "SELECT * FROM t WHERE ts BETWEEN now() - INTERVAL 1 DAY AND now()",
			keys: tsKey,
			want: "(max_timestamp >= (now() - INTERVAL 1 DAY)) AND (min_timestamp <= (now()))",
		},
		{
			name: "prewhere bound, unrelated where",
			sql:  "SELECT * FROM t PREWHERE ts > now() - 60 WHERE status = 200",
			keys: tsKey,
			want: "(max_timestamp >= (now() - 60))",
		},
		{
			name: "parenthesised conjuncts",
			sql:  "SELECT * FROM t WHERE (ts >= toDateTime(1) AND status = 1) AND (ts < toDateTime(2))",
			keys: tsKey,
			want: "(max_timestamp >= (toDateTime(1))) AND (min_timestamp <= (toDateTime(2)))",
		},
		{
			name: "OR contributes nothing",
			sql:  "SELECT * FROM t WHERE ts > now() - 60 OR status = 200",
			keys: tsKey,
			want: "",
		},
		{
			name: "key against a column contributes nothing",
			sql:  "SELECT * FROM t WHERE ts > other_ts",
			keys: tsKey,
			want: "",
		},
		{
			name: "subquery value contributes nothing",
			sql:  "SELECT * FROM t WHERE ts >= (SELECT max(ts) FROM other)",
			keys: tsKey,
			want: "",
		},
		{
			name: "string literal is copied verbatim",
			sql:  "SELECT * FROM t WHERE ts >= '2026-12-01 00:00:00'",
			keys: tsKey,
			want: "(max_timestamp >= ('2026-12-01 00:00:00'))",
		},
		{
			name:       "qualified by the table alias",
			sql:        "SELECT * FROM db.t AS x WHERE x.ts > now()",
			keys:       tsKey,
			qualifiers: []string{"x", "t"},
			want:       "(max_timestamp >= (now()))",
		},
		{
			name:       "qualified by another name",
			sql:        "SELECT * FROM db.t AS x WHERE y.ts > now()",
			keys:       tsKey,
			qualifiers: []string{"x", "t"},
			want:       "",
		},
		{
			name: "identity alias is the key",
			sql:  "SELECT * FROM t WHERE reqTimeSec >= toDateTime(1)",
			keys: keyColumns{column: "toStartOfDay(reqTimeSec)", identity: []string{"reqTimeSec"}},
			want: "(max_timestamp >= (toDateTime(1)))",
		},
		{
			name: "monotonic alias wraps the catalog timestamp",
			sql:  "SELECT * FROM t WHERE day >= toDate('2026-12-01')",
			keys: keyColumns{column: "ts", monotonic: map[string]monotonicCall{"day": {function: "toStartOfDay"}}},
			want: "(toStartOfDay(max_timestamp) >= (toDate('2026-12-01')))",
		},
		{
			name: "monotonic alias keeps its remaining arguments",
			sql:  "SELECT * FROM t WHERE bucket < now()",
			keys: keyColumns{column: "ts", monotonic: map[string]monotonicCall{
				"bucket": {function: "toStartOfInterval", extraArgs: []string{"INTERVAL 5 minute"}},
			}},
			want: "(toStartOfInterval(min_timestamp, INTERVAL 5 minute) <= (now()))",
		},
		{
			name:    "opaque alias is unestimable",
			sql:     "SELECT * FROM t WHERE bucket > 3",
			keys:    keyColumns{column: "ts", opaque: []string{"bucket"}},
			wantErr: errUnestimable,
		},
		{
			name: "CTE body takes its reader's bound",
			sql:  "WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE ts > now() - 60",
			keys: tsKey,
			want: "((max_timestamp >= (now() - 60)))",
		},
		{
			name:       "joined table ignores readers",
			sql:        "WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE ts > now() - 60",
			keys:       tsKey,
			qualifiers: []string{"t"},
			joined:     true,
			want:       "",
		},
		{
			name:       "joined table ignores a bare key",
			sql:        "SELECT * FROM t WHERE ts > now() - 60",
			keys:       tsKey,
			qualifiers: []string{"t"},
			joined:     true,
			want:       "",
		},
		{
			name:       "joined table takes a qualified key",
			sql:        "SELECT * FROM t WHERE t.ts > now() - 60",
			keys:       tsKey,
			qualifiers: []string{"t"},
			joined:     true,
			want:       "(max_timestamp >= (now() - 60))",
		},
		{
			name: "bound from the outermost of nested readers",
			sql:  "WITH c AS (SELECT * FROM t) SELECT * FROM (SELECT * FROM c) WHERE ts > now() - 60",
			keys: tsKey,
			want: "(((max_timestamp >= (now() - 60))))",
		},
		{
			name: "self-reading WITH alias keeps its own bound",
			sql:  "WITH t AS (SELECT * FROM t WHERE ts > now()) SELECT * FROM t WHERE ts < now() - 60",
			keys: tsKey,
			body: "t",
			want: "(max_timestamp >= (now())) AND ((min_timestamp <= (now() - 60)) OR (max_timestamp >= (now())))",
		},
		{
			name: "self-reading WITH alias bounded only by its reader",
			sql:  "WITH t AS (SELECT * FROM t) SELECT * FROM t WHERE ts > now()",
			keys: tsKey,
			body: "t",
			want: "",
		},
		{
			name: "unestimable reader after an unbounded one",
			sql: "WITH c AS (SELECT * FROM t) " +
				"SELECT * FROM c UNION ALL SELECT * FROM c WHERE bucket > 3",
			keys:    keyColumns{column: "ts", opaque: []string{"bucket"}},
			wantErr: errUnestimable,
		},
		{
			name: "one unbounded reader leaves every partition",
			sql: "WITH c AS (SELECT * FROM t) " +
				"SELECT * FROM c WHERE ts > now() - 60 UNION ALL SELECT * FROM c",
			keys: tsKey,
			want: "",
		},
		{
			name: "bounded readers widen with OR",
			sql: "WITH c AS (SELECT * FROM t) " +
				"SELECT * FROM c WHERE ts > now() - 60 UNION ALL SELECT * FROM c WHERE ts < now() - 120",
			keys: tsKey,
			want: "((max_timestamp >= (now() - 60)) OR (min_timestamp <= (now() - 120)))",
		},
		{
			name: "reader qualifying by the CTE name",
			sql:  "WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE c.ts > now() - 60",
			keys: tsKey,
			want: "((max_timestamp >= (now() - 60)))",
		},
		{
			name: "grouping body passes the key through",
			sql:  "WITH c AS (SELECT ts, count() FROM t GROUP BY ts) SELECT * FROM c WHERE ts > now() - 60",
			keys: tsKey,
			want: "((max_timestamp >= (now() - 60)))",
		},
		{
			name: "UNION ALL branch bounds the CTE it reads",
			sql:  "WITH c AS (SELECT * FROM t) SELECT * FROM u UNION ALL SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			body: "c",
			want: "((max_timestamp >= (now())))",
		},
		{
			name: "EXCEPT branch bounds the CTE it reads",
			sql:  "WITH c AS (SELECT * FROM t) SELECT * FROM u EXCEPT SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			body: "c",
			want: "((max_timestamp >= (now())))",
		},
		{
			name: "CTE also joined",
			sql: "WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE ts > now()-60 " +
				"UNION ALL SELECT * FROM c JOIN o ON c.id=o.id",
			keys: tsKey,
			want: "",
		},
		{
			name: "CTE also used with IN",
			sql: "WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE ts > now()-60 " +
				"UNION ALL SELECT * FROM o WHERE id IN c",
			keys: tsKey,
			want: "",
		},
		{
			name: "body renames another column to the key",
			sql:  "WITH c AS (SELECT other AS ts FROM t) SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "body transforms the key under its name",
			sql:  "WITH c AS (SELECT toStartOfHour(ts) AS ts FROM t) SELECT * FROM c WHERE ts <= now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "body with LIMIT",
			sql:  "WITH c AS (SELECT * FROM t ORDER BY ts DESC LIMIT 10) SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "body with a window function",
			sql:  "WITH c AS (SELECT ts, row_number() OVER (ORDER BY ts) AS n FROM t) SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "body with a window function before another item",
			sql:  "WITH c AS (SELECT row_number() OVER (ORDER BY ts) AS n, ts FROM t) SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "SELECT alias redefines the key as a monotonic call",
			sql:  "SELECT toStartOfHour(ts) AS ts FROM t WHERE ts <= now()",
			keys: tsKey,
			want: "((toStartOfHour(min_timestamp) <= (now())) OR (min_timestamp <= (now())))",
		},
		{
			name: "SELECT alias redefining the key bounds it from below by either meaning",
			sql:  "SELECT toStartOfHour(ts) AS ts FROM t WHERE ts >= toDateTime(1) SETTINGS prefer_column_name_to_alias = 1",
			keys: tsKey,
			want: "((toStartOfHour(max_timestamp) >= (toDateTime(1))) OR (max_timestamp >= (toDateTime(1))))",
		},
		{
			name: "SELECT alias redefining the key compared with a string",
			sql:  "SELECT toStartOfHour(ts) AS ts FROM t WHERE ts >= '2026-12-16 00:00:00'",
			keys: tsKey,
			want: "((toStartOfHour(max_timestamp) >= ('2026-12-16 00:00:00')) OR (max_timestamp >= ('2026-12-16 00:00:00')))",
		},
		{
			name: "SELECT alias redefining the key in another timezone",
			sql:  "SELECT toDateTime(ts, 'Asia/Tokyo') AS ts FROM t WHERE ts >= '2026-12-16 00:00:00'",
			keys: tsKey,
			want: "((toDateTime(max_timestamp, 'Asia/Tokyo') >= ('2026-12-16 00:00:00')) OR " +
				"(max_timestamp >= ('2026-12-16 00:00:00')))",
		},
		{
			name: "SELECT alias rounding the key in another timezone",
			sql:  "SELECT toStartOfDay(ts, 'Asia/Tokyo') AS ts FROM t WHERE ts >= '2026-12-16 00:00:00'",
			keys: tsKey,
			want: "((toStartOfDay(max_timestamp, 'Asia/Tokyo') >= ('2026-12-16 00:00:00')) OR " +
				"(max_timestamp >= ('2026-12-16 00:00:00')))",
		},
		{
			name: "SELECT alias redefining the key as a date in another timezone",
			sql:  "SELECT toDate(ts, 'Pacific/Kiritimati') AS ts FROM t WHERE ts >= toDate('2026-12-16')",
			keys: tsKey,
			want: "((toDate(max_timestamp, 'Pacific/Kiritimati') >= (toDate('2026-12-16'))) OR " +
				"(max_timestamp >= (toDate('2026-12-16'))))",
		},
		{
			name:       "qualified key under a SELECT alias of the same name in another timezone",
			sql:        "SELECT toDate(ts, 'Pacific/Kiritimati') AS ts FROM t WHERE t.ts <= toDateTime('2026-12-15 12:00:00', 'UTC')",
			keys:       tsKey,
			qualifiers: []string{"t"},
			want: "((toDate(min_timestamp, 'Pacific/Kiritimati') <= (toDateTime('2026-12-15 12:00:00', 'UTC'))) OR " +
				"(min_timestamp <= (toDateTime('2026-12-15 12:00:00', 'UTC'))))",
		},
		{
			name: "SELECT alias redefines an identity alias as a monotonic call",
			sql: "SELECT toStartOfInterval(reqTimeSec, INTERVAL 1 minute) AS reqTimeSec FROM t " +
				"WHERE reqTimeSec >= toDateTime(1) AND reqTimeSec <= toDateTime(2)",
			keys: keyColumns{column: "toStartOfDay(reqTimeSec)", identity: []string{"reqTimeSec"}},
			want: "((toStartOfInterval(max_timestamp, INTERVAL 1 minute) >= (toDateTime(1))) OR (max_timestamp >= (toDateTime(1)))) AND " +
				"((toStartOfInterval(min_timestamp, INTERVAL 1 minute) <= (toDateTime(2))) OR (min_timestamp <= (toDateTime(2))))",
		},
		{
			name: "SELECT alias redefines a monotonic alias as the same call",
			sql: "SELECT toStartOfDay(ts) AS day FROM t " +
				"WHERE day >= toDate('2026-12-01') AND day <= toDate('2026-12-02')",
			keys: dayKeys,
			want: "(toStartOfDay(max_timestamp) >= (toDate('2026-12-01'))) AND (toStartOfDay(min_timestamp) <= (toDate('2026-12-02')))",
		},
		{
			name: "SELECT alias redefines a monotonic alias as another call",
			sql:  "SELECT toStartOfHour(ts) AS day FROM t WHERE day >= toDateTime(1) AND day <= toDateTime(2)",
			keys: dayKeys,
			want: "((toStartOfHour(max_timestamp) >= (toDateTime(1))) OR (toStartOfDay(max_timestamp) >= (toDateTime(1)))) AND " +
				"((toStartOfHour(min_timestamp) <= (toDateTime(2))) OR (toStartOfDay(min_timestamp) <= (toDateTime(2))))",
		},
		{
			name: "SELECT alias redefines a monotonic alias as the key",
			sql:  "SELECT ts AS day FROM t WHERE day >= toDateTime(1) AND day <= toDateTime(2)",
			keys: dayKeys,
			want: "((max_timestamp >= (toDateTime(1))) OR (toStartOfDay(max_timestamp) >= (toDateTime(1)))) AND " +
				"((min_timestamp <= (toDateTime(2))) OR (toStartOfDay(min_timestamp) <= (toDateTime(2))))",
		},
		{
			name: "SELECT alias redefines an opaque alias as the key",
			sql:  "SELECT ts AS bucket FROM t WHERE bucket > now()",
			keys: keyColumns{column: "ts", opaque: []string{"bucket"}},
			want: "",
		},
		{
			name: "SELECT alias redefines the key as another column",
			sql:  "SELECT other AS ts FROM t WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "non-head set branch takes its names from the head",
			sql: "WITH c AS (SELECT ts AS a, other AS ts FROM t2 UNION ALL SELECT ts, other FROM t) " +
				"SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "body with DISTINCT ON",
			sql:  "WITH c AS (SELECT DISTINCT ON (id) * FROM t ORDER BY ts) SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "nested alias redefines the key",
			sql:  "SELECT (other AS ts) + 1 AS x FROM t WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "body grouped WITH ROLLUP",
			sql:  "WITH c AS (SELECT ts, count() FROM t GROUP BY ts WITH ROLLUP) SELECT * FROM c WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "WITH expression redefines the key",
			sql:  "WITH other AS ts SELECT * FROM t WHERE ts > now()",
			keys: tsKey,
			want: "",
		},
		{
			name: "redefinition hides the name from other SELECTs",
			sql:  "SELECT toStartOfHour(ts) AS ts FROM (SELECT ts FROM t WHERE ts >= toDateTime(1))",
			keys: tsKey,
			want: "",
		},
		{
			name: "monotonic alias over a redefined key",
			sql:  "SELECT other AS ts, toStartOfDay(ts) AS day FROM t WHERE day >= toDate('2026-12-01')",
			keys: dayKeys,
			want: "",
		},
		{
			name: "alias of a redefined key",
			sql:  "SELECT other AS ts, ts AS day FROM t WHERE day > now()",
			keys: dayKeys,
			want: "",
		},
		{
			name: "reader alias of a redefined key",
			sql:  "SELECT other AS ts, ts AS day FROM (SELECT * FROM t) WHERE day > now()",
			keys: dayKeys,
			want: "",
		},
		{
			name: "key aliased from a redefined identity alias",
			sql:  "SELECT other AS reqTimeSec, reqTimeSec AS ts FROM t WHERE ts > now()",
			keys: keyColumns{column: "ts", identity: []string{"reqTimeSec"}},
			want: "",
		},
		{
			name: "ORDER BY alias redefines the key",
			sql:  "SELECT * FROM t WHERE ts > now() ORDER BY other AS ts",
			keys: tsKey,
			want: "",
		},
		{
			name:       "qualified key under a SELECT alias of the same name, lower bound",
			sql:        "SELECT toStartOfDay(ts) AS ts FROM t WHERE t.ts > toDateTime(1)",
			keys:       tsKey,
			qualifiers: []string{"t"},
			want:       "((toStartOfDay(max_timestamp) >= (toDateTime(1))) OR (max_timestamp >= (toDateTime(1))))",
		},
		{
			name:       "qualified key under a SELECT alias of the same name, upper bound",
			sql:        "SELECT toStartOfHour(ts) AS ts FROM t WHERE t.ts <= toDateTime(2)",
			keys:       tsKey,
			qualifiers: []string{"t"},
			want:       "((toStartOfHour(min_timestamp) <= (toDateTime(2))) OR (min_timestamp <= (toDateTime(2))))",
		},
		{
			name:       "qualified key under a SELECT alias of another column",
			sql:        "SELECT other AS ts FROM t WHERE t.ts > now()",
			keys:       tsKey,
			qualifiers: []string{"t"},
			want:       "",
		},

		{
			name: "reader's qualified key ignores the reader's alias of the same name",
			sql:  "SELECT toStartOfDay(ts) AS ts FROM (SELECT * FROM t) AS c WHERE c.ts > toDateTime(1)",
			keys: tsKey,
			want: "",
		},
		{
			name: "SELECT alias keeps the key under its name",
			sql:  "SELECT ts AS ts FROM t WHERE ts > now()",
			keys: tsKey,
			want: "(max_timestamp >= (now()))",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			graph := newSelectGraph(parseSelect(t, tt.sql))
			var sq *parser.SelectQuery
			if tt.body != "" {
				sq = graph.cteBodies[tt.body]
			} else {
				sq = innermostSelectOn(t, graph, "t")
			}
			var got string
			var err error
			if tt.joined {
				got, err = graph.joinedCatalogFilter(sq, tt.keys, tt.qualifiers)
			} else {
				got, err = graph.catalogFilter(sq, tt.keys, tt.qualifiers, true)
			}
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestClassifyAliases(t *testing.T) {
	tests := []struct {
		name    string
		column  string
		aliases map[string]string
		want    keyColumns
	}{
		{
			name:    "identity",
			column:  "toStartOfDay(reqTimeSec)",
			aliases: map[string]string{"reqTimeSec": "`toStartOfDay(reqTimeSec)`"},
			want:    keyColumns{column: "toStartOfDay(reqTimeSec)", identity: []string{"reqTimeSec"}},
		},
		{
			name:    "monotonic",
			column:  "ts",
			aliases: map[string]string{"day": "toStartOfDay(ts)"},
			want:    keyColumns{column: "ts", monotonic: map[string]monotonicCall{"day": {function: "toStartOfDay"}}},
		},
		{
			name:    "monotonic with remaining arguments",
			column:  "ts",
			aliases: map[string]string{"day": "toStartOfInterval(ts, INTERVAL 5 minute)"},
			want: keyColumns{column: "ts", monotonic: map[string]monotonicCall{
				"day": {function: "toStartOfInterval", extraArgs: []string{"INTERVAL 5 minute"}},
			}},
		},
		{
			name:    "monotonic function over another column too is opaque",
			column:  "ts",
			aliases: map[string]string{"local": "toDateTime(ts, tz)"},
			want:    keyColumns{column: "ts", opaque: []string{"local"}},
		},
		{
			name:    "other function of the key is opaque",
			column:  "ts",
			aliases: map[string]string{"b": "intDiv(toUnixTimestamp(ts), 60)"},
			want:    keyColumns{column: "ts", opaque: []string{"b"}},
		},
		{
			name:    "alias of another column is ignored",
			column:  "ts",
			aliases: map[string]string{"x": "other"},
			want:    keyColumns{column: "ts"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, classifyAliases(tt.column, tt.aliases))
		})
	}
}
