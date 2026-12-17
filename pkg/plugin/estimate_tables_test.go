package plugin

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/hydrolix/plugin/pkg/plugin/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTableReads(t *testing.T) {
	tsKey := func(context.Context, http.Header, string, string) (string, error) { return "ts", nil }
	dayAlias := map[string]string{"day": "toStartOfDay(ts)"}
	tests := []struct {
		name    string
		sql     string
		pk      pkResolver
		want    []tableRead
		wantErr error
	}{
		{
			name: "single table",
			sql:  "SELECT count() FROM t WHERE ts > now() - 60",
			want: []tableRead{{table: "t", filter: "(max_timestamp >= (now() - 60))"}},
		},
		{
			name: "JOIN bounds only the qualified table",
			sql:  "SELECT * FROM db.a JOIN db.b ON a.id = b.id WHERE a.ts > now()",
			want: []tableRead{
				{database: "db", table: "a", filter: "(max_timestamp >= (now()))"},
				{database: "db", table: "b"},
			},
		},
		{
			name: "JOIN ignores a bare key",
			sql:  "SELECT * FROM a JOIN b ON a.id = b.id WHERE ts > now()",
			want: []tableRead{{table: "a"}, {table: "b"}},
		},
		{
			name: "JOIN bounds the right table",
			sql:  "SELECT * FROM a JOIN b ON a.id = b.id WHERE b.ts > now()",
			want: []tableRead{{table: "a"}, {table: "b", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "JOIN tables qualified by their aliases",
			sql:  "SELECT * FROM db.a AS x JOIN db.b y ON x.id = y.id WHERE x.ts > now() AND y.ts < now()",
			want: []tableRead{
				{database: "db", table: "a", filter: "(max_timestamp >= (now()))"},
				{database: "db", table: "b", filter: "(min_timestamp <= (now()))"},
			},
		},
		{
			name: "qualifier shared by two JOIN tables bounds neither",
			sql:  "SELECT * FROM db1.t JOIN db2.t ON db1.t.id = db2.t.id WHERE t.ts > now()",
			want: []tableRead{{database: "db1", table: "t"}, {database: "db2", table: "t"}},
		},
		{
			name: "comma join walks every table",
			sql:  "SELECT * FROM a, b JOIN c ON b.id = c.id WHERE c.ts > now()",
			want: []tableRead{{table: "a"}, {table: "b"}, {table: "c", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "JOIN table's qualified key under a SELECT alias of the same name",
			sql:  "SELECT toStartOfHour(ts) AS ts FROM a JOIN b ON a.id = b.id WHERE a.ts <= toDateTime(2)",
			want: []tableRead{
				{table: "a", filter: "((toStartOfHour(min_timestamp) <= (toDateTime(2))) OR (min_timestamp <= (toDateTime(2))))"},
				{table: "b"},
			},
		},
		{
			name: "JOIN table's qualified key under a SELECT alias of another expression",
			sql:  "SELECT intDiv(a.ts, 60) AS ts FROM a JOIN b ON a.id = b.id WHERE a.ts <= toDateTime(2)",
			want: []tableRead{{table: "a"}, {table: "b"}},
		},
		{
			name: "LEFT JOIN bounds only the left table",
			sql:  "SELECT * FROM a LEFT OUTER JOIN b ON a.id = b.id WHERE a.ts > now() AND b.ts > now()",
			want: []tableRead{{table: "a", filter: "(max_timestamp >= (now()))"}, {table: "b"}},
		},
		{
			name: "RIGHT JOIN bounds only the right table",
			sql:  "SELECT * FROM a GLOBAL ANY RIGHT JOIN b ON a.id = b.id WHERE a.ts > now() AND b.ts > now()",
			want: []tableRead{{table: "a"}, {table: "b", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "FULL JOIN bounds neither table, nor those joined before",
			sql:  "SELECT * FROM a JOIN b ON a.id = b.id FULL JOIN c ON b.id = c.id WHERE a.ts > now() AND c.ts > now()",
			want: []tableRead{{table: "a"}, {table: "b"}, {table: "c"}},
		},
		{
			name:    "comma after a JOIN ON hides a table from the parser",
			sql:     "SELECT * FROM a JOIN b ON a.id = b.id, c",
			wantErr: errUnestimable,
		},
		{
			name: "ARRAY JOIN keeps only qualified keys",
			sql:  "SELECT * FROM t ARRAY JOIN arr AS ts WHERE ts > now()",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "LEFT ARRAY JOIN with a qualified key",
			sql:  "SELECT * FROM t LEFT ARRAY JOIN arr WHERE t.ts > now()",
			want: []tableRead{{table: "t", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "JOIN subquery is read as its own SELECT",
			sql:  "SELECT * FROM (SELECT * FROM t WHERE ts > now()) AS s JOIN u ON s.id = u.id WHERE s.ts < now()",
			want: []tableRead{{table: "u"}, {table: "t", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "UNION reads the table once per branch",
			sql:  "SELECT * FROM t UNION ALL SELECT * FROM t WHERE ts > now()",
			want: []tableRead{{table: "t"}, {table: "t", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "CTE body takes its reader's bound",
			sql:  "WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE ts > now()",
			want: []tableRead{{table: "t", filter: "((max_timestamp >= (now())))"}},
		},
		{
			name: "FROM subquery takes its reader's bound",
			sql:  "SELECT * FROM (SELECT * FROM db.t) WHERE ts > now()",
			want: []tableRead{{database: "db", table: "t", filter: "((max_timestamp >= (now())))"}},
		},
		{
			name: "SETTINGS turning predicate pushdown off keeps a CTE reader's bound out",
			sql:  "WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE ts > now() SETTINGS enable_optimize_predicate_expression = 0",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "SETTINGS turning plan pushdown off keeps a subquery reader's bound out",
			sql:  "SELECT * FROM (SELECT * FROM t) WHERE ts > now() SETTINGS query_plan_filter_push_down = false",
			want: []tableRead{{table: "t"}},
		},
		{
			name: "SETTINGS turning predicate pushdown off keeps a table's own bound",
			sql:  "SELECT * FROM t WHERE ts > now() SETTINGS query_plan_filter_push_down = 0",
			want: []tableRead{{table: "t", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "SETTINGS keeping predicate pushdown on",
			sql:  "SELECT * FROM (SELECT * FROM t) WHERE ts > now() SETTINGS enable_optimize_predicate_expression = 1",
			want: []tableRead{{table: "t", filter: "((max_timestamp >= (now())))"}},
		},
		{
			name: "WITH alias body reading its own name reads the table",
			sql:  "WITH t AS (SELECT * FROM t WHERE ts > now()) SELECT * FROM t JOIN u ON t.id = u.id",
			want: []tableRead{{table: "u"}, {table: "t", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "IN a table reads it whole",
			sql:  "SELECT * FROM t WHERE ts > now() AND id IN db.u",
			want: []tableRead{{table: "t", filter: "(max_timestamp >= (now()))"}, {database: "db", table: "u"}},
		},
		{
			name: "NOT IN a table reads it whole",
			sql:  "SELECT * FROM t WHERE ts > now() AND id NOT IN u",
			want: []tableRead{{table: "t", filter: "(max_timestamp >= (now()))"}, {table: "u"}},
		},
		{
			name: "GLOBAL NOT IN a parenthesised table reads it whole",
			sql:  "SELECT * FROM t WHERE id GLOBAL NOT IN (u)",
			want: []tableRead{{table: "t"}, {table: "u"}},
		},
		{
			name: "IN a WITH alias reads its body",
			sql:  "WITH c AS (SELECT id FROM u WHERE ts > now()) SELECT * FROM t WHERE id IN c",
			want: []tableRead{{table: "t"}, {table: "u", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name: "function-form IN a table reads it whole",
			sql:  "SELECT * FROM t WHERE ts > now() AND in(id, u)",
			want: []tableRead{{table: "t", filter: "(max_timestamp >= (now()))"}, {table: "u"}},
		},
		{
			name: "GLOBAL and NULL function forms of IN",
			sql:  "SELECT * FROM t WHERE globalNotIn(id, db.u) AND nullIn(id, (v))",
			want: []tableRead{{table: "t"}, {database: "db", table: "u"}, {table: "v"}},
		},
		{
			name: "EXCEPT branches read once each",
			sql:  "SELECT * FROM t EXCEPT SELECT * FROM u EXCEPT SELECT * FROM v",
			want: []tableRead{{table: "t"}, {table: "u"}, {table: "v"}},
		},
		{
			name: "INTERSECT branch reads its IN table once",
			sql:  "SELECT * FROM t INTERSECT SELECT * FROM u WHERE id IN v",
			want: []tableRead{{table: "t"}, {table: "u"}, {table: "v"}},
		},
		{
			name: "PASTE JOIN bounds no table",
			sql:  "SELECT * FROM a PASTE JOIN b WHERE a.ts > now() AND b.ts > now()",
			want: []tableRead{{table: "a"}, {table: "b"}},
		},
		{
			name:    "IN a system table",
			sql:     "SELECT * FROM t WHERE id IN system.numbers",
			wantErr: errUnestimable,
		},
		{
			name:    "joinGet",
			sql:     "SELECT joinGet('j', 'v', id) FROM t WHERE ts > now()",
			wantErr: errUnestimable,
		},
		{
			name:    "dictGet",
			sql:     "SELECT dictGet('d', 'v', id) FROM t",
			wantErr: errUnestimable,
		},
		{
			name:    "dictHas",
			sql:     "SELECT * FROM t WHERE dictHas('d', id)",
			wantErr: errUnestimable,
		},
		{
			name: "UNION branch sees the head's WITH alias",
			sql: "WITH c AS (SELECT * FROM t) " +
				"SELECT * FROM c WHERE ts > now() UNION ALL SELECT * FROM c WHERE ts < now()",
			want: []tableRead{{table: "t", filter: "((max_timestamp >= (now())) OR (min_timestamp <= (now())))"}},
		},
		{
			name:    "WITH alias name read outside its scope",
			sql:     "SELECT * FROM (WITH c AS (SELECT * FROM t) SELECT * FROM c) AS s JOIN c ON s.id = c.id",
			wantErr: errUnestimable,
		},
		{
			name:    "WITH alias read before its definition",
			sql:     "WITH a AS (SELECT * FROM b), b AS (SELECT * FROM t) SELECT * FROM a",
			wantErr: errUnestimable,
		},
		{
			name:    "IN a WITH alias name outside its scope",
			sql:     "SELECT * FROM t WHERE id IN c AND id IN (WITH c AS (SELECT id FROM u) SELECT id FROM c)",
			wantErr: errUnestimable,
		},
		{
			name:    "table function",
			sql:     "SELECT * FROM numbers(10)",
			wantErr: errUnestimable,
		},
		{
			name:    "table function in a JOIN",
			sql:     "SELECT * FROM t JOIN numbers(10) AS n ON t.id = n.number",
			wantErr: errUnestimable,
		},
		{
			name:    "system table",
			sql:     "SELECT * FROM system.tables",
			wantErr: errUnestimable,
		},
		{
			name:    "information schema",
			sql:     "SELECT * FROM INFORMATION_SCHEMA.TABLES",
			wantErr: errUnestimable,
		},
		{
			name:    "catalog table",
			sql:     "SELECT * FROM `t#.catalog`",
			wantErr: errUnestimable,
		},
		{
			name:    "no table",
			sql:     "SELECT 1",
			wantErr: errUnestimable,
		},
		{
			name: "primary key not found",
			sql:  "SELECT * FROM t",
			pk: func(context.Context, http.Header, string, string) (string, error) {
				return "", ErrPrimaryKeyNotFound
			},
			wantErr: errUnestimable,
		},
		{
			name: "IN a table without a primary key",
			sql:  "SELECT * FROM t WHERE id IN u",
			pk: func(_ context.Context, _ http.Header, _ string, table string) (string, error) {
				if table == "u" {
					return "", ErrPrimaryKeyNotFound
				}
				return "ts", nil
			},
			wantErr: errUnestimable,
		},
		{
			name:    "empty primary key",
			sql:     "SELECT * FROM t",
			pk:      func(context.Context, http.Header, string, string) (string, error) { return "", nil },
			wantErr: errUnestimable,
		},
		{
			name: "primary key is an expression",
			sql:  "SELECT * FROM t",
			pk: func(context.Context, http.Header, string, string) (string, error) {
				return "toStartOfHour(ts), id", nil
			},
			wantErr: errUnestimable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolvePK := tt.pk
			if resolvePK == nil {
				resolvePK = tsKey
			}
			resolveAliases := func(context.Context, http.Header, string, string) (map[string]string, error) { return dayAlias, nil }
			got, err := tableReads(context.Background(), parseSelect(t, tt.sql), nil, nil, resolvePK, resolveAliases)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTableReads_PrimaryKeyLookupErrorIsReturned(t *testing.T) {
	denied := errors.New("denied")
	resolvePK := func(context.Context, http.Header, string, string) (string, error) { return "", denied }
	noAliases := func(context.Context, http.Header, string, string) (map[string]string, error) { return nil, nil }
	_, err := tableReads(context.Background(), parseSelect(t, "SELECT * FROM t"), nil, nil, resolvePK, noAliases)
	assert.ErrorIs(t, err, denied)
	assert.NotErrorIs(t, err, errUnestimable)
}

func TestTableReads_AliasLookup(t *testing.T) {
	tests := []struct {
		name      string
		sql       string
		wantCalls int
		want      []tableRead
	}{
		{
			name:      "key column alone needs no aliases",
			sql:       "SELECT * FROM t WHERE ts > now()",
			wantCalls: 0,
			want:      []tableRead{{table: "t", filter: "(max_timestamp >= (now()))"}},
		},
		{
			name:      "another column looks aliases up",
			sql:       "SELECT * FROM t WHERE day > today()",
			wantCalls: 1,
			want:      []tableRead{{table: "t", filter: "(toStartOfDay(max_timestamp) >= (today()))"}},
		},
		{
			name:      "a reader comparing another column looks aliases up",
			sql:       "WITH c AS (SELECT * FROM t) SELECT * FROM c WHERE day > today()",
			wantCalls: 1,
			want:      []tableRead{{table: "t", filter: "((toStartOfDay(max_timestamp) >= (today())))"}},
		},
		{
			name:      "JOIN table compared by qualified alias",
			sql:       "SELECT * FROM t JOIN u ON t.id = u.id WHERE u.day > today()",
			wantCalls: 1,
			want:      []tableRead{{table: "t"}, {table: "u", filter: "(toStartOfDay(max_timestamp) >= (today()))"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolvePK := func(context.Context, http.Header, string, string) (string, error) { return "ts", nil }
			calls := 0
			resolveAliases := func(context.Context, http.Header, string, string) (map[string]string, error) {
				calls++
				return map[string]string{"day": "toStartOfDay(ts)"}, nil
			}
			got, err := tableReads(context.Background(), parseSelect(t, tt.sql), nil, nil, resolvePK, resolveAliases)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantCalls, calls)
		})
	}
}

func TestTableReads_AliasLookupErrorIsReturned(t *testing.T) {
	denied := errors.New("denied")
	resolvePK := func(context.Context, http.Header, string, string) (string, error) { return "ts", nil }
	resolveAliases := func(context.Context, http.Header, string, string) (map[string]string, error) { return nil, denied }
	_, err := tableReads(context.Background(), parseSelect(t, "SELECT * FROM t WHERE day > today()"), nil, nil, resolvePK, resolveAliases)
	assert.ErrorIs(t, err, denied)
}

func TestTableReads_QuerySettingTurnsPushdownOff(t *testing.T) {
	resolvePK := func(context.Context, http.Header, string, string) (string, error) { return "ts", nil }
	noAliases := func(context.Context, http.Header, string, string) (map[string]string, error) { return nil, nil }
	for _, setting := range []string{"enable_optimize_predicate_expression", "query_plan_filter_push_down"} {
		t.Run(setting, func(t *testing.T) {
			querySettings := []models.QuerySetting{{Setting: setting, Value: "0"}}
			got, err := tableReads(context.Background(), parseSelect(t, "SELECT * FROM (SELECT * FROM t) WHERE ts > now()"),
				querySettings, nil, resolvePK, noAliases)
			require.NoError(t, err)
			assert.Equal(t, []tableRead{{table: "t"}}, got)
		})
	}
}

func TestTableReads_LooksMetadataUpOncePerTable(t *testing.T) {
	pkCalls := map[string]int{}
	aliasCalls := map[string]int{}
	resolvePK := func(_ context.Context, _ http.Header, _ string, table string) (string, error) {
		pkCalls[table]++
		return "ts", nil
	}
	resolveAliases := func(_ context.Context, _ http.Header, _ string, table string) (map[string]string, error) {
		aliasCalls[table]++
		return map[string]string{"day": "toStartOfDay(ts)"}, nil
	}
	sql := "SELECT * FROM t WHERE day > today() UNION ALL SELECT * FROM t WHERE day > today() - 1 " +
		"UNION ALL SELECT * FROM u WHERE day > today()"

	_, err := tableReads(context.Background(), parseSelect(t, sql), nil, nil, resolvePK, resolveAliases)

	require.NoError(t, err)
	assert.Equal(t, map[string]int{"t": 1, "u": 1}, pkCalls)
	assert.Equal(t, map[string]int{"t": 1, "u": 1}, aliasCalls)
}
