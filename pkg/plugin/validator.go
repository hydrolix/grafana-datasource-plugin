package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend/log"
	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/cte"
	"github.com/hydrolix/plugin/pkg/plugin/models"
)

// EXPLAIN reads no data, but ClickHouse evaluates scalar subqueries during
// analysis, so a dry-run can still run long.
const validationTimeout = 10 * time.Second

const msgValidationTimedOut = "Validation timed out"

const explainPrefix = "EXPLAIN "

var (
	syntaxErrorPosition = regexp.MustCompile(`failed at position (\d+)`)
	firstLineColumn     = regexp.MustCompile(`\(line 1, col (\d+)\)`)
)

// QueryValidator backs the /validate resource.
type QueryValidator struct {
	interpolator     *HdxInterpolator
	metadataProvider *MetadataProvider
	timeout          time.Duration
}

func NewQueryValidator(interp *HdxInterpolator, md *MetadataProvider) *QueryValidator {
	return &QueryValidator{
		interpolator:     interp,
		metadataProvider: md,
		timeout:          validationTimeout,
	}
}

// Validate reports query problems in the result; it returns an error only
// when the caller is gone.
func (v *QueryValidator) Validate(ctx context.Context, q models.HdxQuery) (models.ValidationResult, error) {
	validateCtx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()

	sql, err := v.interpolator.interpolate(validateCtx, &q)
	if err != nil {
		return failure(ctx, validateCtx, err)
	}

	stmts, parseErr := parser.NewParser(sql).ParseStmts()
	var selectQuery *parser.SelectQuery
	if parseErr == nil && len(stmts) == 1 {
		selectQuery, _ = stmts[0].(*parser.SelectQuery)
	}
	// Our parser has gaps, so unparseable but query-like SQL still goes to
	// EXPLAIN; only the PK check needs the AST.
	if selectQuery == nil && (parseErr == nil || !looksLikeQuery(sql)) {
		return models.ValidationResult{Skipped: true}, nil
	}

	if err := v.explain(validateCtx, q, sql); err != nil {
		result, err := failure(ctx, validateCtx, err)
		result.Error = positionsInUserSQL(result.Error)
		return result, err
	}

	if selectQuery == nil {
		return models.ValidationResult{}, nil
	}
	if tables := unconstrainedPKTables(validateCtx, selectQuery, q.Headers, v.metadataProvider.GetPK, v.metadataProvider.QueryAliases); len(tables) > 0 {
		return models.ValidationResult{Warning: pkWarning(tables), UnfilteredPrimaryKey: true}, nil
	}
	return models.ValidationResult{}, nil
}

func (v *QueryValidator) explain(ctx context.Context, q models.HdxQuery, sql string) error {
	payload := map[string]any{
		"rawSql":        explainPrefix + sql,
		"format":        1,
		"querySettings": q.QuerySettings,
	}
	_, err := v.metadataProvider.executeQueryJSON(withoutInterpolation(ctx), q.Headers, payload, "validate_query")
	return err
}

// failure treats any timeout as a warning.
func failure(ctx, validateCtx context.Context, err error) (models.ValidationResult, error) {
	return classifyFailure(ctx, validateCtx, err, models.ValidationResult{Warning: msgValidationTimedOut},
		func(text string) models.ValidationResult { return models.ValidationResult{Error: text} })
}

// classifyFailure returns the caller's error when the caller is gone,
// timedOut on any timeout, and otherwise failed with err's text. Any timeout
// counts: sqlds applies the datasource's own query timeout, which may expire
// before ownCtx's.
func classifyFailure[Result any](ctx, ownCtx context.Context, err error, timedOut Result, failed func(string) Result) (Result, error) {
	switch {
	case ctx.Err() != nil:
		var gone Result
		return gone, ctx.Err()
	case ownCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		return timedOut, nil
	default:
		return failed(errorText(err)), nil
	}
}

// errorText keeps an empty error message from reading as "valid".
func errorText(err error) string {
	if msg := err.Error(); strings.TrimSpace(msg) != "" {
		return msg
	}
	return fmt.Sprintf("query rejected (%T)", err)
}

// positionsInUserSQL removes the EXPLAIN prefix from syntax-error offsets;
// only the absolute position and line-1 columns include it.
func positionsInUserSQL(msg string) string {
	msg = shiftOffset(msg, syntaxErrorPosition, "failed at position %d")
	return shiftOffset(msg, firstLineColumn, "(line 1, col %d)")
}

func shiftOffset(msg string, re *regexp.Regexp, format string) string {
	return re.ReplaceAllStringFunc(msg, func(match string) string {
		n, err := strconv.Atoi(re.FindStringSubmatch(match)[1])
		if err != nil || n <= len(explainPrefix) {
			return match
		}
		return fmt.Sprintf(format, n-len(explainPrefix))
	})
}

// looksLikeQuery reports whether sql starts like a SELECT, ignoring leading
// comments.
func looksLikeQuery(sql string) bool {
	rest := strings.TrimSpace(sql)
	for {
		switch {
		case strings.HasPrefix(rest, "--"), strings.HasPrefix(rest, "#"):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				return false
			}
			rest = strings.TrimSpace(rest[end+1:])
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest, "*/")
			if end < 0 {
				return false
			}
			rest = strings.TrimSpace(rest[end+2:])
		default:
			return strings.HasPrefix(rest, "(") || startsWithKeyword(rest, "SELECT") || startsWithKeyword(rest, "WITH")
		}
	}
}

func startsWithKeyword(s, keyword string) bool {
	if len(s) < len(keyword) || !strings.EqualFold(s[:len(keyword)], keyword) {
		return false
	}
	if len(s) == len(keyword) {
		return true
	}
	return !isIdentifierByte(s[len(keyword)])
}

func isIdentifierByte(b byte) bool {
	return b == '_' || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || ('0' <= b && b <= '9')
}

func pkWarning(tables []string) string {
	return fmt.Sprintf("%s not filtered in WHERE; add $__timeFilter() to limit the scan.", strings.Join(tables, ", "))
}

// pkResolver matches MetadataProvider.GetPK, injectable for tests.
type pkResolver func(ctx context.Context, headers http.Header, database, table string) (string, error)

// aliasResolver matches MetadataProvider.QueryAliases, injectable for tests.
type aliasResolver func(ctx context.Context, headers http.Header, database, table string) (map[string]string, error)

// unconstrainedPKTables lists tables whose leading primary-key column no
// filter references, directly or through an alias of it.
func unconstrainedPKTables(ctx context.Context, stmt *parser.SelectQuery, headers http.Header, resolve pkResolver, resolveAliases aliasResolver) []string {
	graph := newSelectGraph(stmt)
	var found []string
	for _, sq := range graph.selects {
		if ctx.Err() != nil {
			break
		}
		table := graph.baseTable(sq)
		if table == nil {
			continue
		}
		column, ok := primaryKeyColumn(ctx, headers, resolve, table)
		if !ok || graph.filters(sq, column) {
			continue
		}
		// Looked up only when the column itself is unfiltered. Hydrolix
		// summary tables name the key column after its expression and expose
		// it under an alias, e.g. reqTimeSec ALIAS `toStartOfDay(reqTimeSec)`.
		aliases, ok := pkAliases(ctx, headers, resolveAliases, table, column)
		if !ok || graph.filters(sq, aliases...) {
			continue
		}
		description := fmt.Sprintf("Primary key `%s` of `%s`", column, parser.Format(table))
		if !slices.Contains(found, description) {
			found = append(found, description)
		}
	}
	return found
}

// primaryKeyColumn returns table's leading primary-key column. Lookup failures
// are skipped: a metadata problem must not become a query warning.
func primaryKeyColumn(ctx context.Context, headers http.Header, resolve pkResolver, table *parser.TableIdentifier) (string, bool) {
	database := databaseOf(table)
	primaryKey, err := resolve(ctx, headers, database, table.Table.Name)
	if err != nil {
		if !errors.Is(err, ErrPrimaryKeyNotFound) && ctx.Err() == nil {
			log.DefaultLogger.Warn("query validation: skipping PK check", "database", database, "table", table.Table.Name, "err", err)
		}
		return "", false
	}
	return namedColumn(primaryKey)
}

// pkAliases returns table's ALIAS columns whose expression is column itself,
// whatever their declared type: ClickHouse substitutes an alias before index
// analysis, so filtering on one filters on column. Lookup failures skip the
// check, as in primaryKeyColumn.
func pkAliases(ctx context.Context, headers http.Header, resolve aliasResolver, table *parser.TableIdentifier, column string) ([]string, bool) {
	database := databaseOf(table)
	aliases, err := resolve(ctx, headers, database, table.Table.Name)
	if err != nil {
		if ctx.Err() == nil {
			log.DefaultLogger.Warn("query validation: skipping PK check", "database", database, "table", table.Table.Name, "err", err)
		}
		return nil, false
	}
	var names []string
	for name, expression := range aliases {
		if target, ok := namedColumn(expression); ok && target == column {
			names = append(names, name)
		}
	}
	return names, true
}

func databaseOf(table *parser.TableIdentifier) string {
	if table.Database == nil {
		return ""
	}
	return table.Database.Name
}

// selectGraph holds every SELECT in a statement and, for each FROM subquery or
// CTE body, the SELECTs reading it. ClickHouse pushes a reader's WHERE down
// into its source.
type selectGraph struct {
	selects   []*parser.SelectQuery
	cteBodies map[string]*parser.SelectQuery
	readers   map[*parser.SelectQuery][]*parser.SelectQuery
	// mentions counts, by name, the identifiers that could name a WITH alias:
	// not its definition, a qualifier, a database-qualified table or a function.
	mentions map[string]int
}

func newSelectGraph(stmt *parser.SelectQuery) selectGraph {
	graph := selectGraph{
		cteBodies: map[string]*parser.SelectQuery{},
		readers:   map[*parser.SelectQuery][]*parser.SelectQuery{},
		mentions:  map[string]int{},
	}
	notMentions := map[*parser.Ident]bool{}
	counted := map[*parser.Ident]bool{}
	// Walk visits EXCEPT and INTERSECT branches twice, so each node counts once.
	parser.Walk(stmt, func(node parser.Expr) bool {
		switch n := node.(type) {
		case *parser.CTEStmt:
			if definition, ok := n.Expr.(*parser.Ident); ok {
				notMentions[definition] = true
			}
			// Subquery-form CTEs store the name in Expr and the body in Alias.
			if body, ok := n.Alias.(*parser.SelectQuery); ok {
				if name, ok := cte.IdentName(n.Expr); ok {
					graph.cteBodies[name] = body
				}
			}
		case *parser.SelectQuery:
			if !slices.Contains(graph.selects, n) {
				graph.selects = append(graph.selects, n)
			}
		case *parser.Path:
			for _, field := range n.Fields {
				notMentions[field] = true
			}
		case *parser.NestedIdentifier:
			notMentions[n.Ident] = true
			notMentions[n.DotIdent] = true
		case *parser.TableIdentifier:
			if n.Database != nil {
				notMentions[n.Table] = true
			}
		case *parser.FunctionExpr:
			notMentions[n.Name] = true
		case *parser.Ident:
			if !notMentions[n] && !counted[n] {
				counted[n] = true
				graph.mentions[n.Name]++
			}
		}
		return true
	})
	for _, sq := range graph.selects {
		for _, branch := range setBranches(graph.source(sq)) {
			graph.readers[branch] = append(graph.readers[branch], sq)
		}
	}
	return graph
}

// source returns the SELECT sq reads from — a FROM subquery or a CTE body.
func (g selectGraph) source(sq *parser.SelectQuery) *parser.SelectQuery {
	switch s := cte.SingleSource(sq).(type) {
	case *parser.SubQuery:
		return s.Select
	case *parser.SelectQuery:
		return s
	case *parser.TableIdentifier:
		if s.Database == nil && s.Table != nil {
			return g.cteBodies[s.Table.Name]
		}
	}
	return nil
}

// baseTable returns the table sq reads when its only FROM source is a table,
// not a CTE.
func (g selectGraph) baseTable(sq *parser.SelectQuery) *parser.TableIdentifier {
	ti, ok := cte.SingleSource(sq).(*parser.TableIdentifier)
	if !ok || ti.Table == nil || (ti.Database == nil && g.cteBodies[ti.Table.Name] != nil) {
		return nil
	}
	return ti
}

// filters reports whether sq, or every reader of sq, filters on any of cols.
func (g selectGraph) filters(sq *parser.SelectQuery, cols ...string) bool {
	visiting := map[*parser.SelectQuery]bool{} // CTEs can read each other
	var check func(*parser.SelectQuery) bool
	check = func(s *parser.SelectQuery) bool {
		if whereReferences(s, cols...) {
			return true
		}
		if len(g.readers[s]) == 0 || visiting[s] {
			return false
		}
		visiting[s] = true
		defer delete(visiting, s)
		for _, reader := range g.readers[s] {
			if !check(reader) {
				return false
			}
		}
		return true
	}
	return check(sq)
}

func whereReferences(sq *parser.SelectQuery, cols ...string) bool {
	return (sq.Prewhere != nil && referencesColumn(sq.Prewhere.Expr, cols...)) ||
		(sq.Where != nil && referencesColumn(sq.Where.Expr, cols...))
}

// setBranches returns sq and its UNION / EXCEPT / INTERSECT branches.
func setBranches(sq *parser.SelectQuery) []*parser.SelectQuery {
	var branches []*parser.SelectQuery
	for sq != nil {
		branches = append(branches, sq)
		switch {
		case sq.Union != nil:
			sq = sq.Union
		case sq.Except != nil:
			sq = sq.Except
		default:
			sq = sq.Intersect
		}
	}
	return branches
}

// namedColumn returns the column the first expression of exprs names, bare or
// backtick-quoted; any other expression reports false. For a primary_key value
// that is the leading column, the one the sparse index mainly skips data on;
// for an ALIAS expression, the column the alias stands for.
func namedColumn(exprs string) (string, bool) {
	expr, ok := firstSelectItemExpr(exprs)
	if !ok {
		return "", false
	}
	return cte.IdentName(expr)
}

// firstSelectItemExpr parses exprs as a SELECT list and returns its first
// expression.
func firstSelectItemExpr(exprs string) (parser.Expr, bool) {
	if strings.TrimSpace(exprs) == "" {
		return nil, false
	}
	stmts, err := parser.NewParser("SELECT " + exprs).ParseStmts()
	if err != nil || len(stmts) != 1 {
		return nil, false
	}
	selectQuery, ok := stmts[0].(*parser.SelectQuery)
	if !ok || len(selectQuery.SelectItems) == 0 {
		return nil, false
	}
	return selectQuery.SelectItems[0].Expr, true
}

// referencesColumn matches any of cols exactly (ClickHouse is case-sensitive),
// bare or qualified. Mentions in nested subqueries count; that can only hide a
// warning.
func referencesColumn(expr parser.Expr, cols ...string) bool {
	found := false
	parser.Walk(expr, func(node parser.Expr) bool {
		if id, ok := node.(*parser.Ident); ok && slices.Contains(cols, id.Name) {
			found = true
		}
		return !found
	})
	return found
}
