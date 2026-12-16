package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/cte"
	"github.com/hydrolix/plugin/pkg/plugin/models"
)

// tableRead is one table a statement reads and the catalog WHERE bounding the
// partitions it reads.
type tableRead struct {
	database, table string // database "" = connection default
	filter          string // "" = whole table
}

// systemDatabases hold tables with no partition catalog.
var systemDatabases = []string{"system", "information_schema", "INFORMATION_SCHEMA"}

// tableReads lists every table the statement reads, run with querySettings.
// errUnestimable when any source cannot be estimated; any other error is a
// metadata failure. Each table's metadata is looked up once.
func tableReads(ctx context.Context, stmt *parser.SelectQuery, querySettings []models.QuerySetting, headers http.Header,
	resolvePK pkResolver, resolveAliases aliasResolver) ([]tableRead, error) {
	if reader := dictionaryReader(stmt); reader != "" {
		return nil, fmt.Errorf("%w: reads through %s", errUnestimable, reader)
	}
	resolvePK, resolveAliases = memoized(resolvePK), memoized(resolveAliases)
	readerBounds := pushesPredicatesDown(stmt, querySettings)
	graph := newSelectGraph(stmt)
	inOwners := inTableOwners(graph)
	var reads []tableRead
	for _, sq := range graph.selects {
		tables, err := graph.fromTables(sq)
		if err != nil {
			return nil, err
		}
		inTables, err := graph.inTables(sq, inOwners)
		if err != nil {
			return nil, err
		}
		tables = append(tables, inTables...)
		for _, table := range tables {
			read, err := graph.tableRead(ctx, sq, table, readerBounds, headers, resolvePK, resolveAliases)
			if err != nil {
				return nil, err
			}
			reads = append(reads, read)
		}
	}
	if len(reads) == 0 {
		return nil, fmt.Errorf("%w: reads no table", errUnestimable)
	}
	return reads, nil
}

// memoized answers repeated lookups of a table with its first successful answer.
func memoized[T any](lookup func(context.Context, http.Header, string, string) (T, error)) func(context.Context, http.Header, string, string) (T, error) {
	answers := map[[2]string]T{}
	return func(ctx context.Context, headers http.Header, database, table string) (T, error) {
		key := [2]string{database, table}
		if answer, ok := answers[key]; ok {
			return answer, nil
		}
		answer, err := lookup(ctx, headers, database, table)
		if err == nil {
			answers[key] = answer
		}
		return answer, err
	}
}

// pushdownSettings turn off moving a reader's predicates into what it reads.
var pushdownSettings = []string{"enable_optimize_predicate_expression", "query_plan_filter_push_down"}

// pushesPredicatesDown reports whether neither querySettings nor a SETTINGS
// clause of stmt turns predicate pushdown off.
func pushesPredicatesDown(stmt *parser.SelectQuery, querySettings []models.QuerySetting) bool {
	for _, setting := range querySettings {
		if isPushdownSetting(setting.Setting) && !settingOn(setting.Value) {
			return false
		}
	}
	enabled := true
	parser.Walk(stmt, func(node parser.Expr) bool {
		if setting, ok := node.(*parser.SettingExpr); ok && setting.Name != nil && isPushdownSetting(setting.Name.Name) {
			enabled = setting.Expr != nil && settingOn(parser.Format(setting.Expr))
		}
		return enabled
	})
	return enabled
}

func isPushdownSetting(name string) bool {
	return slices.ContainsFunc(pushdownSettings, func(setting string) bool { return strings.EqualFold(setting, name) })
}

// settingOn reads a boolean setting; any value but 1 or true is off.
func settingOn(value string) bool {
	normalized := strings.ToLower(strings.Trim(strings.TrimSpace(value), `'"`))
	return normalized == "1" || normalized == "true"
}

// fromTable is a table in a SELECT's FROM.
type fromTable struct {
	table      *parser.TableIdentifier
	joined     bool     // one source of a JOIN, including ARRAY JOIN and comma joins
	unbounded  bool     // WHERE does not bound its read: null-supplied by an outer JOIN, or read by IN
	qualifiers []string // names a qualified column of the table may use
}

// fromTables returns the tables in sq's FROM. WITH aliases and subqueries are
// left out: their bodies are SELECTs of their own.
func (g selectGraph) fromTables(sq *parser.SelectQuery) ([]fromTable, error) {
	if sq.From == nil {
		return nil, nil
	}
	if _, joined := sq.From.Expr.(*parser.JoinExpr); !joined {
		table, err := g.sourceTable(sq, sq.From.Expr)
		if err != nil || table == nil {
			return nil, err
		}
		return []fromTable{{table: table, qualifiers: sourceQualifiers(sq)}}, nil
	}
	sources, err := g.joinSources(sq, sq.From.Expr, nil)
	if err != nil {
		return nil, err
	}
	// The parser reads `a PASTE JOIN b` as `a AS PASTE JOIN b`.
	pasted := slices.ContainsFunc(sources, func(source joinSource) bool { return strings.EqualFold(source.alias, "PASTE") })
	var tables []fromTable
	for index, source := range sources {
		if source.table == nil {
			continue
		}
		outer := pasted || hasJoinWord(source.modifiers, "LEFT", "FULL")
		for _, later := range sources[index+1:] {
			outer = outer || hasJoinWord(later.modifiers, "RIGHT", "FULL")
		}
		qualifiers := slices.DeleteFunc(slices.Clone(source.names), func(name string) bool {
			return sourcesNamed(sources, name) > 1
		})
		tables = append(tables, fromTable{table: source.table, joined: true, unbounded: outer, qualifiers: qualifiers})
	}
	return tables, nil
}

// joinSource is one source of a JOIN, in FROM order.
type joinSource struct {
	table     *parser.TableIdentifier // nil for a WITH alias or subquery
	names     []string                // names a qualified column may use
	modifiers []string                // of the JOIN that adds it, e.g. LEFT OUTER JOIN
	alias     string
}

func (g selectGraph) joinSources(sq *parser.SelectQuery, expr parser.Expr, modifiers []string) ([]joinSource, error) {
	switch node := expr.(type) {
	case nil, *parser.ColumnExprList: // ARRAY JOIN
		return nil, nil
	case *parser.JoinExpr:
		// The parser reads `a JOIN b ON x, c` as an ON list, hiding table c.
		if on, ok := node.Constraints.(*parser.OnClause); ok && on.On != nil && len(on.On.Items) > 1 {
			return nil, fmt.Errorf("%w: JOIN %s", errUnestimable, parser.Format(on))
		}
		left, err := g.joinSources(sq, node.Left, node.Modifiers)
		if err != nil {
			return nil, err
		}
		right, err := g.joinSources(sq, node.Right, node.Modifiers)
		if err != nil {
			return nil, err
		}
		return append(left, right...), nil
	}
	table, err := g.sourceTable(sq, expr)
	if err != nil {
		return nil, err
	}
	source := joinSource{table: table, names: qualifierNames(expr), modifiers: modifiers}
	if joinTable, ok := expr.(*parser.JoinTableExpr); ok && joinTable.Table != nil {
		if aliased, ok := joinTable.Table.Expr.(*parser.AliasExpr); ok {
			source.alias, _ = cte.IdentName(aliased.Alias)
		}
	}
	return []joinSource{source}, nil
}

func hasJoinWord(modifiers []string, words ...string) bool {
	return slices.ContainsFunc(modifiers, func(modifier string) bool {
		return slices.ContainsFunc(words, func(word string) bool { return strings.EqualFold(modifier, word) })
	})
}

func sourcesNamed(sources []joinSource, name string) int {
	count := 0
	for _, source := range sources {
		if slices.Contains(source.names, name) {
			count++
		}
	}
	return count
}

// sourceTable returns the table a FROM source reads, or nil for a WITH alias
// or subquery.
func (g selectGraph) sourceTable(sq *parser.SelectQuery, expr parser.Expr) (*parser.TableIdentifier, error) {
	joinTable, ok := expr.(*parser.JoinTableExpr)
	if !ok || joinTable.Table == nil {
		return nil, fmt.Errorf("%w: unsupported FROM source %s", errUnestimable, parser.Format(expr))
	}
	source := joinTable.Table.Expr
	if aliased, ok := source.(*parser.AliasExpr); ok {
		source = aliased.Expr
	}
	switch named := source.(type) {
	case *parser.SubQuery, *parser.SelectQuery:
		return nil, nil
	case *parser.TableIdentifier:
		if named.Table == nil {
			return nil, fmt.Errorf("%w: unsupported FROM source %s", errUnestimable, parser.Format(expr))
		}
		return g.namedTable(sq, named)
	default:
		return nil, fmt.Errorf("%w: reads %s", errUnestimable, parser.Format(source))
	}
}

// namedTable returns the table a name read in sq stands for, or nil for a WITH
// alias.
func (g selectGraph) namedTable(sq *parser.SelectQuery, named *parser.TableIdentifier) (*parser.TableIdentifier, error) {
	alias, err := g.namesWithAlias(sq, named)
	if err != nil || alias {
		return nil, err
	}
	if slices.Contains(systemDatabases, databaseOf(named)) || strings.ContainsAny(named.Table.Name, "#`") {
		return nil, fmt.Errorf("%w: %s has no partition catalog", errUnestimable, parser.Format(named))
	}
	return named, nil
}

// namesWithAlias reports whether table, read in sq, names a WITH alias
// visible there: any alias of an enclosing WITH, except, from inside an alias
// body, that alias and those after it. An alias body reading its own name
// reads the table. Any other use of an alias name is errUnestimable.
func (g selectGraph) namesWithAlias(sq *parser.SelectQuery, table *parser.TableIdentifier) (bool, error) {
	name := table.Table.Name
	if _, defined := g.cteBodies[name]; table.Database != nil || !defined {
		return false, nil
	}
	selfReading := false
	for _, owner := range g.selects {
		if owner.With == nil || !contains(owner, sq) {
			continue
		}
		names, bodies := withAliasBodies(owner)
		for index, body := range bodies {
			if contains(body, sq) {
				selfReading = selfReading || names[index] == name
				names = names[:index]
				break
			}
		}
		if slices.Contains(names, name) {
			return true, nil
		}
	}
	if selfReading {
		return false, nil
	}
	return false, fmt.Errorf("%w: %s names a WITH alias out of scope", errUnestimable, name)
}

// withAliasBodies returns the subquery-form WITH aliases sq defines, in order.
func withAliasBodies(sq *parser.SelectQuery) (names []string, bodies []*parser.SelectQuery) {
	for _, definition := range sq.With.CTEs {
		body, isSubquery := definition.Alias.(*parser.SelectQuery)
		name, named := cte.IdentName(definition.Expr)
		if isSubquery && named {
			names = append(names, name)
			bodies = append(bodies, body)
		}
	}
	return names, bodies
}

func contains(root parser.Expr, sq *parser.SelectQuery) bool {
	found := false
	parser.Walk(root, func(node parser.Expr) bool {
		found = node == sq
		return !found
	})
	return found
}

// inTableOwners maps each IN reading a table (see inTable) to the innermost
// SELECT containing it.
func inTableOwners(g selectGraph) map[parser.Expr]*parser.SelectQuery {
	owners := map[parser.Expr]*parser.SelectQuery{}
	// Outer SELECTs come first, so the innermost one ends up owning it.
	for _, sq := range g.selects {
		parser.Walk(sq, func(node parser.Expr) bool {
			if inTable(node) != nil {
				owners[node] = sq
			}
			return true
		})
	}
	return owners
}

// inTables returns the tables read whole by the INs sq owns.
func (g selectGraph) inTables(sq *parser.SelectQuery, owners map[parser.Expr]*parser.SelectQuery) ([]fromTable, error) {
	var tables []fromTable
	var err error
	parser.Walk(sq, func(node parser.Expr) bool {
		if owners[node] != sq {
			return true
		}
		var table *parser.TableIdentifier
		table, err = g.namedTable(sq, inTable(node))
		if table != nil {
			tables = append(tables, fromTable{table: table, unbounded: true})
		}
		return err == nil
	})
	return tables, err
}

// inFunctions are the function forms of IN, lower-cased.
var inFunctions = []string{"in", "notin", "globalin", "globalnotin", "nullin", "notnullin", "globalnullin", "globalnotnullin"}

// inTable returns the table on the right of `expr [NOT] [GLOBAL] IN table`
// or the second argument of a function form such as globalNotIn(expr, table),
// or nil for any other node.
func inTable(node parser.Expr) *parser.TableIdentifier {
	var right parser.Expr
	switch operation := node.(type) {
	case *parser.BinaryOperation:
		if strings.EqualFold(string(operation.Operation), "IN") || strings.EqualFold(string(operation.Operation), "NOT IN") {
			right = operation.RightExpr
		}
	case *parser.FunctionExpr:
		if operation.Name != nil && slices.Contains(inFunctions, strings.ToLower(operation.Name.Name)) &&
			operation.Params != nil && operation.Params.Items != nil && len(operation.Params.Items.Items) == 2 {
			right = operation.Params.Items.Items[1]
		}
	}
	switch named := unwrapParens(right).(type) {
	case *parser.Ident:
		return &parser.TableIdentifier{Table: named}
	case *parser.Path:
		if len(named.Fields) == 2 {
			return &parser.TableIdentifier{Database: named.Fields[0], Table: named.Fields[1]}
		}
	}
	return nil
}

// dictionaryReader returns the first function in stmt reading a dictionary or
// a Join-engine table, or "".
func dictionaryReader(stmt *parser.SelectQuery) string {
	reader := ""
	parser.Walk(stmt, func(node parser.Expr) bool {
		if call, ok := node.(*parser.FunctionExpr); ok && call.Name != nil {
			name := strings.ToLower(call.Name.Name)
			if strings.HasPrefix(name, "joinget") || strings.HasPrefix(name, "dictget") || name == "dicthas" || name == "dictisin" {
				reader = call.Name.Name
			}
		}
		return reader == ""
	})
	return reader
}

// tableRead looks up the table's primary key and bounds its read in sq.
func (g selectGraph) tableRead(ctx context.Context, sq *parser.SelectQuery, source fromTable, readerBounds bool,
	headers http.Header, resolvePK pkResolver, resolveAliases aliasResolver) (tableRead, error) {
	read := tableRead{database: databaseOf(source.table), table: source.table.Table.Name}
	primaryKey, err := resolvePK(ctx, headers, read.database, read.table)
	if errors.Is(err, ErrPrimaryKeyNotFound) {
		return tableRead{}, fmt.Errorf("%w: %w", errUnestimable, err)
	}
	if err != nil {
		return tableRead{}, err
	}
	column, ok := namedColumn(primaryKey)
	if !ok {
		return tableRead{}, fmt.Errorf("%w: %s has no leading primary-key column", errUnestimable, parser.Format(source.table))
	}
	if source.unbounded {
		return read, nil
	}
	keys := keyColumns{column: column}
	if g.comparesOtherColumn(sq, source, column) {
		aliases, err := resolveAliases(ctx, headers, read.database, read.table)
		if err != nil {
			return tableRead{}, err
		}
		keys = classifyAliases(column, aliases)
	}
	if source.joined {
		read.filter, err = g.joinedCatalogFilter(sq, keys, source.qualifiers)
	} else {
		read.filter, err = g.catalogFilter(sq, keys, source.qualifiers, readerBounds)
	}
	if err != nil {
		return tableRead{}, err
	}
	return read, nil
}

// comparesOtherColumn reports whether a PREWHERE or WHERE comparison that can
// bound source names a column of it other than column, which may be an ALIAS
// of it: sq's own and, for a single source, those of every reader of sq.
func (g selectGraph) comparesOtherColumn(sq *parser.SelectQuery, source fromTable, column string) bool {
	if source.joined {
		return comparesOther(sq, source.qualifiers, false, column)
	}
	if comparesOther(sq, source.qualifiers, true, column) {
		return true
	}
	visited := map[*parser.SelectQuery]bool{sq: true}
	pending := slices.Clone(g.readers[sq])
	for len(pending) > 0 {
		reader := pending[0]
		pending = pending[1:]
		if visited[reader] {
			continue
		}
		visited[reader] = true
		if comparesOther(reader, sourceQualifiers(reader), true, column) {
			return true
		}
		pending = append(pending, g.readers[reader]...)
	}
	return false
}

// comparesOther reports whether a top-level PREWHERE or WHERE comparison of sq
// has an operand naming a column other than column.
func comparesOther(sq *parser.SelectQuery, qualifiers []string, bareNames bool, column string) bool {
	var conjuncts []parser.Expr
	if sq.Prewhere != nil {
		conjuncts = appendConjuncts(conjuncts, sq.Prewhere.Expr)
	}
	if sq.Where != nil {
		conjuncts = appendConjuncts(conjuncts, sq.Where.Expr)
	}
	for _, conjunct := range conjuncts {
		var operands []parser.Expr
		switch predicate := conjunct.(type) {
		case *parser.BinaryOperation:
			if _, isComparison := flippedComparison[predicate.Operation]; isComparison {
				operands = []parser.Expr{predicate.LeftExpr, predicate.RightExpr}
			}
		case *parser.BetweenClause:
			operands = []parser.Expr{predicate.Expr}
		}
		for _, operand := range operands {
			if name, ok := namedOperand(unwrapParens(operand), qualifiers, bareNames); ok && name != column {
				return true
			}
		}
	}
	return false
}
