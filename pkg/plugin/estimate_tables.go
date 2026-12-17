package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/cte"
)

var errUnestimable = errors.New("query cannot be estimated")

// tableRead is one table a statement reads and the catalog WHERE bounding the
// partitions it reads.
type tableRead struct {
	database, table string // database "" = connection default
	filter          string // "" = whole table
}

// systemDatabases hold tables with no partition catalog.
var systemDatabases = []string{"system", "information_schema", "INFORMATION_SCHEMA"}

// maxSelectRuns caps the SELECTs one statement expands to; a WITH alias body
// runs once per read of it.
const maxSelectRuns = 1000

// tableReads lists every table read stmt makes, each bounded by a dashboard
// time macro on its primary key in its own SELECT, or else whole.
// errUnestimable when any source cannot be estimated; any other error is a
// metadata failure. Each table's columns are looked up once.
func tableReads(ctx context.Context, stmt *parser.SelectQuery, timeRange backend.TimeRange, headers http.Header,
	resolvePK pkResolver, resolveColumns columnResolver) ([]tableRead, error) {
	if reader := hiddenReader(stmt); reader != "" {
		return nil, fmt.Errorf("%w: reads through %s", errUnestimable, reader)
	}
	collector := readCollector{
		ctx:            ctx,
		headers:        headers,
		timeRange:      timeRange,
		resolvePK:      resolvePK,
		resolveColumns: resolveColumns,
		columns:        map[[2]string]tableColumns{},
		withNames:      withAliasNames(stmt),
		shadowed:       shadowedColumns(stmt),
	}
	if err := collector.visit(stmt, nil); err != nil {
		return nil, err
	}
	if len(collector.reads) == 0 {
		return nil, fmt.Errorf("%w: reads no table", errUnestimable)
	}
	return collector.reads, nil
}

// columnResolver matches MetadataProvider.queryColumns, injectable for tests.
type columnResolver func(ctx context.Context, headers http.Header, database, table string) (tableColumns, error)

// withAlias is a subquery-form WITH alias, `name AS (body)`.
type withAlias struct {
	name string
	body *parser.SelectQuery
}

type readCollector struct {
	ctx            context.Context
	headers        http.Header
	timeRange      backend.TimeRange
	resolvePK      pkResolver
	resolveColumns columnResolver
	columns        map[[2]string]tableColumns // by database and table
	withNames      []string                   // every WITH alias name in the statement
	shadowed       map[string]bool            // see shadowedColumns
	runs           int
	reads          []tableRead
}

// visit collects the reads of sq and the SELECTs it runs. scopes holds the
// WITH aliases sq can read, outermost first.
func (collector *readCollector) visit(sq *parser.SelectQuery, scopes [][]withAlias) error {
	collector.runs++
	if collector.runs > maxSelectRuns {
		return fmt.Errorf("%w: runs over %d SELECTs", errUnestimable, maxSelectRuns)
	}
	if sq.With != nil {
		var aliases []withAlias
		for _, definition := range sq.With.CTEs {
			body, isBody := definition.Alias.(*parser.SelectQuery)
			name, named := cte.IdentName(definition.Expr)
			if isBody && named {
				aliases = append(aliases, withAlias{name: name, body: body})
			} else if err := collector.visitNested(definition, scopes); err != nil {
				return err
			}
		}
		scopes = append(slices.Clip(scopes), aliases)
	}
	if err := collector.readSource(sq, scopes); err != nil {
		return err
	}
	return collector.visitNested(sq, scopes)
}

// visitNested visits the SELECTs directly inside root, leaving out WITH alias
// bodies, which run where they are read.
func (collector *readCollector) visitNested(root parser.Expr, scopes [][]withAlias) error {
	nested := nestedSelects{root: root}
	if err := root.Accept(&nested); err != nil {
		return err
	}
	for _, sq := range nested.found {
		if err := collector.visit(sq, scopes); err != nil {
			return err
		}
	}
	return nil
}

// nestedSelects collects the SELECTs inside root that no other SELECT or WITH
// clause inside root encloses.
type nestedSelects struct {
	parser.DefaultASTVisitor
	root  parser.Expr
	depth int
	found []*parser.SelectQuery
}

func (visitor *nestedSelects) Enter(node parser.Expr) {
	switch typed := node.(type) {
	case *parser.SelectQuery:
		if node == visitor.root {
			return
		}
		if visitor.depth == 0 && !slices.Contains(visitor.found, typed) {
			visitor.found = append(visitor.found, typed)
		}
		visitor.depth++
	case *parser.WithClause:
		visitor.depth++
	}
}

func (visitor *nestedSelects) Leave(node parser.Expr) {
	switch node.(type) {
	case *parser.SelectQuery:
		if node != visitor.root {
			visitor.depth--
		}
	case *parser.WithClause:
		visitor.depth--
	}
}

// readSource collects the read of sq's FROM: a table, or the body of the WITH
// alias it names. A subquery is left to visitNested.
func (collector *readCollector) readSource(sq *parser.SelectQuery, scopes [][]withAlias) error {
	if sq.From == nil {
		return nil
	}
	joinTable, ok := sq.From.Expr.(*parser.JoinTableExpr)
	if !ok || joinTable.Table == nil {
		return fmt.Errorf("%w: reads %s", errUnestimable, parser.Format(sq.From.Expr))
	}
	source := joinTable.Table.Expr
	var qualifiers []string
	if aliased, ok := source.(*parser.AliasExpr); ok {
		if name, ok := cte.IdentName(aliased.Alias); ok {
			qualifiers = append(qualifiers, name)
		}
		source = aliased.Expr
	}
	switch named := source.(type) {
	case *parser.SubQuery, *parser.SelectQuery:
		return nil
	case *parser.TableIdentifier:
		if named.Table == nil {
			break
		}
		if named.Database == nil {
			if body, bodyScopes, ok := visibleAlias(scopes, named.Table.Name); ok {
				return collector.visit(body, bodyScopes)
			}
			if slices.Contains(collector.withNames, named.Table.Name) {
				return fmt.Errorf("%w: %s names a WITH alias out of scope", errUnestimable, named.Table.Name)
			}
		}
		return collector.readTable(sq, named, append(qualifiers, named.Table.Name))
	}
	return fmt.Errorf("%w: reads %s", errUnestimable, parser.Format(source))
}

// visibleAlias returns the body of the WITH alias name reads and the aliases
// that body can read: those defined before it. ClickHouse also resolves
// forward references; skipping them is conservative.
func visibleAlias(scopes [][]withAlias, name string) (*parser.SelectQuery, [][]withAlias, bool) {
	for level, aliases := range slices.Backward(scopes) {
		for index, alias := range slices.Backward(aliases) {
			if alias.name == name {
				return alias.body, append(slices.Clone(scopes[:level]), aliases[:index]), true
			}
		}
	}
	return nil, nil, false
}

// withAliasNames returns the name of every subquery-form WITH alias in stmt.
func withAliasNames(stmt *parser.SelectQuery) []string {
	var names []string
	parser.Walk(stmt, func(node parser.Expr) bool {
		if definition, ok := node.(*parser.CTEStmt); ok {
			if _, isBody := definition.Alias.(*parser.SelectQuery); isBody {
				if name, named := cte.IdentName(definition.Expr); named {
					names = append(names, name)
				}
			}
		}
		return true
	})
	return names
}

// readTable looks up table's primary key and collects its read in sq, where
// qualifiers name the table.
func (collector *readCollector) readTable(sq *parser.SelectQuery, table *parser.TableIdentifier, qualifiers []string) error {
	read := tableRead{database: databaseOf(table), table: table.Table.Name}
	if slices.Contains(systemDatabases, read.database) || strings.ContainsAny(read.database+read.table, "#`") {
		return fmt.Errorf("%w: %s has no partition catalog", errUnestimable, parser.Format(table))
	}
	primaryKey, err := collector.resolvePK(collector.ctx, collector.headers, read.database, read.table)
	if errors.Is(err, ErrPrimaryKeyNotFound) {
		return fmt.Errorf("%w: %w", errUnestimable, err)
	}
	if err != nil {
		return err
	}
	keyColumn, ok := namedColumn(primaryKey)
	if !ok {
		return fmt.Errorf("%w: %s has no leading primary-key column", errUnestimable, parser.Format(table))
	}
	read.filter, err = collector.catalogFilter(sq, read, keyColumn, qualifiers)
	if err != nil {
		return err
	}
	collector.reads = append(collector.reads, read)
	return nil
}

// catalogFilter bounds read to the window of the first range filter in sq on
// keyColumn, else on an identity ALIAS of it: one declared with keyColumn's
// type, or with type Date or Date32, which widens the window to whole days.
// It returns "" for a whole-table read.
func (collector *readCollector) catalogFilter(sq *parser.SelectQuery, read tableRead, keyColumn string, qualifiers []string) (string, error) {
	filters := rangeFilters(sq, qualifiers)
	otherColumns := false
	for _, filter := range filters {
		column := collector.filteredColumn(filter, keyColumn)
		if column == keyColumn {
			return catalogWindow(collector.timeRange, filter.byDay), nil
		}
		otherColumns = otherColumns || column != ""
	}
	if !otherColumns {
		return "", nil
	}
	tableKey := [2]string{read.database, read.table}
	columns, looked := collector.columns[tableKey]
	if !looked {
		var err error
		columns, err = collector.resolveColumns(collector.ctx, collector.headers, read.database, read.table)
		if err != nil {
			return "", err
		}
		collector.columns[tableKey] = columns
	}
	keyType := columns.types[keyColumn]
	keyAliases := identityAliases(columns.aliases, keyColumn)
	for _, filter := range filters {
		column := collector.filteredColumn(filter, keyColumn)
		if !slices.Contains(keyAliases, column) {
			continue
		}
		switch aliasType := columns.types[column]; {
		case keyType != "" && aliasType == keyType:
			return catalogWindow(collector.timeRange, filter.byDay), nil
		case isDateType(aliasType):
			return catalogWindow(collector.timeRange, true), nil
		}
	}
	return "", nil
}

// isDateType reports whether columnType is Date or Date32, also when wrapped
// in Nullable or LowCardinality.
func isDateType(columnType string) bool {
	for {
		inner, wrapped := strings.CutPrefix(columnType, "Nullable(")
		if !wrapped {
			inner, wrapped = strings.CutPrefix(columnType, "LowCardinality(")
		}
		if !wrapped {
			return columnType == "Date" || columnType == "Date32"
		}
		columnType = strings.TrimSuffix(inner, ")")
	}
}

// filteredColumn returns the column filter compares, or "" when its bare name
// reads an alias instead.
func (collector *readCollector) filteredColumn(filter rangeFilter, keyColumn string) string {
	column := filter.column
	if column == "" {
		column = keyColumn
	}
	if !filter.qualified && collector.shadowed[column] {
		return ""
	}
	return column
}

// shadowedColumns returns the names stmt aliases to anything but the column of
// that name. ClickHouse resolves a bare name to such an alias, so a macro on it
// filters the alias, not the column.
func shadowedColumns(stmt *parser.SelectQuery) map[string]bool {
	shadowed := map[string]bool{}
	define := func(alias *parser.Ident, expr parser.Expr) {
		if alias == nil {
			return
		}
		if column, isColumn := cte.IdentName(unwrapParens(expr)); !isColumn || column != alias.Name {
			shadowed[alias.Name] = true
		}
	}
	parser.Walk(stmt, func(node parser.Expr) bool {
		switch definition := node.(type) {
		case *parser.SelectItem:
			define(definition.Alias, definition.Expr)
		case *parser.ColumnExpr:
			define(definition.Alias, definition.Expr)
		case *parser.OrderExpr:
			define(definition.Alias, definition.Expr)
		case *parser.AliasExpr:
			switch definition.Expr.(type) {
			case *parser.TableIdentifier, *parser.TableFunctionExpr, *parser.SubQuery, *parser.SelectQuery:
			default:
				alias, _ := definition.Alias.(*parser.Ident)
				define(alias, definition.Expr)
			}
		case *parser.CTEStmt:
			if alias, ok := definition.Alias.(*parser.Ident); ok {
				define(alias, definition.Expr)
			}
		}
		return true
	})
	return shadowed
}

// rangeFilter is a column a dashboard time macro filters to the dashboard range.
type rangeFilter struct {
	column    string // "" for an argumentless macro, which filters the table's primary key
	qualified bool
	byDay     bool // compared as a Date
}

// rangeFilters returns the range filters of the dashboard time macros that are
// top-level conjuncts of sq's PREWHERE or WHERE, on a column bare or qualified
// by one of qualifiers.
func rangeFilters(sq *parser.SelectQuery, qualifiers []string) []rangeFilter {
	var filters []rangeFilter
	addColumn := func(arg parser.Expr, byDay bool) {
		if column, qualified, ok := qualifiedColumn(arg, qualifiers); ok {
			filters = append(filters, rangeFilter{column: column, qualified: qualified, byDay: byDay})
		}
	}
	for _, conjunct := range whereConjuncts(sq) {
		name, args := macroCall(conjunct)
		switch {
		case (name == "$__timeFilter" || name == "$__timeFilter_ms") && len(args) == 0:
			filters = append(filters, rangeFilter{})
		case (name == "$__timeFilter" || name == "$__timeFilter_ms") && len(args) == 1:
			addColumn(args[0], false)
		case name == "$__dateFilter" && len(args) == 1:
			addColumn(args[0], true)
		case (name == "$__dateTimeFilter" || name == "$__dt") && len(args) == 2:
			addColumn(args[1], false)
			addColumn(args[0], true)
		}
	}
	return filters
}

// macroCall returns the name and arguments of a macro conjunct, or "".
func macroCall(conjunct parser.Expr) (string, []parser.Expr) {
	switch call := conjunct.(type) {
	case *parser.Ident:
		return call.Name, nil
	case *parser.FunctionExpr:
		if call.Name == nil {
			return "", nil
		}
		if call.Params == nil || call.Params.Items == nil {
			return call.Name.Name, nil
		}
		return call.Name.Name, call.Params.Items.Items
	}
	return "", nil
}

// qualifiedColumn returns the column arg names, bare or qualified by one of
// qualifiers.
func qualifiedColumn(arg parser.Expr, qualifiers []string) (column string, qualified bool, ok bool) {
	switch reference := unwrapParens(arg).(type) {
	case *parser.Ident:
		return reference.Name, false, true
	case *parser.Path:
		if len(reference.Fields) == 2 && slices.Contains(qualifiers, reference.Fields[0].Name) {
			return reference.Fields[1].Name, true, true
		}
	}
	return "", false, false
}

// catalogWindow is the catalog filter for the partitions overlapping
// timeRange, widened to whole seconds, or when byDay to whole days and two
// more on each side: the macro and ClickHouse may each read the Date in
// another timezone than timeRange's.
func catalogWindow(timeRange backend.TimeRange, byDay bool) string {
	from := timeRange.From.Truncate(time.Second)
	to := timeRange.To.Truncate(time.Second)
	if to.Before(timeRange.To) {
		to = to.Add(time.Second)
	}
	if byDay {
		from = startOfDay(timeRange.From).AddDate(0, 0, -2)
		to = startOfDay(timeRange.To).AddDate(0, 0, 3)
	}
	return fmt.Sprintf("max_timestamp >= %s AND min_timestamp <= %s", timeToDateTime(from), timeToDateTime(to))
}

// startOfDay is the start of moment's day in its own location.
func startOfDay(moment time.Time) time.Time {
	year, month, day := moment.Date()
	return time.Date(year, month, day, 0, 0, 0, 0, moment.Location())
}

// whereConjuncts returns the top-level AND conjuncts of sq's PREWHERE, then WHERE.
func whereConjuncts(sq *parser.SelectQuery) []parser.Expr {
	var conjuncts []parser.Expr
	if sq.Prewhere != nil {
		conjuncts = appendConjuncts(conjuncts, sq.Prewhere.Expr)
	}
	if sq.Where != nil {
		conjuncts = appendConjuncts(conjuncts, sq.Where.Expr)
	}
	return conjuncts
}

func appendConjuncts(conjuncts []parser.Expr, expr parser.Expr) []parser.Expr {
	expr = unwrapParens(expr)
	if and, ok := expr.(*parser.BinaryOperation); ok && strings.EqualFold(string(and.Operation), parser.KeywordAnd) {
		return appendConjuncts(appendConjuncts(conjuncts, and.LeftExpr), and.RightExpr)
	}
	return append(conjuncts, expr)
}

// unwrapParens strips parentheses, which parse as a one-item ParamExprList.
func unwrapParens(expr parser.Expr) parser.Expr {
	for {
		switch wrapped := expr.(type) {
		case *parser.ParamExprList:
			if wrapped.ColumnArgList != nil || wrapped.Items == nil || len(wrapped.Items.Items) != 1 {
				return expr
			}
			expr = wrapped.Items.Items[0]
		case *parser.ColumnExpr:
			expr = wrapped.Expr
		default:
			return expr
		}
	}
}

// hiddenReader returns the first function or IN in stmt that reads a table
// outside any FROM, or "".
func hiddenReader(stmt *parser.SelectQuery) string {
	reader := ""
	parser.Walk(stmt, func(node parser.Expr) bool {
		if call, ok := node.(*parser.FunctionExpr); ok && call.Name != nil {
			name := strings.ToLower(call.Name.Name)
			if strings.HasPrefix(name, "joinget") || strings.HasPrefix(name, "dictget") || name == "dicthas" || name == "dictisin" {
				reader = call.Name.Name
			}
		}
		if table := inTable(node); table != nil {
			reader = "IN " + parser.Format(table)
		}
		return reader == ""
	})
	return reader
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
