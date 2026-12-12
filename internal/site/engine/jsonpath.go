package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
)

// DecodeJSON 使用 UseNumber 解码 JSON 响应，避免大整数丢失精度。
func DecodeJSON(body []byte) (any, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("站点返回空 JSON 响应")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("解析站点 JSON 失败: %w", err)
	}
	return out, nil
}

// LookupJSON 按点分路径（支持数组数字下标，例如 data.torrents.0.title）读取 JSON 字段。
func LookupJSON(root any, path string) any {
	path = strings.TrimSpace(path)
	if path == "" || path == "." || path == "$" {
		return root
	}
	path = strings.TrimPrefix(path, "$.")
	cur := root
	for _, segment := range strings.Split(path, ".") {
		if cur == nil {
			return nil
		}
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		switch typed := cur.(type) {
		case map[string]any:
			cur = typed[segment]
		case []any:
			idx, err := strconv.Atoi(segment)
			if err != nil || idx < 0 || idx >= len(typed) {
				return nil
			}
			cur = typed[idx]
		default:
			return nil
		}
	}
	return cur
}

// ExtractJSONField 从 JSON 对象按 FieldSelector.JSONPath 提取字符串并应用 Filters。
func ExtractJSONField(root any, spec site.FieldSelector) string {
	var raw string
	if spec.JSONPath != "" {
		raw = ValueString(LookupJSON(root, spec.JSONPath))
	}
	if raw == "" && spec.Text != "" {
		raw = spec.Text
	}
	if len(spec.Filters) > 0 && raw != "" {
		raw = ApplyFilters(raw, spec.Filters)
	}
	return strings.TrimSpace(raw)
}

// ValueString 将 JSON 任意标量转为字符串。
func ValueString(v any) string {
	switch typed := v.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	case bool:
		if typed {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(typed)
	}
}

// ValueInt64 将 JSON 标量转为非负 int64。
func ValueInt64(v any) int64 {
	s := strings.ReplaceAll(strings.TrimSpace(ValueString(v)), ",", "")
	if s == "" {
		return 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return max(n, 0)
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f >= 0 {
		return int64(f)
	}
	return 0
}

// ValueInt 将 JSON 标量转为非负 int。
func ValueInt(v any) int {
	return int(ValueInt64(v))
}

// ValueFloat 将 JSON 标量转为 float64。
func ValueFloat(v any, fallback float64) float64 {
	s := strings.ReplaceAll(strings.TrimSpace(ValueString(v)), ",", "")
	if s == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fallback
	}
	return f
}

// ValueBool 将 JSON 标量转为 bool。
func ValueBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	s := strings.ToLower(strings.TrimSpace(ValueString(v)))
	return s == "true" || s == "1" || s == "yes"
}

// StringList 从 JSON 数组提取最多 maxItems 个字符串。
func StringList(v any, maxItems int) []string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(arr), maxItems))
	for _, item := range arr {
		s := strings.TrimSpace(ValueString(item))
		if s == "" {
			continue
		}
		out = append(out, s)
		if maxItems > 0 && len(out) >= maxItems {
			break
		}
	}
	return out
}
