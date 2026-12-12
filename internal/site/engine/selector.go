package engine

import (
	"fmt"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
)

// NormalizeSelector 将 Sizzle 风格扩展（:first / :last / :self）规范化为 goquery 可执行的 CSS 选择器和取位模式。
func NormalizeSelector(raw string) (css string, pick string) {
	s := strings.TrimSpace(raw)
	if s == "" || s == ":self" {
		return "", "self"
	}
	if strings.HasSuffix(s, ":first") {
		return strings.TrimSpace(strings.TrimSuffix(s, ":first")), "first"
	}
	if strings.HasSuffix(s, ":last") {
		return strings.TrimSpace(strings.TrimSuffix(s, ":last")), "last"
	}
	return s, "first"
}

// ValidateSelector 验证 CSS 选择器语法能否正常编译。
func ValidateSelector(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" || s == ":self" {
		return nil
	}
	css, _ := NormalizeSelector(s)
	if css == "" {
		return nil
	}
	// 移除带引号的 :contains(...) 仅校验外层 cascadia 语法兼容性；cascadia 本身已支持 :contains 和 :has。
	if _, err := cascadia.Compile(css); err != nil {
		return fmt.Errorf("CSS 选择器 %q 编译失败: %w", raw, err)
	}
	return nil
}

// QuerySelection 在指定 DOM 节点上执行单个选择器字符串。
func QuerySelection(root *goquery.Selection, raw string) *goquery.Selection {
	if root == nil {
		return nil
	}
	css, pick := NormalizeSelector(raw)
	if pick == "self" {
		return root
	}
	matched := root.Find(css)
	if matched.Length() == 0 {
		return matched
	}
	switch pick {
	case "last":
		return matched.Last()
	default:
		return matched.First()
	}
}

// ExtractField 按 FieldSelector 从 DOM 节点提取字符串并顺序执行 Filters。
func ExtractField(root *goquery.Selection, spec site.FieldSelector) string {
	if root == nil {
		return strings.TrimSpace(spec.Text)
	}
	var rawVal string
	found := false
	for _, sel := range spec.Selector {
		sel = strings.TrimSpace(sel)
		if sel == "" {
			continue
		}
		node := QuerySelection(root, sel)
		if node == nil || node.Length() == 0 {
			continue
		}
		if spec.Attr != "" {
			if v, exists := node.Attr(spec.Attr); exists && strings.TrimSpace(v) != "" {
				rawVal = v
				found = true
				break
			}
			continue
		}
		txt := strings.TrimSpace(node.Text())
		if txt != "" {
			rawVal = txt
			found = true
			break
		}
	}
	if !found {
		if spec.Text == "" {
			return ""
		}
		rawVal = spec.Text
	}
	if len(spec.Filters) > 0 {
		rawVal = ApplyFilters(rawVal, spec.Filters)
	}
	return strings.TrimSpace(rawVal)
}

// MatchTag 判断当前行是否命中任意一条标签选择器。
func MatchTag(root *goquery.Selection, tag site.TagSelector) bool {
	if root == nil || len(tag.Selector) == 0 {
		return false
	}
	for _, sel := range tag.Selector {
		sel = strings.TrimSpace(sel)
		if sel == "" {
			continue
		}
		node := QuerySelection(root, sel)
		if node != nil && node.Length() > 0 {
			return true
		}
	}
	return false
}
