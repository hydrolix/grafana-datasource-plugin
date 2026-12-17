package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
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
			name: "scalar and IN subqueries are their own selects",
			sql: "SELECT (SELECT max(ts) FROM u) FROM t WHERE $__timeFilter(ts) " +
				"AND id IN (SELECT id FROM v WHERE $__timeFilter(ts))",
			want: []tableRead{{table: "t", filter: readsWindow}, {table: "u"}, {table: "v", filter: readsWindow}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tableReads(context.Background(), parseSelect(t, tt.sql), readsRange, nil, tsKey, noAliases)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTableReads_DateMacrosWidenToWholeDays(t *testing.T) {
	timeRange := backend.TimeRange{
		From: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC),
	}
	dayWindow := fmt.Sprintf("max_timestamp >= toDateTime(%d) AND min_timestamp <= toDateTime(%d)",
		time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC).Unix(), time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC).Unix())
	secondWindow := fmt.Sprintf("max_timestamp >= toDateTime(%d) AND min_timestamp <= toDateTime(%d)",
		timeRange.From.Unix(), timeRange.To.Unix())
	tests := []struct {
		sql  string
		want string
	}{
		{"SELECT count() FROM t WHERE $__dateFilter(ts)", dayWindow},
		{"SELECT count() FROM t WHERE $__dateTimeFilter(ts, other)", dayWindow},
		{"SELECT count() FROM t WHERE $__dateTimeFilter(ts, ts)", secondWindow},
	}
	for _, tt := range tests {
		t.Run(tt.sql, func(t *testing.T) {
			got, err := tableReads(context.Background(), parseSelect(t, tt.sql), timeRange, nil, tsKey, noAliases)
			require.NoError(t, err)
			assert.Equal(t, []tableRead{{table: "t", filter: tt.want}}, got)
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
			resolveAliases := func(context.Context, http.Header, string, string) (map[string]string, error) {
				calls++
				return map[string]string{
					"reqTimeSec": "`toStartOfDay(reqTimeSec)`",
					"hour":       "toStartOfHour(`toStartOfDay(reqTimeSec)`)",
				}, nil
			}
			got, err := tableReads(context.Background(), parseSelect(t, tt.sql), readsRange, nil, summaryKey, resolveAliases)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantCalls, calls)
		})
	}
}

func TestTableReads_AliasLookupErrorIsReturned(t *testing.T) {
	denied := errors.New("denied")
	resolveAliases := func(context.Context, http.Header, string, string) (map[string]string, error) { return nil, denied }

	_, err := tableReads(context.Background(), parseSelect(t, "SELECT * FROM t WHERE $__timeFilter(day)"),
		readsRange, nil, tsKey, resolveAliases)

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
			_, err := tableReads(context.Background(), parseSelect(t, sql), readsRange, nil, tsKey, noAliases)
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
				readsRange, nil, tt.pk, noAliases)
			assert.ErrorIs(t, err, tt.wantErr)
			if tt.wantErr == lookupFailed {
				assert.NotErrorIs(t, err, errUnestimable)
			}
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
		return map[string]string{"day": "ts"}, nil
	}
	sql := "SELECT * FROM t WHERE $__timeFilter(day) UNION ALL SELECT * FROM t WHERE $__timeFilter(day) " +
		"UNION ALL SELECT * FROM u WHERE $__timeFilter(day)"

	got, err := tableReads(context.Background(), parseSelect(t, sql), readsRange, nil, resolvePK, resolveAliases)

	require.NoError(t, err)
	assert.Len(t, got, 3)
	assert.Equal(t, map[string]int{"t": 1, "u": 1}, pkCalls)
	assert.Equal(t, map[string]int{"t": 1, "u": 1}, aliasCalls)
}
