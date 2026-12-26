package query

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/expr-lang/expr/ast"
)

// reDoSPattern detects potentially dangerous regex patterns that can cause catastrophic backtracking.
// Matches nested quantifiers like (a+)+, (a*)+, (a|a)+, etc.
var reDoSPattern = regexp.MustCompile(`\([^)]*[+*][^)]*\)[+*]|\([^)]*\|[^)]*\)[+*]`)

// SQLBuilder converts parsed expressions to ClickHouse SQL.
type SQLBuilder struct {
	fields map[string]FieldDef
}

// NewSQLBuilder creates a new SQL builder.
func NewSQLBuilder(fields map[string]FieldDef) *SQLBuilder {
	return &SQLBuilder{fields: fields}
}

// CurrentTime is bound once per storage query, including all its page and count reads.
type CurrentTime struct{}

// BuildResult contains the generated SQL and parameters.
type BuildResult struct {
	SQL  string
	Args []any
}

// Build generates SQL WHERE clause from a parsed query.
func (b *SQLBuilder) Build(pq *ParsedQuery) (*BuildResult, error) {
	v := &sqlVisitor{
		fields: b.fields,
		args:   make([]any, 0),
	}

	node := pq.Node()
	sql, err := v.visit(&node)
	if err != nil {
		return nil, err
	}

	return &BuildResult{
		SQL:  sql,
		Args: v.args,
	}, nil
}

// sqlVisitor traverses AST and generates SQL.
type sqlVisitor struct {
	fields map[string]FieldDef
	args   []any
}

func (v *sqlVisitor) visit(node *ast.Node) (string, error) {
	switch n := (*node).(type) {
	case *ast.BinaryNode:
		return v.visitBinary(n)
	case *ast.UnaryNode:
		return v.visitUnary(n)
	case *ast.IdentifierNode:
		return v.visitIdentifier(n)
	case *ast.StringNode:
		return v.visitString(n)
	case *ast.IntegerNode:
		return v.visitInteger(n)
	case *ast.FloatNode:
		return v.visitFloat(n)
	case *ast.BoolNode:
		return v.visitBool(n)
	case *ast.ArrayNode:
		return v.visitArray(n)
	case *ast.ConstantNode:
		return v.visitConstant(n)
	case *ast.CallNode:
		return v.visitCall(n)
	case *ast.MemberNode:
		return v.visitMember(n)
	case *ast.NilNode:
		return "NULL", nil
	default:
		return "", fmt.Errorf("unsupported node type: %T", n)
	}
}

func (v *sqlVisitor) visitBinary(n *ast.BinaryNode) (string, error) {
	// Handle string function calls like message contains "error"
	if v.isStringMethodCall(n) {
		return v.handleStringMethod(n)
	}

	if n.Operator == "in" {
		return v.visitIn(n)
	}

	op, err := v.mapOperator(n.Operator)
	if err != nil {
		return "", err
	}

	// A JSON value is compared as a number or as a text, after the other side.
	asNumber := v.isNumber(n.Left) || v.isNumber(n.Right) || isArithmetic(n.Operator)
	left, err := v.visitOperand(n.Left, n.Right, asNumber)
	if err != nil {
		return "", err
	}
	right, err := v.visitOperand(n.Right, n.Left, asNumber)
	if err != nil {
		return "", err
	}

	// A missing or other value is no number: the answer must not be NULL, or
	// "not" would leave the entry out.
	if asNumber && !isArithmetic(n.Operator) && (hasMember(n.Left) || hasMember(n.Right)) {
		otherwise := 0
		if n.Operator == "!=" {
			otherwise = 1
		}
		return fmt.Sprintf("ifNull(%s %s %s, %d)", left, op, right, otherwise), nil
	}

	return fmt.Sprintf("(%s %s %s)", left, op, right), nil
}

func (v *sqlVisitor) visitOperand(node, other ast.Node, asNumber bool) (string, error) {
	if b, ok := node.(*ast.BoolNode); ok && isMember(other) {
		v.args = append(v.args, strconv.FormatBool(b.Value))
		return "?", nil
	}

	sql, err := v.visit(&node)
	if err != nil {
		return "", err
	}

	switch {
	case isMember(node) && asNumber:
		return fmt.Sprintf("toFloat64OrNull(%s)", sql), nil
	case isMember(node) || v.isStringField(node):
		// Texts are compared without regard to case; literals are lowered already.
		return fmt.Sprintf("lowerUTF8(%s)", sql), nil
	}
	return sql, nil
}

// visitIn handles "x in [...]".
func (v *sqlVisitor) visitIn(n *ast.BinaryNode) (string, error) {
	items, ok := listItems(n.Right)
	if !ok {
		return "", fmt.Errorf("\"in\" needs a list of values, such as [1, 2]")
	}
	// A JSON value is looked up among the numbers as a number and among the
	// texts as a text.
	var numbers, texts []any
	for _, item := range items {
		switch item := item.(type) {
		case nil: // equals nothing
		case string:
			texts = append(texts, strings.ToLower(item))
		case bool:
			texts = append(texts, strconv.FormatBool(item))
		default:
			numbers = append(numbers, item)
		}
	}
	if !isMember(n.Left) {
		if v.isStringField(n.Left) {
			numbers, texts = nil, append(texts, numbers...)
		} else {
			numbers, texts = append(numbers, texts...), nil
		}
	}

	var parts []string
	for _, group := range []struct {
		values   []any
		asNumber bool
	}{{numbers, isMember(n.Left)}, {texts, false}} {
		if len(group.values) == 0 {
			continue
		}
		left, err := v.visit(&n.Left)
		if err != nil {
			return "", err
		}
		switch {
		case group.asNumber:
			left = fmt.Sprintf("toFloat64OrNull(%s)", left)
		case isMember(n.Left) || v.hasCapitals(n.Left):
			left = fmt.Sprintf("lowerUTF8(%s)", left)
		}
		v.args = append(v.args, group.values...)
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(group.values)), ", ")
		part := fmt.Sprintf("%s IN (%s)", left, marks)
		if group.asNumber {
			part = fmt.Sprintf("ifNull(%s, 0)", part)
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return "0", nil
	}
	if len(parts) == 1 {
		return parts[0], nil
	}
	return "(" + strings.Join(parts, " OR ") + ")", nil
}

// hasCapitals tells whether a column may hold capital letters. The others stay
// bare, so that the sorting key and indexes serve them.
func (v *sqlVisitor) hasCapitals(node ast.Node) bool {
	ident, ok := node.(*ast.IdentifierNode)
	return ok && (ident.Value == "source" || ident.Value == "http_method" || ident.Value == "agent_id")
}

// listItems returns the values of a list of literals, also when expr has
// optimized it into a constant.
func listItems(node ast.Node) ([]any, bool) {
	switch n := node.(type) {
	case *ast.ArrayNode:
		items := make([]any, 0, len(n.Nodes))
		for _, element := range n.Nodes {
			switch e := element.(type) {
			case *ast.NilNode:
				items = append(items, nil)
			case *ast.StringNode:
				items = append(items, e.Value)
			case *ast.IntegerNode:
				items = append(items, e.Value)
			case *ast.FloatNode:
				items = append(items, e.Value)
			case *ast.BoolNode:
				items = append(items, e.Value)
			default:
				return nil, false
			}
		}
		return items, true
	case *ast.ConstantNode:
		switch list := n.Value.(type) {
		case []any:
			return list, true
		case map[int]struct{}:
			return anySlice(slices.Sorted(maps.Keys(list))), true
		case map[string]struct{}:
			return anySlice(slices.Sorted(maps.Keys(list))), true
		}
	}
	return nil, false
}

func anySlice[T any](values []T) []any {
	items := make([]any, len(values))
	for i, value := range values {
		items[i] = value
	}
	return items
}

func isMember(node ast.Node) bool {
	_, ok := node.(*ast.MemberNode)
	return ok
}

// hasMember tells whether a JSON value takes part in an operand.
func hasMember(node ast.Node) bool {
	switch n := node.(type) {
	case *ast.BinaryNode:
		return hasMember(n.Left) || hasMember(n.Right)
	case *ast.UnaryNode:
		return hasMember(n.Node)
	}
	return isMember(node)
}

func isArithmetic(operator string) bool {
	switch operator {
	case "-", "+", "*", "/", "%":
		return true
	}
	return false
}

func (v *sqlVisitor) isNumber(node ast.Node) bool {
	switch n := node.(type) {
	case *ast.IntegerNode, *ast.FloatNode:
		return true
	case *ast.UnaryNode:
		return n.Operator == "-"
	case *ast.BinaryNode:
		return isArithmetic(n.Operator)
	case *ast.IdentifierNode:
		field, ok := v.fields[n.Value]
		return ok && (field.Type == FieldTypeInt || field.Type == FieldTypeFloat)
	}
	return false
}

func (v *sqlVisitor) visitUnary(n *ast.UnaryNode) (string, error) {
	operand, err := v.visit(&n.Node)
	if err != nil {
		return "", err
	}

	switch n.Operator {
	case "not", "!":
		return fmt.Sprintf("NOT (%s)", operand), nil
	case "-":
		if isMember(n.Node) {
			operand = fmt.Sprintf("toFloat64OrNull(%s)", operand)
		}
		return fmt.Sprintf("-%s", operand), nil
	default:
		return "", fmt.Errorf("unsupported unary operator: %s", n.Operator)
	}
}

func (v *sqlVisitor) visitIdentifier(n *ast.IdentifierNode) (string, error) {
	if field, ok := v.fields[n.Value]; ok {
		return field.Column, nil
	}
	return "", fmt.Errorf("unknown field: %s", n.Value)
}

func (v *sqlVisitor) visitString(n *ast.StringNode) (string, error) {
	v.args = append(v.args, strings.ToLower(n.Value))
	return "?", nil
}

func (v *sqlVisitor) visitInteger(n *ast.IntegerNode) (string, error) {
	v.args = append(v.args, n.Value)
	return "?", nil
}

func (v *sqlVisitor) visitFloat(n *ast.FloatNode) (string, error) {
	v.args = append(v.args, n.Value)
	return "?", nil
}

func (v *sqlVisitor) visitBool(n *ast.BoolNode) (string, error) {
	if n.Value {
		return "1", nil
	}
	return "0", nil
}

func (v *sqlVisitor) visitArray(n *ast.ArrayNode) (string, error) {
	parts := make([]string, len(n.Nodes))
	for i, node := range n.Nodes {
		sql, err := v.visit(&node)
		if err != nil {
			return "", err
		}
		parts[i] = sql
	}
	return fmt.Sprintf("(%s)", strings.Join(parts, ", ")), nil
}

func (v *sqlVisitor) visitConstant(n *ast.ConstantNode) (string, error) {
	// ConstantNode is used for optimized constant arrays like ["a", "b"]
	switch val := n.Value.(type) {
	case []any:
		parts := make([]string, len(val))
		for i, item := range val {
			switch item := item.(type) {
			case string:
				v.args = append(v.args, strings.ToLower(item))
			default:
				v.args = append(v.args, item)
			}
			parts[i] = "?"
		}
		return fmt.Sprintf("(%s)", strings.Join(parts, ", ")), nil
	case string:
		v.args = append(v.args, strings.ToLower(val))
		return "?", nil
	case int, int64, float64:
		v.args = append(v.args, val)
		return "?", nil
	case bool:
		if val {
			return "1", nil
		}
		return "0", nil
	default:
		return "", fmt.Errorf("unsupported constant type: %T", val)
	}
}

func (v *sqlVisitor) visitCall(n *ast.CallNode) (string, error) {
	callee, ok := n.Callee.(*ast.IdentifierNode)
	if !ok {
		return "", fmt.Errorf("unsupported callee type")
	}

	switch callee.Value {
	case "now":
		v.args = append(v.args, CurrentTime{})
		return "fromUnixTimestamp64Milli(toInt64(?))", nil

	case "duration":
		if len(n.Arguments) != 1 {
			return "", fmt.Errorf("duration() requires exactly 1 argument")
		}
		strNode, ok := n.Arguments[0].(*ast.StringNode)
		if !ok {
			return "", fmt.Errorf("duration() argument must be a string")
		}
		dur, err := time.ParseDuration(strNode.Value)
		if err != nil {
			return "", fmt.Errorf("invalid duration: %w", err)
		}
		return v.durationToInterval(dur), nil

	case "lower":
		if len(n.Arguments) != 1 {
			return "", fmt.Errorf("lower() requires exactly 1 argument")
		}
		arg, err := v.visit(&n.Arguments[0])
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("lower(%s)", arg), nil

	case "upper":
		if len(n.Arguments) != 1 {
			return "", fmt.Errorf("upper() requires exactly 1 argument")
		}
		arg, err := v.visit(&n.Arguments[0])
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("upper(%s)", arg), nil

	case "len":
		if len(n.Arguments) != 1 {
			return "", fmt.Errorf("len() requires exactly 1 argument")
		}
		arg, err := v.visit(&n.Arguments[0])
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("length(%s)", arg), nil

	default:
		return "", fmt.Errorf("unsupported function: %s", callee.Value)
	}
}

func (v *sqlVisitor) visitMember(n *ast.MemberNode) (string, error) {
	// Handle JSON field access: fields.status or labels.key
	ident, ok := n.Node.(*ast.IdentifierNode)
	if !ok {
		return "", fmt.Errorf("unsupported member access")
	}

	field, ok := v.fields[ident.Value]
	if !ok {
		return "", fmt.Errorf("unknown field: %s", ident.Value)
	}

	if field.Type != FieldTypeJSON {
		return "", fmt.Errorf("field %q does not support member access", ident.Value)
	}

	var propName string
	switch prop := n.Property.(type) {
	case *ast.StringNode:
		propName = prop.Value
	case *ast.IdentifierNode:
		propName = prop.Value
	default:
		return "", fmt.Errorf("unsupported property type")
	}

	// Validate property name to prevent SQL injection
	// Only allow alphanumeric characters, underscores, and hyphens
	if !isValidJSONPropertyName(propName) {
		return "", fmt.Errorf("invalid JSON property name: %q", propName)
	}

	// Use JSONExtractString for JSON field access
	// Property name is validated above to be safe
	return fmt.Sprintf("JSONExtractString(%s, '%s')", field.Column, propName), nil
}

// isStringMethodCall checks if this is a string method call like "message contains x".
func (v *sqlVisitor) isStringMethodCall(n *ast.BinaryNode) bool {
	switch n.Operator {
	case "contains", "startsWith", "endsWith", "matches":
		return true
	}
	return false
}

// handleStringMethod handles string method operations.
func (v *sqlVisitor) handleStringMethod(n *ast.BinaryNode) (string, error) {
	left, err := v.visit(&n.Left)
	if err != nil {
		return "", err
	}

	// A pattern is not lowered: \D, \S and \W would turn into their opposites.
	if pattern, ok := n.Right.(*ast.StringNode); ok && n.Operator == "matches" {
		if reDoSPattern.MatchString(pattern.Value) {
			return "", fmt.Errorf("potentially dangerous regex pattern: nested quantifiers detected")
		}
		v.args = append(v.args, "(?i)"+pattern.Value)
		return fmt.Sprintf("match(%s, ?)", left), nil
	}

	right, err := v.visit(&n.Right)
	if err != nil {
		return "", err
	}

	if _, literal := n.Right.(*ast.StringNode); !literal && n.Operator != "matches" {
		right = "lowerUTF8(" + right + ")"
	}
	switch n.Operator {
	case "contains":
		return fmt.Sprintf("position(lowerUTF8(%s), %s) > 0", left, right), nil
	case "startsWith":
		return fmt.Sprintf("startsWith(lowerUTF8(%s), %s)", left, right), nil
	case "endsWith":
		return fmt.Sprintf("endsWith(lowerUTF8(%s), %s)", left, right), nil
	case "matches":
		return fmt.Sprintf("match(lowerUTF8(%s), %s)", left, right), nil
	default:
		return "", fmt.Errorf("unknown string method: %s", n.Operator)
	}
}

// isStringField checks if a node is a string type field.
func (v *sqlVisitor) isStringField(node ast.Node) bool {
	if ident, ok := node.(*ast.IdentifierNode); ok {
		if field, ok := v.fields[ident.Value]; ok {
			return field.Type == FieldTypeString
		}
	}
	return false
}

// mapOperator converts expr operators to SQL operators.
func (v *sqlVisitor) mapOperator(op string) (string, error) {
	switch op {
	case "==":
		return "=", nil
	case "!=":
		return "!=", nil
	case "and", "&&":
		return "AND", nil
	case "or", "||":
		return "OR", nil
	case ">=", "<=", ">", "<":
		return op, nil
	case "-", "+", "*", "/", "%":
		return op, nil
	case "not", "!":
		return "NOT", nil
	default:
		return "", fmt.Errorf("unknown operator: %s", op)
	}
}

// durationToInterval converts Go duration to ClickHouse interval.
func (v *sqlVisitor) durationToInterval(d time.Duration) string {
	for _, unit := range []struct {
		size time.Duration
		name string
	}{{24 * time.Hour, "DAY"}, {time.Hour, "HOUR"}, {time.Minute, "MINUTE"}, {time.Second, "SECOND"}} {
		if d%unit.size == 0 {
			return fmt.Sprintf("INTERVAL %d %s", d/unit.size, unit.name)
		}
	}
	return fmt.Sprintf("INTERVAL %d MILLISECOND", d.Milliseconds())
}

// isValidJSONPropertyName checks if a property name is safe for use in SQL.
// Only allows alphanumeric characters, underscores, and hyphens.
func isValidJSONPropertyName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') &&
			(r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}
