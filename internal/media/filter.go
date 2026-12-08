package media

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxFilterExpressionLength = 4096
	maxFilterNodes            = 256
	maxFilterDepth            = 64
)

// FilterRule 是资源过滤规则的安全、声明式表示。
type FilterRule struct {
	Include    []string `json:"include"`
	Exclude    []string `json:"exclude"`
	Expression string   `json:"expression,omitempty"`
	root       filterNode
}

// Match 判断资源文本是否满足过滤表达式。
func (r FilterRule) Match(value string) bool {
	if r.root != nil {
		return r.root.match(strings.ToUpper(value))
	}
	upper := strings.ToUpper(value)
	for _, item := range r.Include {
		if !strings.Contains(upper, strings.ToUpper(strings.TrimSpace(item))) {
			return false
		}
	}
	for _, item := range r.Exclude {
		if strings.Contains(upper, strings.ToUpper(strings.TrimSpace(item))) {
			return false
		}
	}
	return true
}

// ParseFilterRule 解析 V2 的 !、&、| 和括号表达式。
func ParseFilterRule(expression string) (FilterRule, error) {
	expression = strings.TrimSpace(expression)
	if expression == "" {
		return FilterRule{}, errors.New("过滤规则不能为空")
	}
	if len(expression) > maxFilterExpressionLength {
		return FilterRule{}, fmt.Errorf("过滤规则超过 %d 字符", maxFilterExpressionLength)
	}
	tokens, err := lexFilter(expression)
	if err != nil {
		return FilterRule{}, err
	}
	parser := filterParser{tokens: tokens}
	root, err := parser.parseOr(0)
	if err != nil {
		return FilterRule{}, err
	}
	if parser.current().kind != filterEOF {
		return FilterRule{}, fmt.Errorf("过滤规则在 %q 附近存在多余内容", parser.current().value)
	}
	rule := FilterRule{Expression: expression, root: root}
	if collectLegacyTerms(root, &rule.Include, &rule.Exclude) {
		return rule, nil
	}
	rule.Include = []string{}
	rule.Exclude = []string{}
	return rule, nil
}

type filterTokenKind uint8

const (
	filterEOF filterTokenKind = iota
	filterAtom
	filterNot
	filterAnd
	filterOr
	filterLeftParen
	filterRightParen
)

type filterToken struct {
	kind  filterTokenKind
	value string
}

func lexFilter(expression string) ([]filterToken, error) {
	tokens := make([]filterToken, 0, min(len(expression), maxFilterNodes))
	for offset := 0; offset < len(expression); {
		r, size := utf8.DecodeRuneInString(expression[offset:])
		if unicode.IsSpace(r) {
			offset += size
			continue
		}
		var kind filterTokenKind
		switch r {
		case '!':
			kind = filterNot
		case '&':
			kind = filterAnd
		case '|':
			kind = filterOr
		case '(':
			kind = filterLeftParen
		case ')':
			kind = filterRightParen
		case '>':
			return nil, errors.New("单层过滤表达式不能包含优先级分隔符 >")
		default:
			start := offset
			for offset < len(expression) {
				current, currentSize := utf8.DecodeRuneInString(expression[offset:])
				if unicode.IsSpace(current) || strings.ContainsRune("!&|()>", current) {
					break
				}
				offset += currentSize
			}
			value := expression[start:offset]
			if value == "" {
				return nil, fmt.Errorf("过滤规则包含无效字符 %q", r)
			}
			tokens = append(tokens, filterToken{kind: filterAtom, value: value})
			if len(tokens) > maxFilterNodes {
				return nil, fmt.Errorf("过滤规则词法节点超过 %d", maxFilterNodes)
			}
			continue
		}
		tokens = append(tokens, filterToken{kind: kind, value: string(r)})
		if len(tokens) > maxFilterNodes {
			return nil, fmt.Errorf("过滤规则词法节点超过 %d", maxFilterNodes)
		}
		offset += size
	}
	tokens = append(tokens, filterToken{kind: filterEOF})
	return tokens, nil
}

type filterNode interface {
	match(string) bool
}

type filterAtomNode struct{ value string }

func (n filterAtomNode) match(value string) bool {
	return strings.Contains(value, strings.ToUpper(n.value))
}

type filterNotNode struct{ child filterNode }

func (n filterNotNode) match(value string) bool { return !n.child.match(value) }

type filterBinaryNode struct {
	operator filterTokenKind
	left     filterNode
	right    filterNode
}

func (n filterBinaryNode) match(value string) bool {
	if n.operator == filterAnd {
		return n.left.match(value) && n.right.match(value)
	}
	return n.left.match(value) || n.right.match(value)
}

type filterParser struct {
	tokens []filterToken
	index  int
	nodes  int
}

func (p *filterParser) parseOr(depth int) (filterNode, error) {
	left, err := p.parseAnd(depth)
	if err != nil {
		return nil, err
	}
	for p.current().kind == filterOr {
		p.index++
		right, rightErr := p.parseAnd(depth)
		if rightErr != nil {
			return nil, rightErr
		}
		left, err = p.binary(filterOr, left, right)
		if err != nil {
			return nil, err
		}
	}
	return left, nil
}

func (p *filterParser) parseAnd(depth int) (filterNode, error) {
	left, err := p.parseUnary(depth)
	if err != nil {
		return nil, err
	}
	for p.current().kind == filterAnd {
		p.index++
		right, rightErr := p.parseUnary(depth)
		if rightErr != nil {
			return nil, rightErr
		}
		left, err = p.binary(filterAnd, left, right)
		if err != nil {
			return nil, err
		}
	}
	return left, nil
}

func (p *filterParser) parseUnary(depth int) (filterNode, error) {
	if depth >= maxFilterDepth {
		return nil, fmt.Errorf("过滤规则嵌套超过 %d 层", maxFilterDepth)
	}
	if p.current().kind == filterNot {
		p.index++
		child, err := p.parseUnary(depth + 1)
		if err != nil {
			return nil, err
		}
		if err := p.addNode(); err != nil {
			return nil, err
		}
		return filterNotNode{child: child}, nil
	}
	return p.parsePrimary(depth)
}

func (p *filterParser) parsePrimary(depth int) (filterNode, error) {
	token := p.current()
	switch token.kind {
	case filterAtom:
		p.index++
		if err := p.addNode(); err != nil {
			return nil, err
		}
		return filterAtomNode{value: token.value}, nil
	case filterLeftParen:
		p.index++
		node, err := p.parseOr(depth + 1)
		if err != nil {
			return nil, err
		}
		if p.current().kind != filterRightParen {
			return nil, errors.New("过滤规则缺少右括号")
		}
		p.index++
		return node, nil
	case filterRightParen:
		return nil, errors.New("过滤规则存在多余右括号")
	case filterEOF:
		return nil, errors.New("过滤规则意外结束")
	default:
		return nil, fmt.Errorf("过滤规则在 %q 后缺少规则项", token.value)
	}
}

func (p *filterParser) binary(operator filterTokenKind, left, right filterNode) (filterNode, error) {
	if err := p.addNode(); err != nil {
		return nil, err
	}
	return filterBinaryNode{operator: operator, left: left, right: right}, nil
}

func (p *filterParser) addNode() error {
	p.nodes++
	if p.nodes > maxFilterNodes {
		return fmt.Errorf("过滤规则 AST 节点超过 %d", maxFilterNodes)
	}
	return nil
}

func (p *filterParser) current() filterToken {
	if p.index >= len(p.tokens) {
		return filterToken{kind: filterEOF}
	}
	return p.tokens[p.index]
}

func collectLegacyTerms(node filterNode, include, exclude *[]string) bool {
	switch value := node.(type) {
	case filterAtomNode:
		*include = append(*include, value.value)
		return true
	case filterNotNode:
		atom, ok := value.child.(filterAtomNode)
		if !ok {
			return false
		}
		*exclude = append(*exclude, atom.value)
		return true
	case filterBinaryNode:
		return value.operator == filterAnd && collectLegacyTerms(value.left, include, exclude) && collectLegacyTerms(value.right, include, exclude)
	default:
		return false
	}
}
