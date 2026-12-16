package plugin

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hydrolix/clickhouse-sql-parser/parser"
	"github.com/hydrolix/plugin/pkg/plugin/cte"
)

// keyColumns describes how a table's primary timestamp can be named in a predicate.
type keyColumns struct {
	column    string                   // leading primary-key column
	identity  []string                 // aliases whose expression is the column itself
	monotonic map[string]monotonicCall // aliases that are a non-decreasing function of the column
	opaque    []string                 // other aliases whose expression references the column
	// ambiguous maps a name that may resolve to either of two meanings, each
	// the column or a monotonic call of it, to those meanings.
	ambiguous map[string][2]monotonicCall
}

// monotonicCall is an alias expression function(column, extraArgs...); the
// zero value is the column itself.
type monotonicCall struct {
	function  string   // e.g. "toStartOfDay"
	extraArgs []string // formatted arguments after the column
}

func (call monotonicCall) apply(timestamp string) string {
	if call.function == "" {
		return timestamp
	}
	return call.function + "(" + strings.Join(append([]string{timestamp}, call.extraArgs...), ", ") + ")"
}

func (call monotonicCall) equal(other monotonicCall) bool {
	return call.function == other.function && slices.Equal(call.extraArgs, other.extraArgs)
}

// catalogKey spells an operand naming the key over the catalog timestamps:
// lower over max_timestamp in a lower bound, upper over min_timestamp in an
// upper bound.
type catalogKey struct {
	lower, upper func(timestamp string) string
}

var errUnestimable = errors.New("query cannot be estimated")

// catalogFilter returns the catalog WHERE for rows read by sq; "" means every
// partition. readerBounds is false when the statement may not push its
// readers' predicates down.
func (g selectGraph) catalogFilter(sq *parser.SelectQuery, keys keyColumns, qualifiers []string, readerBounds bool) (string, error) {
	scopes := g.keyScopes(keys)
	scopes.readerBounds = readerBounds
	terms, err := g.catalogTerms(sq, scopes, qualifiers, scopes.redefined(scopes.base, sq), map[*parser.SelectQuery]bool{})
	if err != nil {
		return "", err
	}
	return strings.Join(terms, " AND "), nil
}

// joinedCatalogFilter is catalogFilter for one table of sq's JOIN: sq's
// readers do not bound it, and only columns qualified by one of qualifiers
// name its key, since a bare column may belong to another table.
func (g selectGraph) joinedCatalogFilter(sq *parser.SelectQuery, keys keyColumns, qualifiers []string) (string, error) {
	qualified := g.keyScopes(keys).redefined(keys, sq)
	terms, err := ownCatalogTerms(sq, keyReferences{qualified: qualified, qualifiers: qualifiers})
	if err != nil {
		return "", err
	}
	return strings.Join(terms, " AND "), nil
}

// catalogTerms returns the parenthesised catalog predicates, to be ANDed, for
// rows read by sq: its own, and the OR of its readers' (the validator's rule)
// when sq propagates them. A column qualified by one of qualifiers names a
// source column, so it resolves through qualifiedKeys, not sq's own aliases.
func (g selectGraph) catalogTerms(sq *parser.SelectQuery, scopes keyScopes, qualifiers []string, qualifiedKeys keyColumns,
	visiting map[*parser.SelectQuery]bool) ([]string, error) {
	keys := scopes.in(sq)
	terms, err := ownCatalogTerms(sq, keyReferences{bare: keys, qualified: qualifiedKeys, qualifiers: qualifiers})
	if err != nil {
		return nil, err
	}
	readers := g.readers[sq]
	if len(readers) == 0 || visiting[sq] || !scopes.readerBounds || !g.propagates(sq, keys, qualifiers) {
		return terms, nil
	}
	visiting[sq] = true
	defer delete(visiting, sq)
	alternatives := make([]string, 0, len(readers))
	unbounded := false
	for _, reader := range readers {
		readerTerms, err := g.catalogTerms(reader, scopes, sourceQualifiers(reader), scopes.hidden, visiting)
		if err != nil {
			return nil, err
		}
		switch len(readerTerms) {
		case 0:
			unbounded = true
		case 1:
			alternatives = append(alternatives, readerTerms[0])
		default:
			alternatives = append(alternatives, "("+strings.Join(readerTerms, " AND ")+")")
		}
	}
	if unbounded {
		return terms, nil
	}
	return append(terms, "("+strings.Join(alternatives, " OR ")+")"), nil
}

// propagates reports whether the predicates of sq's readers bound the rows sq
// reads. Only a plain body qualifies: a single SELECT, read only as its
// readers' single source, passing the key through unchanged, with no DISTINCT
// ON, LIMIT, LIMIT BY, OFFSET, TOP, window, or grouping beyond a plain GROUP BY.
func (g selectGraph) propagates(sq *parser.SelectQuery, keys keyColumns, qualifiers []string) bool {
	for _, reader := range g.readers[sq] {
		if g.source(reader) != sq {
			return false
		}
	}
	return sq.Union == nil && sq.Except == nil && sq.Intersect == nil &&
		sq.DistinctOn == nil && sq.Limit == nil && sq.LimitBy == nil && sq.Top == nil && sq.Window == nil &&
		!sq.WithTotal && plainGrouping(sq.GroupBy) && !hasWindowFunction(sq) &&
		keys.passedThrough(sq, qualifiers) && g.onlyReadAsSource(sq)
}

func plainGrouping(groupBy *parser.GroupByClause) bool {
	return groupBy == nil ||
		(groupBy.AggregateType == "" && !groupBy.WithRollup && !groupBy.WithCube && !groupBy.WithTotals)
}

func hasWindowFunction(sq *parser.SelectQuery) bool {
	windowed := false
	isWindow := func(node parser.Expr) bool {
		_, found := node.(*parser.WindowFunctionExpr)
		windowed = windowed || found
		return !windowed
	}
	for _, item := range sq.SelectItems {
		parser.Walk(item, isWindow)
	}
	if sq.OrderBy != nil {
		parser.Walk(sq.OrderBy, isWindow)
	}
	return windowed
}

// onlyReadAsSource reports whether every use of sq is a SELECT reading it as
// its only source. A FROM subquery has one use; a WITH alias may also be
// joined, used with IN, and so on.
func (g selectGraph) onlyReadAsSource(sq *parser.SelectQuery) bool {
	for name, body := range g.cteBodies {
		if slices.Contains(setBranches(body), sq) {
			// newSelectGraph lists the statement itself first.
			return mentions(g.selects[0], name) == len(g.readers[sq])
		}
	}
	return true
}

// mentions counts the identifiers in stmt that could name the WITH alias name:
// not its definition, a qualifier, a database-qualified table or a function.
func mentions(stmt *parser.SelectQuery, name string) int {
	notUses := map[*parser.Ident]bool{}
	count := 0
	parser.Walk(stmt, func(node parser.Expr) bool {
		switch named := node.(type) {
		case *parser.CTEStmt:
			if definition, ok := named.Expr.(*parser.Ident); ok {
				notUses[definition] = true
			}
		case *parser.Path:
			for _, field := range named.Fields {
				notUses[field] = true
			}
		case *parser.NestedIdentifier:
			notUses[named.Ident] = true
			notUses[named.DotIdent] = true
		case *parser.TableIdentifier:
			if named.Database != nil {
				notUses[named.Table] = true
			}
		case *parser.FunctionExpr:
			notUses[named.Name] = true
		case *parser.Ident:
			if named.Name == name && !notUses[named] {
				count++
			}
		}
		return true
	})
	return count
}

// passedThrough reports whether sq's SELECT list exposes the key unchanged
// under a key name: through `*`, bare, or aliased to a key name.
func (keys keyColumns) passedThrough(sq *parser.SelectQuery, qualifiers []string) bool {
	for _, item := range sq.SelectItems {
		if star, ok := item.Expr.(*parser.Ident); ok && star.Name == "*" && len(item.Modifiers) == 0 && item.Alias == nil {
			return true
		}
		if keys.namesKey(item.Expr, qualifiers) && (item.Alias == nil || keys.isKeyName(item.Alias.Name)) {
			return true
		}
	}
	return false
}

// keyScopes applies a statement's alias definitions (SELECT items, nested
// `expr AS name`, ORDER BY `expr AS name`, `WITH expr AS name`) that reuse a key
// name, other than `name AS name`. In the SELECT owning the definition the name
// may mean the alias or, by settings such as prefer_column_name_to_alias, the
// column; see redefined. Every other SELECT loses the name.
type keyScopes struct {
	base         keyColumns
	hidden       keyColumns // base without the redefined names
	owned        map[*parser.SelectQuery][]aliasDefinition
	readerBounds bool // readers' predicates may bound what they read
}

type aliasDefinition struct {
	name string
	expr parser.Expr
}

func (g selectGraph) keyScopes(keys keyColumns) keyScopes {
	owners := map[*parser.Ident]*parser.SelectQuery{}
	expressions := map[*parser.Ident]parser.Expr{}
	// Outer SELECTs come first, so the innermost one ends up owning a definition.
	for _, sq := range g.selects {
		parser.Walk(sq, func(node parser.Expr) bool {
			var name *parser.Ident
			var expr parser.Expr
			switch defining := node.(type) {
			case *parser.SelectItem:
				name, expr = defining.Alias, defining.Expr
			case *parser.ColumnExpr:
				name, expr = defining.Alias, defining.Expr
			case *parser.OrderExpr:
				name, expr = defining.Alias, defining.Expr
			case *parser.CTEStmt:
				name, _ = defining.Alias.(*parser.Ident)
				expr = defining.Expr
			}
			if name == nil || !keys.hasName(name.Name) {
				return true
			}
			if itself, ok := cte.IdentName(unwrapParens(expr)); !ok || itself != name.Name {
				owners[name], expressions[name] = sq, expr
			}
			return true
		})
	}
	scopes := keyScopes{base: keys, hidden: keys.clone(), owned: map[*parser.SelectQuery][]aliasDefinition{}}
	for name, owner := range owners {
		scopes.hidden.forget(name.Name)
		scopes.owned[owner] = append(scopes.owned[owner], aliasDefinition{name: name.Name, expr: expressions[name]})
	}
	return scopes
}

// in returns the key names an unqualified column of sq sees.
func (scopes keyScopes) in(sq *parser.SelectQuery) keyColumns {
	return scopes.redefined(scopes.hidden, sq)
}

// redefined returns visible with the names sq's definitions redefine. Such a
// name means the alias or the base column. When both meanings are the key or
// a monotonic call of it, it names the key: as one of them when they agree,
// otherwise ambiguously. Any other name names nothing. A definition's
// expression sees the key names sq leaves alone, and its own name, as in
// `toStartOfHour(ts) AS ts`.
func (scopes keyScopes) redefined(visible keyColumns, sq *parser.SelectQuery) keyColumns {
	keys := visible.clone()
	for _, definition := range scopes.owned[sq] {
		keys.forget(definition.name)
		seen := scopes.base.clone()
		for _, other := range scopes.owned[sq] {
			if other.name != definition.name {
				seen.forget(other.name)
			}
		}
		var aliasMeaning monotonicCall
		if !seen.namesKey(definition.expr, nil) {
			call, ok := monotonicCallOf(definition.expr, seen.keyNames())
			if !ok {
				continue
			}
			aliasMeaning = call
		}
		columnMeaning, ok := scopes.base.meaning(definition.name)
		if !ok {
			continue
		}
		switch {
		case !aliasMeaning.equal(columnMeaning):
			if keys.ambiguous == nil {
				keys.ambiguous = map[string][2]monotonicCall{}
			}
			keys.ambiguous[definition.name] = [2]monotonicCall{aliasMeaning, columnMeaning}
		case aliasMeaning.function == "":
			keys.identity = append(keys.identity, definition.name)
		default:
			if keys.monotonic == nil {
				keys.monotonic = map[string]monotonicCall{}
			}
			keys.monotonic[definition.name] = aliasMeaning
		}
	}
	return keys
}

// meaning returns the key, as the zero call, or the monotonic call of it that
// name stands for.
func (keys keyColumns) meaning(name string) (monotonicCall, bool) {
	if keys.isKeyName(name) {
		return monotonicCall{}, true
	}
	call, ok := keys.monotonic[name]
	return call, ok
}

func (keys keyColumns) clone() keyColumns {
	return keyColumns{
		column:    keys.column,
		identity:  slices.Clone(keys.identity),
		monotonic: maps.Clone(keys.monotonic),
		opaque:    slices.Clone(keys.opaque),
		ambiguous: maps.Clone(keys.ambiguous),
	}
}

// forget stops name from naming the key in any way.
func (keys *keyColumns) forget(name string) {
	if keys.column == name {
		keys.column = ""
	}
	keys.identity = slices.DeleteFunc(keys.identity, func(alias string) bool { return alias == name })
	keys.opaque = slices.DeleteFunc(keys.opaque, func(alias string) bool { return alias == name })
	delete(keys.monotonic, name)
	delete(keys.ambiguous, name)
}

// keyNames returns the names under which the key itself is visible.
func (keys keyColumns) keyNames() []string {
	if keys.column == "" {
		return keys.identity
	}
	return append([]string{keys.column}, keys.identity...)
}

func (keys keyColumns) isKeyName(name string) bool {
	return slices.Contains(keys.keyNames(), name)
}

func (keys keyColumns) hasName(name string) bool {
	_, monotonic := keys.monotonic[name]
	return keys.isKeyName(name) || monotonic || slices.Contains(keys.opaque, name)
}

// namesKey reports whether expr is a column reference to the key itself.
func (keys keyColumns) namesKey(expr parser.Expr, qualifiers []string) bool {
	name, ok := namedOperand(unwrapParens(expr), qualifiers, true)
	return ok && keys.isKeyName(name)
}

// keyReferences resolves the column references of one SELECT to the key.
type keyReferences struct {
	bare       keyColumns // for an unqualified column; empty when it may belong to another table
	qualified  keyColumns // for a column qualified by one of qualifiers
	qualifiers []string
}

// ownCatalogTerms bounds the key from the top-level AND conjuncts of sq's
// PREWHERE, then WHERE.
func ownCatalogTerms(sq *parser.SelectQuery, references keyReferences) ([]string, error) {
	var conjuncts []parser.Expr
	if sq.Prewhere != nil {
		conjuncts = appendConjuncts(conjuncts, sq.Prewhere.Expr)
	}
	if sq.Where != nil {
		conjuncts = appendConjuncts(conjuncts, sq.Where.Expr)
	}
	var terms []string
	for _, conjunct := range conjuncts {
		conjunctTerms, err := keyBounds(conjunct, references)
		if err != nil {
			return nil, err
		}
		terms = append(terms, conjunctTerms...)
	}
	return terms, nil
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

// flippedComparison maps `value op key` to `key op value`.
var flippedComparison = map[parser.TokenKind]parser.TokenKind{
	parser.TokenKindGE:       parser.TokenKindLE,
	parser.TokenKindGT:       parser.TokenKindLT,
	parser.TokenKindLE:       parser.TokenKindGE,
	parser.TokenKindLT:       parser.TokenKindGT,
	parser.TokenKindSingleEQ: parser.TokenKindSingleEQ,
	parser.TokenKindDoubleEQ: parser.TokenKindDoubleEQ,
}

// keyBounds returns the catalog predicates one conjunct implies.
func keyBounds(conjunct parser.Expr, references keyReferences) ([]string, error) {
	switch predicate := conjunct.(type) {
	case *parser.BinaryOperation:
		operation, isComparison := flippedComparison[predicate.Operation]
		if !isComparison || predicate.HasNot {
			return nil, nil
		}
		left, right := unwrapParens(predicate.LeftExpr), unwrapParens(predicate.RightExpr)
		leftKey, err := references.operandTimestamp(left)
		if err != nil {
			return nil, err
		}
		rightKey, err := references.operandTimestamp(right)
		if err != nil {
			return nil, err
		}
		switch {
		case leftKey != nil && rightKey == nil:
			return comparisonBounds(leftKey, predicate.Operation, right), nil
		case rightKey != nil && leftKey == nil:
			return comparisonBounds(rightKey, operation, left), nil
		}
	case *parser.BetweenClause:
		if predicate.Not {
			return nil, nil
		}
		key, err := references.operandTimestamp(unwrapParens(predicate.Expr))
		if err != nil || key == nil || !columnFree(predicate.Between) || !columnFree(predicate.And) {
			return nil, err
		}
		return []string{lowerBound(key, predicate.Between), upperBound(key, predicate.And)}, nil
	}
	return nil, nil
}

// comparisonBounds bounds `key operation value`.
func comparisonBounds(key *catalogKey, operation parser.TokenKind, value parser.Expr) []string {
	if !columnFree(value) {
		return nil
	}
	switch operation {
	case parser.TokenKindGE, parser.TokenKindGT:
		return []string{lowerBound(key, value)}
	case parser.TokenKindLE, parser.TokenKindLT:
		return []string{upperBound(key, value)}
	default:
		return []string{lowerBound(key, value), upperBound(key, value)}
	}
}

func lowerBound(key *catalogKey, value parser.Expr) string {
	return "(" + key.lower("max_timestamp") + " >= (" + parser.Format(value) + "))"
}

func upperBound(key *catalogKey, value parser.Expr) string {
	return "(" + key.upper("min_timestamp") + " <= (" + parser.Format(value) + "))"
}

// operandTimestamp returns how the catalog spells an operand naming the key,
// or nil for any other operand.
func (references keyReferences) operandTimestamp(operand parser.Expr) (*catalogKey, error) {
	switch reference := operand.(type) {
	case *parser.Ident:
		return references.bare.timestamp(reference.Name)
	case *parser.Path:
		if len(reference.Fields) == 2 && slices.Contains(references.qualifiers, reference.Fields[0].Name) {
			return references.qualified.timestamp(reference.Fields[1].Name)
		}
	}
	return nil, nil
}

// timestamp returns how the catalog spells a column named name, or nil when
// name is not the key.
func (keys keyColumns) timestamp(name string) (*catalogKey, error) {
	if call, ok := keys.meaning(name); ok {
		return &catalogKey{lower: call.apply, upper: call.apply}, nil
	}
	if meanings, ok := keys.ambiguous[name]; ok {
		// Every meaning rounds the key down: a lower bound on either holds
		// for the key, and an upper bound on the key holds for both.
		return &catalogKey{
			lower: monotonicCall{}.apply,
			upper: func(timestamp string) string { return roundedDown(meanings, timestamp) },
		}, nil
	}
	if slices.Contains(keys.opaque, name) {
		return nil, fmt.Errorf("%w: `%s` is derived from the primary key", errUnestimable, name)
	}
	return nil, nil
}

// roundedDown spells the smaller of two meanings of timestamp.
func roundedDown(meanings [2]monotonicCall, timestamp string) string {
	switch {
	case meanings[0].function == "":
		return meanings[1].apply(timestamp)
	case meanings[1].function == "":
		return meanings[0].apply(timestamp)
	}
	return "least(" + meanings[0].apply(timestamp) + ", " + meanings[1].apply(timestamp) + ")"
}

// namedOperand returns the column an operand names: bare when bareNames, or
// qualified by one of qualifiers.
func namedOperand(operand parser.Expr, qualifiers []string, bareNames bool) (string, bool) {
	switch reference := operand.(type) {
	case *parser.Ident:
		return reference.Name, bareNames
	case *parser.Path:
		if len(reference.Fields) == 2 && slices.Contains(qualifiers, reference.Fields[0].Name) {
			return reference.Fields[1].Name, true
		}
	}
	return "", false
}

// sourceQualifiers returns the names a qualified column may use for sq's only
// FROM source: its alias, and the table or WITH alias it names.
func sourceQualifiers(sq *parser.SelectQuery) []string {
	if sq.From == nil {
		return nil
	}
	return qualifierNames(sq.From.Expr)
}

// qualifierNames returns the names a qualified column may use for one FROM
// source: its alias, and the table or WITH alias it names.
func qualifierNames(source parser.Expr) []string {
	joinTable, ok := source.(*parser.JoinTableExpr)
	if !ok || joinTable.Table == nil {
		return nil
	}
	var names []string
	named := joinTable.Table.Expr
	if aliased, ok := named.(*parser.AliasExpr); ok {
		if name, ok := cte.IdentName(aliased.Alias); ok {
			names = append(names, name)
		}
		named = aliased.Expr
	}
	if table, ok := named.(*parser.TableIdentifier); ok && table.Table != nil {
		names = append(names, table.Table.Name)
	}
	return names
}

// columnFree reports whether expr reads no column, runs no subquery and calls
// no function whose value varies by row.
func columnFree(expr parser.Expr) bool {
	columns, subquery := readColumns(expr)
	return len(columns) == 0 && !subquery && !callsRowVarying(expr)
}

// rowVaryingFunctions vary by row or block, lower-cased; rand covers every
// rand* and random* function.
var rowVaryingFunctions = []string{"rownumberinallblocks", "rownumberinblock", "blocknumber", "arrayjoin"}

func callsRowVarying(expr parser.Expr) bool {
	found := false
	parser.Walk(expr, func(node parser.Expr) bool {
		if call, ok := node.(*parser.FunctionExpr); ok && call.Name != nil {
			name := strings.ToLower(call.Name.Name)
			found = strings.HasPrefix(name, "rand") || strings.HasPrefix(name, "generateuuid") ||
				slices.Contains(rowVaryingFunctions, name)
		}
		return !found
	})
	return found
}

// readColumns returns every identifier expr reads as a column (each part of a
// qualified name) and whether it runs a subquery. Function names, INTERVAL
// units and CAST types are not columns.
func readColumns(expr parser.Expr) (columns []string, subquery bool) {
	notColumns := map[*parser.Ident]bool{}
	parser.Walk(expr, func(node parser.Expr) bool {
		switch named := node.(type) {
		case *parser.FunctionExpr:
			notColumns[named.Name] = true
		case *parser.IntervalExpr:
			notColumns[named.Unit] = true
		case *parser.CastExpr:
			parser.Walk(named.AsType, func(typeNode parser.Expr) bool {
				if typeName, ok := typeNode.(*parser.Ident); ok {
					notColumns[typeName] = true
				}
				return true
			})
		}
		return true
	})
	parser.Walk(expr, func(node parser.Expr) bool {
		switch read := node.(type) {
		case *parser.Ident:
			if !notColumns[read] {
				columns = append(columns, read.Name)
			}
		case *parser.SubQuery, *parser.SelectQuery:
			subquery = true
		}
		return true
	})
	return columns, subquery
}

// classifyAliases sorts a table's ALIAS columns (name -> expression) by how
// they relate to its primary-key column.
func classifyAliases(column string, aliases map[string]string) keyColumns {
	keys := keyColumns{column: column}
	for name, expression := range aliases {
		parsed, ok := parseExpression(expression)
		if !ok {
			continue
		}
		if target, ok := cte.IdentName(parsed); ok {
			if target == column {
				keys.identity = append(keys.identity, name)
			}
			continue
		}
		if call, ok := monotonicCallOf(parsed, []string{column}); ok {
			if keys.monotonic == nil {
				keys.monotonic = map[string]monotonicCall{}
			}
			keys.monotonic[name] = call
			continue
		}
		if columns, _ := readColumns(parsed); slices.Contains(columns, column) {
			keys.opaque = append(keys.opaque, name)
		}
	}
	slices.Sort(keys.identity)
	slices.Sort(keys.opaque)
	return keys
}

func parseExpression(expression string) (parser.Expr, bool) {
	stmts, err := parser.NewParser("SELECT " + expression).ParseStmts()
	if err != nil || len(stmts) != 1 {
		return nil, false
	}
	sel, ok := stmts[0].(*parser.SelectQuery)
	if !ok || len(sel.SelectItems) != 1 {
		return nil, false
	}
	return sel.SelectItems[0].Expr, true
}

// monotonicCallOf matches toStartOf*(key, …), toDate(key, …) and
// toDateTime(key, …), key one of keyNames, whose other arguments read no column.
func monotonicCallOf(expr parser.Expr, keyNames []string) (monotonicCall, bool) {
	call, ok := expr.(*parser.FunctionExpr)
	if !ok || call.Params == nil || call.Params.ColumnArgList != nil || call.Params.Items == nil || len(call.Params.Items.Items) == 0 {
		return monotonicCall{}, false
	}
	function := call.Name.Name
	if !strings.HasPrefix(function, "toStartOf") && function != "toDate" && function != "toDateTime" {
		return monotonicCall{}, false
	}
	args := call.Params.Items.Items
	if name, ok := cte.IdentName(unwrapParens(args[0])); !ok || !slices.Contains(keyNames, name) {
		return monotonicCall{}, false
	}
	result := monotonicCall{function: function}
	for _, arg := range args[1:] {
		if !columnFree(arg) {
			return monotonicCall{}, false
		}
		result.extraArgs = append(result.extraArgs, parser.Format(arg))
	}
	return result, true
}
