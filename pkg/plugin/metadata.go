package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hydrolix/plugin/pkg/identity"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/cte"
	"github.com/hydrolix/plugin/pkg/plugin/exchange"
	"github.com/jellydator/ttlcache/v3"
	"golang.org/x/sync/singleflight"
)

// PrimaryKeyQuery looks up the primary key for a (database, table) pair.
// database and table are single-quoted literals — callers MUST escape them.
const PrimaryKeyQuery = "SELECT primary_key FROM system.tables WHERE database='%s' AND table ='%s'"

var (
	// ErrPrimaryKeyNotFound is returned by QueryPK when the schema query
	// yields no rows for the requested (database, table). Like
	// ErrPrimaryKeyEmpty it carries no error source, so errors.Is is an
	// identity check; QueryPK adds the plugin classification on the wrapper.
	ErrPrimaryKeyNotFound = errors.New("primary key not found")
	// ErrPrimaryKeyEmpty is raised by getPK when the table exists but its
	// primary_key is the empty string, so a PK-lookup macro has no column to
	// expand against. Deliberately carries no error source: the SDK's
	// ErrorWithSource.Is compares only the source, so a source-wrapped
	// sentinel would make errors.Is match every error of that source. The
	// downstream classification is added on the wrapper at the return site.
	ErrPrimaryKeyEmpty = errors.New("table has no primary key")
	// ErrPKNotExposed is raised by getPK when a WITH alias or subquery
	// between the macro and its table does not select the primary-key column
	// under its own name, so the expanded macro would name a column the
	// macro's SELECT cannot see.
	ErrPKNotExposed = errors.New("primary key column is not selected")
	// ErrAdHocKeysNotFound is returned by QueryKeys when DESCRIBE yields
	// fewer than two columns (name + type) — the ad-hoc filter macro
	// needs both to operate.
	ErrAdHocKeysNotFound = backend.PluginError(errors.New("adHocFilter keys not found"))
	// errKeyLookupPanicked is what every caller of a shared column lookup
	// gets when the lookup panics. The panic value can carry the panel's SQL,
	// so it goes to the server log, not into the error. No error source on the
	// sentinel; GetKeys adds the plugin classification on the wrapper.
	errKeyLookupPanicked = errors.New("ad hoc filter column lookup failed unexpectedly")
)

// metadataDS is the narrow surface MetadataProvider needs from the wrapper.
// It mirrors the methods used to issue schema queries against the upstream
// Hydrolix cluster. *HdxSqlDatasource satisfies it; tests pass fakes.
type metadataDS interface {
	QueryData(ctx context.Context, req *backend.QueryDataRequest) (*backend.QueryDataResponse, error)
	InstanceSettings() backend.DataSourceInstanceSettings
	DefaultDatabase() string
}

// MetadataProvider caches primary-key lookups and column-type maps, per
// (forwarded identity, database, table) and (forwarded identity, CTE). The
// primary-key cache uses ttlcache with a 1-hour TTL, matching
// connectionCacheTTL. The column-type map expires sooner, and on a fixed
// schedule: see adHocKeysTTL.
//
// Schema queries are issued through ds.QueryData(...), so they use the same
// per-user connection pool, and the same connectionCacheTTL, as user-driven
// panel queries.
type MetadataProvider struct {
	ds        metadataDS
	pkCache   *ttlcache.Cache[string, string]
	keyCache  *ttlcache.Cache[string, map[string]string]
	keyFlight singleflight.Group
}

// adHocKeysTTL bounds how long a column-type map is reused, counted from the
// DESCRIBE that produced it. A Hydrolix table gains names while dashboards are
// open (a naming profile publishes `userAgent` as an alias of `UA`), and
// $__adHocFilter drops a filter whose column the map does not list, so a stale
// map returns unfiltered rows for a filter on the new name. Reads do not
// extend an entry: a dashboard that queries more often than the TTL would
// otherwise keep the first map for the life of the datasource instance. The
// frontend's key list expires on the same schedule (AD_HOC_KEYS_TTL_MS).
const adHocKeysTTL = time.Minute

// NewMetadataProvider builds a MetadataProvider with both caches initialised
// and their sweep goroutines started.
func NewMetadataProvider(ds metadataDS) *MetadataProvider {
	return newMetadataProvider(ds, adHocKeysTTL)
}

// newMetadataProvider takes the column-type map's TTL, so tests can watch an
// entry expire.
func newMetadataProvider(ds metadataDS, keysTTL time.Duration) *MetadataProvider {
	pkCache := ttlcache.New[string, string](
		ttlcache.WithTTL[string, string](time.Hour),
	)
	keyCache := ttlcache.New[string, map[string]string](
		ttlcache.WithTTL[string, map[string]string](keysTTL),
		ttlcache.WithDisableTouchOnHit[string, map[string]string](),
	)
	go pkCache.Start()
	go keyCache.Start()
	return &MetadataProvider{ds: ds, pkCache: pkCache, keyCache: keyCache}
}

// cacheScope answers the part of a metadata cache key that keeps one person's
// schema reads out of another's.
//
// These caches hold what a schema query answered, and a schema query is
// authorized like any other: in a forwarding credentials mode the user's token
// reaches the cluster on a cache MISS only. Keyed on (database, table) alone,
// the first user to look a table up serves its primary key and column types to
// every other user of the same datasource for the cache's lifetime, with the
// cluster never asked about them. That is a disclosure of schema shape — not of
// rows, but not nothing either.
//
// The scope is the forwarded token's issuer and subject: stable for a person, so
// a token refresh does not throw the cache away, and distinct between people. A mode
// that forwards no token has one credential and one legitimate view, and keeps
// sharing an entry.
func cacheScope(ctx context.Context, headers http.Header) string {
	// The context first: it is where the forwarded identity arrives
	// (`pkg/identity`). Headers are the fallback, for direct callers.
	token, _ := identity.ForwardedTokenFrom(ctx)
	if token == "" {
		token = identity.TokenOf(headers)
	}
	if token == "" {
		return ""
	}
	// Issuer-qualified: `sub` is unique per issuer only, and Grafana can run
	// several OAuth providers at once.
	if subject := exchange.IdentityOf(token); subject != "" {
		return subject
	}
	// A forwarded token whose subject cannot be read is still a distinct
	// identity. Key on a digest of it rather than let it share an entry: this
	// re-caches on every refresh, which is the right way to be wrong.
	sum := sha256.Sum256([]byte(token))
	return "d:" + hex.EncodeToString(sum[:8])
}

// scopedKey joins a scope to a cache key. An empty scope — a mode that forwards
// no identity — yields the bare key the cache has always used, so those modes
// keep sharing one entry, which is correct for one credential and one view.
// The separator cannot appear in a subject or an identifier, so two different
// (scope, key) pairs cannot collide.
func scopedKey(scope, key string) string {
	if scope == "" {
		return key
	}
	return scope + "\x00" + key
}

// GetPK returns the primary-key column name for (database, table). If
// database is empty, the wrapper's configured default database is used.
// Cache miss issues a schema query; subsequent calls within the TTL hit
// the cache.
func (p *MetadataProvider) GetPK(ctx context.Context, headers http.Header, database, table string) (string, error) {
	if database == "" {
		defaultDB, err := p.getDefaultDatabase()
		if err != nil {
			return "", err
		}
		database = defaultDB
	}
	cacheKey := scopedKey(cacheScope(ctx, headers), database+"_"+table)

	if entry := p.pkCache.Get(cacheKey); entry != nil {
		log.DefaultLogger.Debug("MetadataProvider: PK cache hit", "table", database+"_"+table)
		return entry.Value(), nil
	}

	log.DefaultLogger.Debug("MetadataProvider: PK cache miss", "table", database+"_"+table)
	pk, err := p.QueryPK(ctx, headers, database, table)
	if err != nil {
		return "", err
	}
	p.pkCache.Set(cacheKey, pk, ttlcache.DefaultTTL)
	return pk, nil
}

// keysFlightCeiling bounds a shared column lookup. The lookup runs detached
// from every caller's cancellation, so this is what stops a hung DESCRIBE from
// holding the flight open forever.
const keysFlightCeiling = 30 * time.Second

// GetKeys returns the column-name → column-type map for the given CTE or
// table reference. Cache miss issues a DESCRIBE; subsequent calls within
// the TTL hit the cache. Simultaneous misses for the same user and CTE share
// one DESCRIBE.
func (p *MetadataProvider) GetKeys(ctx context.Context, headers http.Header, cte string) (map[string]string, error) {
	cacheKey := scopedKey(cacheScope(ctx, headers), cte)

	if entry := p.keyCache.Get(cacheKey); entry != nil {
		log.DefaultLogger.Debug("MetadataProvider: keys cache hit", "cte", cte)
		return entry.Value(), nil
	}

	// Parsed on the caller's goroutine, before the lookup is shared: a bad
	// CTE fails only its own caller, and a parser panic stays where the
	// caller's recovers can catch it.
	sql, err := buildDescribeSQL(cte)
	if err != nil {
		return nil, err
	}

	// When an entry expires, every filtered panel on the dashboard misses at
	// once. Keyed on the per-user cache key, so one person's DESCRIBE never
	// answers another's.
	ch := p.keyFlight.DoChan(cacheKey, func() (result any, err error) {
		// The flight runs on singleflight's goroutine, where no upstream
		// recover reaches, and singleflight re-panics a panic where nothing
		// can catch it, ending the plugin process. MutateQueryData runs here
		// before sqlds's per-query recover does. Turn a panic into an error
		// for every waiter; it is not stored, so the next miss reads again.
		defer func() {
			if r := recover(); r != nil {
				log.DefaultLogger.Error("MetadataProvider: key lookup panicked",
					"cte", cte, "panic", r, "stack", string(debug.Stack()))
				result, err = nil, backend.PluginError(errKeyLookupPanicked)
			}
		}()
		// A caller that missed can arrive only after the flight that refilled
		// the entry has finished, which starts a new flight.
		if entry := p.keyCache.Get(cacheKey); entry != nil {
			return entry.Value(), nil
		}
		log.DefaultLogger.Debug("MetadataProvider: keys cache miss", "cte", cte)
		// Detached: the first caller's panel going away is routine and must
		// not cancel the lookup the others wait on. WithoutCancel keeps the
		// forwarded identity that rides on the context.
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keysFlightCeiling)
		defer cancel()
		keys, err := p.describeKeys(flightCtx, headers, sql)
		if err != nil {
			return nil, err
		}
		p.keyCache.Set(cacheKey, keys, ttlcache.DefaultTTL)
		return keys, nil
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		keys, _ := res.Val.(map[string]string)
		return keys, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// QueryPK issues the primary-key lookup SQL and returns the first cell of
// the first column. Empty result → ErrPrimaryKeyNotFound. A row whose cell
// is the empty string is a table that declares no primary key; that is a
// value, returned as ("", nil) and stored like any other, so a keyless table
// is looked up once per TTL and a failed lookup is never mistaken for one.
func (p *MetadataProvider) QueryPK(ctx context.Context, headers http.Header, database, table string) (string, error) {
	// database and table are string literals in PrimaryKeyQuery, so escape
	// them — a quote in an identifier name would otherwise break out of the
	// literal and rewrite the WHERE clause.
	sql := fmt.Sprintf(PrimaryKeyQuery, escape(database), escape(table))
	frame, err := p.executeQuery(ctx, headers, sql, "pk_query")
	if err != nil {
		return "", err
	}
	if len(frame.Fields) == 0 || frame.Fields[0].Len() == 0 {
		return "", backend.PluginError(ErrPrimaryKeyNotFound)
	}
	return GetStringSafe(frame.Fields[0].At(0))
}

// QueryAliases returns the ALIAS columns of (database, table) mapped to their
// expressions, as DESCRIBE spells them. Hydrolix lists ALIAS columns in
// DESCRIBE only, not in system.columns. If database is empty, the wrapper's
// configured default database is used.
func (p *MetadataProvider) QueryAliases(ctx context.Context, headers http.Header, database, table string) (map[string]string, error) {
	columns, err := p.queryColumns(ctx, headers, database, table)
	if err != nil {
		return nil, err
	}
	return columns.aliases, nil
}

// tableColumns is what DESCRIBE reports of a table.
type tableColumns struct {
	types   map[string]string // declared type of every column, ALIAS columns included
	aliases map[string]string // expression of each ALIAS column
}

// queryColumns issues QueryAliases' DESCRIBE and also returns every column's
// declared type.
func (p *MetadataProvider) queryColumns(ctx context.Context, headers http.Header, database, table string) (tableColumns, error) {
	if database == "" {
		defaultDB, err := p.getDefaultDatabase()
		if err != nil {
			return tableColumns{}, err
		}
		database = defaultDB
	}
	sql, err := describeTableIdentifier(&parser.TableIdentifier{
		Database: &parser.Ident{Name: database},
		Table:    &parser.Ident{Name: table},
	})
	if err != nil {
		return tableColumns{}, err
	}
	frame, err := p.executeQuery(ctx, headers, sql, "alias_query")
	if err != nil {
		return tableColumns{}, err
	}
	columns := tableColumns{types: map[string]string{}, aliases: map[string]string{}}
	// DESCRIBE columns: name, type, default_type, default_expression, ...
	if len(frame.Fields) < 4 {
		return columns, nil
	}
	for row := 0; row < frame.Fields[0].Len(); row++ {
		var cells [4]string
		for index := range cells {
			if cells[index], err = GetStringSafe(frame.Fields[index].At(row)); err != nil {
				return tableColumns{}, err
			}
		}
		name, columnType, kind, expression := cells[0], cells[1], cells[2], cells[3]
		columns.types[name] = columnType
		if kind == "ALIAS" {
			columns.aliases[name] = expression
		}
	}
	return columns, nil
}

// QueryKeys issues a DESCRIBE for the given table reference or subquery and
// assembles the column-name → column-type map. The DESCRIBE target is built
// by buildDescribeSQL from validated, quoted AST shapes — never by string
// formatting the caller's text.
func (p *MetadataProvider) QueryKeys(ctx context.Context, headers http.Header, cte string) (map[string]string, error) {
	sql, err := buildDescribeSQL(cte)
	if err != nil {
		return nil, err
	}
	return p.describeKeys(ctx, headers, sql)
}

// describeKeys runs a DESCRIBE statement built by buildDescribeSQL and
// assembles the column-name → column-type map.
func (p *MetadataProvider) describeKeys(ctx context.Context, headers http.Header, sql string) (map[string]string, error) {
	frame, err := p.executeQuery(ctx, headers, sql, "key_query")
	if err != nil {
		return nil, err
	}
	if len(frame.Fields) < 2 {
		return nil, ErrAdHocKeysNotFound
	}
	nameField := frame.Fields[0]
	typeField := frame.Fields[1]
	keys := make(map[string]string, nameField.Len())
	for i := 0; i < nameField.Len(); i++ {
		name, err := GetStringSafe(nameField.At(i))
		if err != nil {
			return nil, err
		}
		t, err := GetStringSafe(typeField.At(i))
		if err != nil {
			return nil, err
		}
		keys[name] = t
	}
	return keys, nil
}

// buildDescribeSQL turns a FROM-expression string (a table reference or a
// subquery, as produced by cte extraction or an explicit macro argument)
// into a safe DESCRIBE statement. It parses the expression, then:
//   - a table reference is rebuilt from validated, backtick-quoted identifiers;
//   - a subquery is wrapped and the assembled statement is re-parsed to
//     confirm it is exactly one DESCRIBE over a subquery;
//   - a table function or any other expression is rejected.
//
// Parentheses are a grammar convenience, not a security boundary: a
// parenthesised table function (url/remote/s3/file) is still SSRF /
// exfiltration, so the shape is validated rather than trusted.
func buildDescribeSQL(tableExpr string) (string, error) {
	trimmed := strings.TrimSpace(tableExpr)
	if trimmed == "" {
		return "", backend.PluginError(errors.New("empty table expression for DESCRIBE"))
	}
	stmts, err := parser.NewParser("SELECT 1 FROM " + trimmed).ParseStmts()
	if err != nil {
		return "", backend.DownstreamError(fmt.Errorf("invalid table expression for DESCRIBE: %w", err))
	}
	if len(stmts) != 1 {
		return "", backend.PluginError(errors.New("expected a single table expression for DESCRIBE"))
	}
	sel, ok := stmts[0].(*parser.SelectQuery)
	if !ok || sel.From == nil {
		return "", backend.PluginError(errors.New("could not resolve table expression for DESCRIBE"))
	}
	// A single-table FROM parses to a JoinTableExpr wrapping one TableExpr;
	// an actual JOIN parses to a JoinExpr and is rejected here (the metadata
	// path only describes one table/subquery).
	jte, ok := sel.From.Expr.(*parser.JoinTableExpr)
	if !ok || jte.Table == nil {
		return "", backend.PluginError(errors.New("unsupported FROM expression for DESCRIBE"))
	}
	source := jte.Table.Expr
	if alias, ok := source.(*parser.AliasExpr); ok {
		source = alias.Expr
	}
	switch s := source.(type) {
	case *parser.TableIdentifier:
		return describeTableIdentifier(s)
	case *parser.SubQuery:
		return describeSubquery(s.Select)
	case *parser.SelectQuery:
		return describeSubquery(s)
	default:
		return "", backend.DownstreamError(fmt.Errorf("unsupported table expression for DESCRIBE: %s", parser.Format(source)))
	}
}

// describeTableIdentifier emits DESCRIBE TABLE for a plain table reference,
// rebuilding the identifier from the parsed name(s) via quoteIdentifier so
// the original quoting/spacing cannot smuggle anything.
func describeTableIdentifier(t *parser.TableIdentifier) (string, error) {
	if t.Table == nil {
		return "", backend.PluginError(errors.New("missing table name for DESCRIBE"))
	}
	tbl, err := quoteIdentifier(t.Table.Name)
	if err != nil {
		return "", err
	}
	if t.Database != nil {
		db, err := quoteIdentifier(t.Database.Name)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("DESCRIBE TABLE %s.%s", db, tbl), nil
	}
	return fmt.Sprintf("DESCRIBE TABLE %s", tbl), nil
}

// describeSubquery wraps a parsed subquery in DESCRIBE (...) and re-parses the
// assembled statement, confirming it is exactly one DESCRIBE whose target is a
// subquery. Verification, not string trust, is what makes the parenthesised
// path safe. Relies on the broadened DESCRIBE grammar in
// clickhouse-sql-parser >= v0.5.2.
func describeSubquery(sq *parser.SelectQuery) (string, error) {
	if sq == nil {
		return "", backend.PluginError(errors.New("empty subquery for DESCRIBE"))
	}
	sql := "DESCRIBE (" + parser.Format(sq) + ")"
	stmts, err := parser.NewParser(sql).ParseStmts()
	if err != nil {
		return "", backend.DownstreamError(fmt.Errorf("could not validate DESCRIBE subquery: %w", err))
	}
	if len(stmts) != 1 {
		return "", backend.PluginError(errors.New("DESCRIBE subquery did not reparse to a single statement"))
	}
	d, ok := stmts[0].(*parser.DescribeStmt)
	if !ok || d.Target == nil {
		return "", backend.PluginError(errors.New("assembled statement is not a DESCRIBE over a subquery"))
	}
	inner := d.Target.Expr
	if alias, ok := inner.(*parser.AliasExpr); ok {
		inner = alias.Expr
	}
	switch inner.(type) {
	case *parser.SubQuery, *parser.SelectQuery:
		return sql, nil
	default:
		return "", backend.PluginError(errors.New("assembled statement is not a DESCRIBE over a subquery"))
	}
}

// executeQuery runs schema SQL through executeQueryJSON.
func (p *MetadataProvider) executeQuery(ctx context.Context, headers http.Header, sql, queryID string) (*data.Frame, error) {
	return p.executeQueryJSON(ctx, headers, map[string]any{
		"rawSql": sql,
		"format": 1,
	}, queryID)
}

// executeQueryJSON routes payload through ds.QueryData as the query JSON.
// Headers are propagated via SetHTTPHeader so non-special headers (notably
// X-Grafana-Org-Id) survive the SDK's getHTTPHeadersFromStringMap round-trip.
func (p *MetadataProvider) executeQueryJSON(ctx context.Context, headers http.Header, payload map[string]any, queryID string) (*data.Frame, error) {
	queryJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	settings := p.ds.InstanceSettings()
	req := &backend.QueryDataRequest{
		PluginContext: backend.PluginContext{DataSourceInstanceSettings: &settings},
		Queries: []backend.DataQuery{
			{RefID: queryID, JSON: queryJSON},
		},
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.SetHTTPHeader(k, v)
		}
	}
	// A macro's lookup arrives with no headers of its own: sqlds hands the
	// interpolator no header set, so `headers` here is nil and this inner
	// request would reach the cluster carrying no credential at all. On a
	// cache MISS that is a lookup carrying nobody: with no connection args on
	// it, the connector takes the default connection and `Connect` builds it
	// with no credential at all, so the request reaches the cluster
	// unauthenticated rather than as the person who triggered it. The context
	// carries the identity the outer request arrived with, which is the right
	// one to send.
	if req.GetHTTPHeader(backend.OAuthIdentityTokenHeaderName) == "" {
		if token, ok := identity.ForwardedTokenFrom(ctx); ok {
			req.SetHTTPHeader(backend.OAuthIdentityTokenHeaderName, "Bearer "+token)
		}
	}

	resp, err := p.ds.QueryData(ctx, req)
	if err != nil {
		return nil, err
	}
	dataResp, ok := resp.Responses[queryID]
	if !ok {
		return nil, fmt.Errorf("no response for query %s", queryID)
	}
	if dataResp.Error != nil {
		return nil, dataResp.Error
	}
	if len(dataResp.Frames) == 0 {
		return nil, fmt.Errorf("no frames in response")
	}
	return dataResp.Frames[0], nil
}

func (p *MetadataProvider) getDefaultDatabase() (string, error) {
	db := p.ds.DefaultDatabase()
	if db == "" {
		return "", backend.PluginError(errors.New("default database is not configured"))
	}
	return db, nil
}

// GetStringSafe extracts a string from a frame cell. Hydrolix string fields
// arrive as *string (nullable) or string depending on column nullability;
// both are handled.
func GetStringSafe(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case *string:
		if x == nil {
			return "", nil
		}
		return *x, nil
	}
	return "", errors.New("invalid type")
}

// getPK is the macro-facing helper. It parses rawSQL, finds the CTE entry
// at pos, and hands its PKSource to pkColumn. Used by C6's PK-lookup macros
// (`TimeFilter`, `TimeFilterMs`, `TimeInterval`, `TimeIntervalMs`) when their
// column argument is omitted.
func getPK(ctx context.Context, rawSQL string, pos parser.Pos, mdProvider *MetadataProvider, headers http.Header) (string, error) {
	exprs, err := parser.NewParser(rawSQL).ParseStmts()
	if err != nil {
		return rawSQL, err
	}
	macroCTEs, err := cte.GetMacroCTEs(exprs)
	if err != nil {
		return rawSQL, err
	}
	for _, c := range macroCTEs {
		if c.MacroPos == pos {
			return pkColumn(ctx, c.Source, mdProvider, headers)
		}
	}
	return rawSQL, fmt.Errorf("no CTE found for macro at pos %d", pos)
}

// pkHint ends the errors pkColumn raises itself, all of which a column
// argument would avoid.
const pkHint = "pass the time column as the macro argument, e.g. $__timeFilter(<column>)"

// pkColumn looks up the primary key of the table under source and checks that
// every alias or subquery between it and the macro still selects that column.
//
// This is the one place that turns an empty primary key into an error: the
// lookup treats "" as a legitimate result, but a macro cannot expand against
// an empty column name — the cluster would reject the SQL with a parse error
// naming neither the table nor the cause. A keyless table is a fact about
// the user's schema, hence downstream.
func pkColumn(ctx context.Context, source cte.PKSource, mdProvider *MetadataProvider, headers http.Header) (string, error) {
	if source.Err != nil {
		return "", backend.DownstreamError(fmt.Errorf("%w; %s", source.Err, pkHint))
	}
	pk, err := mdProvider.GetPK(ctx, headers, source.Database, source.Table)
	if err != nil {
		return "", err
	}
	if pk == "" {
		// An unqualified FROM resolved against the default database
		// inside GetPK; name that database so the message points at
		// the table the lookup actually hit.
		db := source.Database
		if db == "" {
			db = mdProvider.ds.DefaultDatabase()
		}
		return "", backend.DownstreamError(fmt.Errorf(
			"%w: %s.%s; %s", ErrPrimaryKeyEmpty, db, source.Table, pkHint,
		))
	}
	// Only a single plain column can be matched against a SELECT list by
	// name; expression and multi-column keys are expanded unchecked.
	if column, ok := plainColumn(pk); ok {
		if hiddenBy := source.HiddenBy(column); hiddenBy != "" {
			return "", backend.DownstreamError(fmt.Errorf(
				"%w: `%s` is not selected by %s; %s", ErrPKNotExposed, column, hiddenBy, pkHint,
			))
		}
	}
	return pk, nil
}

// plainColumn returns the column name when primaryKey is a single bare
// column, and false for an expression or a multi-column key.
func plainColumn(primaryKey string) (string, bool) {
	stmts, err := parser.NewParser("SELECT " + primaryKey).ParseStmts()
	if err != nil || len(stmts) != 1 {
		return "", false
	}
	sel, ok := stmts[0].(*parser.SelectQuery)
	if !ok || len(sel.SelectItems) != 1 || sel.SelectItems[0].Alias != nil {
		return "", false
	}
	return cte.IdentName(sel.SelectItems[0].Expr)
}
