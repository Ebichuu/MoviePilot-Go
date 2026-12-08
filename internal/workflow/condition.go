package workflow

import (
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// The condition evaluator mirrors app/chain/workflow.py: a restricted grammar
// is parsed by hand (no eval) and evaluated against an ActionContext.
//
// Supported syntax:
//
//	&& / and, || / or, not / !, parentheses
//	chained comparisons: == != > >= < <= in "not in"
//	attribute access: .field, subscript: [0] / ["key"] (no slicing)
//	literals: bool / null / int / float / string / list / dict
const (
	unknownVariablePrefix = "未知上下文变量"
	unsupportedCondition  = "不支持的条件表达式"
)

// ---------------------------------------------------------------------------
// lexer
// ---------------------------------------------------------------------------

type condTokenKind int

const (
	tokEOF condTokenKind = iota
	tokIdent
	tokNumber
	tokString
	tokOp
)

type condToken struct {
	kind condTokenKind
	text string
	num  float64
	str  string
	pos  int
}

func isIdentStart(ch byte) bool {
	return ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}

func isIdentPart(ch byte) bool {
	return isIdentStart(ch) || (ch >= '0' && ch <= '9')
}

func tokenizeCondition(source string) ([]condToken, error) {
	tokens := make([]condToken, 0, 16)
	index := 0
	for index < len(source) {
		ch := source[index]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r':
			index++
		case ch >= '0' && ch <= '9':
			start := index
			for index < len(source) && source[index] >= '0' && source[index] <= '9' {
				index++
			}
			if index < len(source) && source[index] == '.' && index+1 < len(source) && source[index+1] >= '0' && source[index+1] <= '9' {
				index++
				for index < len(source) && source[index] >= '0' && source[index] <= '9' {
					index++
				}
			}
			if index < len(source) && (source[index] == 'e' || source[index] == 'E') {
				probe := index + 1
				if probe < len(source) && (source[probe] == '+' || source[probe] == '-') {
					probe++
				}
				if probe < len(source) && source[probe] >= '0' && source[probe] <= '9' {
					index = probe
					for index < len(source) && source[index] >= '0' && source[index] <= '9' {
						index++
					}
				}
			}
			text := source[start:index]
			number, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return nil, fmt.Errorf("非法数字 %q", text)
			}
			tokens = append(tokens, condToken{kind: tokNumber, text: text, num: number, pos: start})
		case ch == '\'' || ch == '"':
			quote := ch
			index++
			var builder strings.Builder
			closed := false
			for index < len(source) {
				current := source[index]
				if current == '\\' && index+1 < len(source) {
					index++
					switch source[index] {
					case 'n':
						builder.WriteByte('\n')
					case 't':
						builder.WriteByte('\t')
					case 'r':
						builder.WriteByte('\r')
					case '\\':
						builder.WriteByte('\\')
					case '\'':
						builder.WriteByte('\'')
					case '"':
						builder.WriteByte('"')
					default:
						builder.WriteByte(source[index])
					}
					index++
					continue
				}
				if current == quote {
					closed = true
					index++
					break
				}
				builder.WriteByte(current)
				index++
			}
			if !closed {
				return nil, fmt.Errorf("字符串字面量未闭合")
			}
			tokens = append(tokens, condToken{kind: tokString, text: builder.String(), str: builder.String(), pos: index})
		case isIdentStart(ch):
			start := index
			for index < len(source) && isIdentPart(source[index]) {
				index++
			}
			tokens = append(tokens, condToken{kind: tokIdent, text: source[start:index], pos: start})
		default:
			two := ""
			if index+1 < len(source) {
				two = source[index : index+2]
			}
			switch two {
			case "&&", "||", "==", "!=", ">=", "<=":
				tokens = append(tokens, condToken{kind: tokOp, text: two, pos: index})
				index += 2
				continue
			}
			switch ch {
			case '>', '<', '!', '(', ')', '[', ']', '{', '}', ',', ':', '.', '-':
				tokens = append(tokens, condToken{kind: tokOp, text: string(ch), pos: index})
				index++
			default:
				return nil, fmt.Errorf("非法字符 %q", string(ch))
			}
		}
	}
	tokens = append(tokens, condToken{kind: tokEOF, pos: len(source)})
	return tokens, nil
}

// ---------------------------------------------------------------------------
// AST
// ---------------------------------------------------------------------------

type condNode interface {
	eval(scope *condScope) (any, error)
}

type condLiteral struct{ value any }

type condName struct{ name string }

type condBoolOp struct {
	op          string
	left, right condNode
}

type condNot struct{ operand condNode }

type condCompare struct {
	operands []condNode
	ops      []string
}

type condAttr struct {
	base condNode
	key  string
}

type condIndex struct {
	base  condNode
	index condNode
}

type condList struct{ items []condNode }

type condDict struct {
	keys   []string
	values []condNode
}

type condScope struct{ ctx *ActionContext }

func (n *condLiteral) eval(*condScope) (any, error) { return n.value, nil }

func (n *condName) eval(scope *condScope) (any, error) {
	value, ok := lookupName(scope.ctx, n.name)
	if !ok {
		return nil, fmt.Errorf("%s %s", unknownVariablePrefix, n.name)
	}
	return value, nil
}

func (n *condNot) eval(scope *condScope) (any, error) {
	value, err := n.operand.eval(scope)
	if err != nil {
		return nil, err
	}
	return !truthy(value), nil
}

func (n *condBoolOp) eval(scope *condScope) (any, error) {
	left, err := n.left.eval(scope)
	if err != nil {
		return nil, err
	}
	if n.op == "and" {
		if !truthy(left) {
			return false, nil
		}
		right, err := n.right.eval(scope)
		if err != nil {
			return nil, err
		}
		return truthy(right), nil
	}
	if truthy(left) {
		return true, nil
	}
	right, err := n.right.eval(scope)
	if err != nil {
		return nil, err
	}
	return truthy(right), nil
}

func (n *condCompare) eval(scope *condScope) (any, error) {
	values := make([]any, 0, len(n.operands))
	for _, operand := range n.operands {
		value, err := operand.eval(scope)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	for i, op := range n.ops {
		matched, err := compareValues(values[i], values[i+1], op)
		if err != nil {
			return nil, err
		}
		if !matched {
			return false, nil
		}
	}
	return true, nil
}

func (n *condAttr) eval(scope *condScope) (any, error) {
	base, err := n.base.eval(scope)
	if err != nil {
		return nil, err
	}
	value, _ := ReadValue(base, n.key)
	return value, nil
}

func (n *condIndex) eval(scope *condScope) (any, error) {
	base, err := n.base.eval(scope)
	if err != nil {
		return nil, err
	}
	index, err := n.index.eval(scope)
	if err != nil {
		return nil, err
	}
	value, _ := IndexValue(base, index)
	return value, nil
}

func (n *condList) eval(scope *condScope) (any, error) {
	items := make([]any, 0, len(n.items))
	for _, item := range n.items {
		value, err := item.eval(scope)
		if err != nil {
			return nil, err
		}
		items = append(items, value)
	}
	return items, nil
}

func (n *condDict) eval(scope *condScope) (any, error) {
	dict := make(map[string]any, len(n.keys))
	for i, key := range n.keys {
		value, err := n.values[i].eval(scope)
		if err != nil {
			return nil, err
		}
		dict[key] = value
	}
	return dict, nil
}

// ---------------------------------------------------------------------------
// parser
// ---------------------------------------------------------------------------

type condParser struct {
	tokens []condToken
	index  int
}

func (p *condParser) peek(offset int) condToken {
	position := p.index + offset
	if position >= len(p.tokens) {
		return condToken{kind: tokEOF}
	}
	return p.tokens[position]
}

func (p *condParser) current() condToken { return p.peek(0) }

func (p *condParser) advance() condToken {
	token := p.current()
	if p.index < len(p.tokens) {
		p.index++
	}
	return token
}

func (p *condParser) isOp(text string) bool {
	token := p.current()
	return token.kind == tokOp && token.text == text
}

func (p *condParser) isKeyword(text string) bool {
	token := p.current()
	return token.kind == tokIdent && token.text == text
}

func (p *condParser) expectOp(text string) error {
	if !p.isOp(text) {
		return fmt.Errorf("期望 %q，实际为 %q", text, p.current().text)
	}
	p.advance()
	return nil
}

func (p *condParser) parse() (condNode, error) {
	node, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.current().kind != tokEOF {
		return nil, fmt.Errorf("多余的内容 %q", p.current().text)
	}
	return node, nil
}

func (p *condParser) parseOr() (condNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.isOp("||") || p.isKeyword("or") {
		p.advance()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &condBoolOp{op: "or", left: left, right: right}
	}
	return left, nil
}

func (p *condParser) parseAnd() (condNode, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.isOp("&&") || p.isKeyword("and") {
		p.advance()
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &condBoolOp{op: "and", left: left, right: right}
	}
	return left, nil
}

func (p *condParser) parseNot() (condNode, error) {
	if p.isOp("!") || p.isKeyword("not") {
		p.advance()
		operand, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &condNot{operand: operand}, nil
	}
	return p.parseComparison()
}

func (p *condParser) parseComparison() (condNode, error) {
	first, err := p.parsePostfix()
	if err != nil {
		return nil, err
	}
	operands := []condNode{first}
	var ops []string
	for {
		token := p.current()
		op := ""
		if token.kind == tokOp {
			switch token.text {
			case "==", "!=", ">", ">=", "<", "<=":
				op = token.text
			}
		} else if token.kind == tokIdent {
			switch token.text {
			case "in":
				op = "in"
			case "not":
				next := p.peek(1)
				if next.kind == tokIdent && next.text == "in" {
					op = "not in"
				}
			}
		}
		if op == "" {
			break
		}
		if op == "not in" {
			p.advance()
			p.advance()
		} else {
			p.advance()
		}
		right, err := p.parsePostfix()
		if err != nil {
			return nil, err
		}
		operands = append(operands, right)
		ops = append(ops, op)
	}
	if len(ops) == 0 {
		return first, nil
	}
	return &condCompare{operands: operands, ops: ops}, nil
}

func (p *condParser) parsePostfix() (condNode, error) {
	node, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch {
		case p.isOp("."):
			p.advance()
			key := p.current()
			if key.kind != tokIdent {
				return nil, fmt.Errorf("期望属性名，实际为 %q", key.text)
			}
			p.advance()
			node = &condAttr{base: node, key: key.text}
		case p.isOp("["):
			p.advance()
			index, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			if err := p.expectOp("]"); err != nil {
				return nil, err
			}
			node = &condIndex{base: node, index: index}
		default:
			return node, nil
		}
	}
}

func (p *condParser) parsePrimary() (condNode, error) {
	token := p.current()
	switch token.kind {
	case tokNumber:
		p.advance()
		return &condLiteral{value: token.num}, nil
	case tokString:
		p.advance()
		return &condLiteral{value: token.str}, nil
	case tokIdent:
		switch token.text {
		case "and", "or", "in":
			return nil, fmt.Errorf("关键字 %q 位置错误", token.text)
		}
		p.advance()
		return &condName{name: token.text}, nil
	case tokOp:
		switch token.text {
		case "(":
			p.advance()
			node, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			if err := p.expectOp(")"); err != nil {
				return nil, err
			}
			return node, nil
		case "[":
			return p.parseList()
		case "{":
			return p.parseDict()
		case "-":
			p.advance()
			operand, err := p.parsePostfix()
			if err != nil {
				return nil, err
			}
			literal, ok := operand.(*condLiteral)
			if !ok {
				return nil, fmt.Errorf("一元负号仅支持数字字面量")
			}
			number, ok := numberValue(literal.value)
			if !ok {
				return nil, fmt.Errorf("一元负号仅支持数字字面量")
			}
			return &condLiteral{value: -number}, nil
		}
	}
	return nil, fmt.Errorf("非法表达式片段 %q", token.text)
}

func (p *condParser) parseList() (condNode, error) {
	if err := p.expectOp("["); err != nil {
		return nil, err
	}
	items := []condNode{}
	for !p.isOp("]") {
		if p.current().kind == tokEOF {
			return nil, fmt.Errorf("列表字面量未闭合")
		}
		item, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		if p.isOp(",") {
			p.advance()
			continue
		}
		break
	}
	if err := p.expectOp("]"); err != nil {
		return nil, err
	}
	return &condList{items: items}, nil
}

func (p *condParser) parseDict() (condNode, error) {
	if err := p.expectOp("{"); err != nil {
		return nil, err
	}
	node := &condDict{}
	for !p.isOp("}") {
		if p.current().kind == tokEOF {
			return nil, fmt.Errorf("字典字面量未闭合")
		}
		keyToken := p.current()
		var key string
		switch keyToken.kind {
		case tokString:
			key = keyToken.str
			p.advance()
		case tokIdent:
			key = keyToken.text
			p.advance()
		default:
			return nil, fmt.Errorf("字典键必须是字符串或标识符")
		}
		if err := p.expectOp(":"); err != nil {
			return nil, err
		}
		value, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		node.keys = append(node.keys, key)
		node.values = append(node.values, value)
		if p.isOp(",") {
			p.advance()
			continue
		}
		break
	}
	if err := p.expectOp("}"); err != nil {
		return nil, err
	}
	return node, nil
}

// ---------------------------------------------------------------------------
// public evaluation API
// ---------------------------------------------------------------------------

// EvaluateCondition evaluates one V2 workflow condition expression against the
// given context. An empty expression always matches (V2: no condition == true).
func EvaluateCondition(expression string, ctx *ActionContext) (bool, error) {
	trimmed := strings.TrimSpace(expression)
	if trimmed == "" {
		return true, nil
	}
	tokens, err := tokenizeCondition(trimmed)
	if err != nil {
		return false, fmt.Errorf("%s：%s（%v）", unsupportedCondition, trimmed, err)
	}
	parser := &condParser{tokens: tokens}
	node, err := parser.parse()
	if err != nil {
		return false, fmt.Errorf("%s：%s（%v）", unsupportedCondition, trimmed, err)
	}
	if ctx == nil {
		ctx = &ActionContext{}
	}
	value, err := node.eval(&condScope{ctx: ctx})
	if err != nil {
		return false, err
	}
	return truthy(value), nil
}

// EvaluateConditionWithContext is a convenience alias used by callers that keep
// a nil-able context.
func EvaluateConditionWithContext(ctx *ActionContext, expression string) (bool, error) {
	return EvaluateCondition(expression, ctx)
}

// MatchEventConditions implements §3.8 event_conditions matching. Every field
// must exist in eventData; dict expectations are matched by operator, scalar
// expectations by strict equality.
func MatchEventConditions(conditions map[string]any, eventData map[string]any) bool {
	for field, expected := range conditions {
		actual, ok := eventData[field]
		if !ok {
			return false
		}
		expectations, isMap := expected.(map[string]any)
		if !isMap {
			if !valuesEqual(actual, expected) {
				return false
			}
			continue
		}
		for operator, operand := range expectations {
			if !matchEventOperator(operator, actual, operand) {
				return false
			}
		}
	}
	return true
}

func matchEventOperator(operator string, actual, expected any) bool {
	switch strings.ToLower(strings.TrimSpace(operator)) {
	case "equals":
		return valuesEqual(actual, expected)
	case "not_equals":
		return !valuesEqual(actual, expected)
	case "contains":
		return containsValue(actual, expected)
	case "not_contains":
		return !containsValue(actual, expected)
	case "in":
		return containsValue(expected, actual)
	case "not_in":
		return !containsValue(expected, actual)
	case "regex":
		pattern := stringValue(expected)
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return false
		}
		return compiled.MatchString(stringValue(actual))
	default:
		return false
	}
}

// ---------------------------------------------------------------------------
// name resolution and value access
// ---------------------------------------------------------------------------

// lookupName resolves a bare name following §3.6.
func lookupName(ctx *ActionContext, name string) (any, bool) {
	switch name {
	case "true", "True":
		return true, true
	case "false", "False":
		return false, true
	case "none", "None", "null":
		return nil, true
	}
	if ctx == nil {
		ctx = &ActionContext{}
	}
	switch name {
	case "context":
		return ctx, true
	case "workflow_context":
		return ctx.WorkflowContext, true
	case "runtime_state":
		return ctx.RuntimeState, true
	case "artifacts":
		return ctx.Artifacts, true
	case "outputs", "node_outputs":
		return ctx.NodeOutputs, true
	case "last":
		if ctx.RuntimeState == nil {
			return nil, true
		}
		return ctx.RuntimeState["last_outputs"], true
	}
	if ctx.NodeOutputs != nil {
		if value, ok := ctx.NodeOutputs[name]; ok {
			return value, true
		}
	}
	if value, ok := ReadValue(ctx, name); ok {
		return value, true
	}
	return nil, false
}

// ResolveName resolves a bare name or reports false when the name is unknown.
func ResolveName(ctx *ActionContext, name string) (any, bool) {
	return lookupName(ctx, name)
}

// ReadValue reads one attribute / map key from a value. `count` and `length`
// return the length of a list, dict or string (§3.6 read_value).
func ReadValue(value any, key string) (any, bool) {
	if value == nil || key == "" {
		return nil, false
	}
	if key == "count" || key == "length" {
		if length, ok := lengthOf(value); ok {
			return length, true
		}
	}
	reflected := reflect.ValueOf(value)
	for reflected.Kind() == reflect.Ptr || reflected.Kind() == reflect.Interface {
		if reflected.IsNil() {
			return nil, false
		}
		reflected = reflected.Elem()
	}
	switch reflected.Kind() {
	case reflect.Map:
		keyType := reflected.Type().Key()
		if keyType.Kind() != reflect.String {
			return nil, false
		}
		mapKey := reflect.ValueOf(key)
		if mapKey.Type() != keyType {
			if !mapKey.Type().ConvertibleTo(keyType) {
				return nil, false
			}
			mapKey = mapKey.Convert(keyType)
		}
		entry := reflected.MapIndex(mapKey)
		if !entry.IsValid() {
			return nil, false
		}
		return entry.Interface(), true
	case reflect.Struct:
		return structFieldValue(reflected, key)
	default:
		return nil, false
	}
}

// IndexValue reads one subscript from a value; string keys address maps and
// integer keys address slices (slicing is not supported).
func IndexValue(value any, index any) (any, bool) {
	if value == nil {
		return nil, false
	}
	if key, ok := index.(string); ok {
		return ReadValue(value, key)
	}
	position, ok := numberValue(index)
	if !ok {
		return nil, false
	}
	reflected := reflect.ValueOf(value)
	for reflected.Kind() == reflect.Ptr || reflected.Kind() == reflect.Interface {
		if reflected.IsNil() {
			return nil, false
		}
		reflected = reflected.Elem()
	}
	switch reflected.Kind() {
	case reflect.Slice, reflect.Array:
		offset := int(position)
		if offset < 0 || offset >= reflected.Len() {
			return nil, false
		}
		return reflected.Index(offset).Interface(), true
	case reflect.String:
		offset := int(position)
		text := reflected.String()
		if offset < 0 || offset >= len(text) {
			return nil, false
		}
		return string(text[offset]), true
	case reflect.Map:
		return ReadValue(value, stringValue(index))
	default:
		return nil, false
	}
}

func structFieldValue(value reflect.Value, key string) (any, bool) {
	valueType := value.Type()
	for i := 0; i < valueType.NumField(); i++ {
		field := valueType.Field(i)
		if field.PkgPath != "" {
			continue
		}
		name := field.Name
		tag := field.Tag.Get("json")
		if tag != "" {
			tagName := strings.Split(tag, ",")[0]
			if tagName != "" && tagName != "-" {
				name = tagName
			}
		}
		if name != key && field.Name != key {
			continue
		}
		fieldValue := value.Field(i)
		if !fieldValue.CanInterface() {
			return nil, false
		}
		return fieldValue.Interface(), true
	}
	return nil, false
}

func lengthOf(value any) (int, bool) {
	if value == nil {
		return 0, false
	}
	reflected := reflect.ValueOf(value)
	for reflected.Kind() == reflect.Ptr || reflected.Kind() == reflect.Interface {
		if reflected.IsNil() {
			return 0, false
		}
		reflected = reflected.Elem()
	}
	switch reflected.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.String:
		return reflected.Len(), true
	default:
		return 0, false
	}
}

// ---------------------------------------------------------------------------
// comparison semantics
// ---------------------------------------------------------------------------

// truthy mirrors Python truthiness for the supported value set.
func truthy(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed != ""
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.String:
		return reflected.Len() > 0
	case reflect.Ptr, reflect.Interface:
		return !reflected.IsNil()
	case reflect.Bool:
		return reflected.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return reflected.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return reflected.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return reflected.Float() != 0
	}
	return true
}

func compareValues(left, right any, op string) (bool, error) {
	switch op {
	case "in":
		return containsValue(right, left), nil
	case "not in":
		return !containsValue(right, left), nil
	}
	if leftNumber, leftOK := numberValue(left); leftOK {
		if rightNumber, rightOK := numberValue(right); rightOK {
			switch op {
			case "==":
				return leftNumber == rightNumber, nil
			case "!=":
				return leftNumber != rightNumber, nil
			case ">":
				return leftNumber > rightNumber, nil
			case ">=":
				return leftNumber >= rightNumber, nil
			case "<":
				return leftNumber < rightNumber, nil
			case "<=":
				return leftNumber <= rightNumber, nil
			}
		}
		return false, fmt.Errorf("%s：无法比较 %T 与 %T", unsupportedCondition, left, right)
	}
	if leftText, leftOK := left.(string); leftOK {
		if rightText, rightOK := right.(string); rightOK {
			switch op {
			case "==":
				return leftText == rightText, nil
			case "!=":
				return leftText != rightText, nil
			case ">":
				return leftText > rightText, nil
			case ">=":
				return leftText >= rightText, nil
			case "<":
				return leftText < rightText, nil
			case "<=":
				return leftText <= rightText, nil
			}
		}
		return false, fmt.Errorf("%s：无法比较 %T 与 %T", unsupportedCondition, left, right)
	}
	switch op {
	case "==":
		return valuesEqual(left, right), nil
	case "!=":
		return !valuesEqual(left, right), nil
	}
	return false, fmt.Errorf("%s：无法比较 %T 与 %T", unsupportedCondition, left, right)
}

// valuesEqual compares two values with Python-like semantics (numbers compare
// numerically, everything else structurally).
func valuesEqual(left, right any) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	if leftNumber, leftOK := numberValue(left); leftOK {
		if rightNumber, rightOK := numberValue(right); rightOK {
			return leftNumber == rightNumber
		}
		return false
	}
	if leftBool, leftOK := left.(bool); leftOK {
		rightBool, rightOK := right.(bool)
		return rightOK && leftBool == rightBool
	}
	return reflect.DeepEqual(left, right)
}

// containsValue implements `item in container` for strings, slices and maps.
func containsValue(container, item any) bool {
	if container == nil {
		return false
	}
	if text, ok := container.(string); ok {
		return strings.Contains(text, stringValue(item))
	}
	reflected := reflect.ValueOf(container)
	for reflected.Kind() == reflect.Ptr || reflected.Kind() == reflect.Interface {
		if reflected.IsNil() {
			return false
		}
		reflected = reflected.Elem()
	}
	switch reflected.Kind() {
	case reflect.Slice, reflect.Array:
		for i := 0; i < reflected.Len(); i++ {
			if valuesEqual(reflected.Index(i).Interface(), item) {
				return true
			}
		}
		return false
	case reflect.Map:
		keyType := reflected.Type().Key()
		if keyType.Kind() != reflect.String {
			return false
		}
		key := stringValue(item)
		if mapKey, ok := convertKey(key, keyType); ok {
			return reflected.MapIndex(mapKey).IsValid()
		}
		return false
	default:
		return valuesEqual(container, item)
	}
}

func convertKey(text string, keyType reflect.Type) (reflect.Value, bool) {
	value := reflect.ValueOf(text)
	if value.Type() == keyType {
		return value, true
	}
	if value.Type().ConvertibleTo(keyType) {
		return value.Convert(keyType), true
	}
	return reflect.Value{}, false
}
