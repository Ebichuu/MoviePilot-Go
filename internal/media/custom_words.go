package media

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/dlclark/regexp2"
)

const (
	maxCustomWordRules   = 256
	maxCustomWordLength  = 4096
	maxOffsetExpression  = 128
	maxOffsetNodes       = 256
	maxCompiledWordRules = 1024
	customRegexTimeout   = 100 * time.Millisecond
)

var customEpisodeNumberRE = regexp.MustCompile(`[0-9零〇一二两三四五六七八九十百千万]+`)

type customWordKind uint8

const (
	customWordBlock customWordKind = iota
	customWordReplace
	customWordOffset
	customWordReplaceAndOffset
)

type customWordRule struct {
	kind        customWordKind
	replaced    string
	replacement string
	front       string
	back        string
	offset      string
}

type compiledCustomWordRule struct {
	kind        customWordKind
	replaced    *regexp2.Regexp
	replacement string
	front       *regexp2.Regexp
	back        *regexp2.Regexp
	offset      string
	valid       bool
}

type customWordRuleCache struct {
	mu      sync.Mutex
	entries map[string]compiledCustomWordRule
	order   []string
	next    int
}

var compiledWordRules = customWordRuleCache{entries: make(map[string]compiledCustomWordRule)}

func applyCustomWords(value string, rules []string) (string, []string) {
	applied := make([]string, 0, min(len(rules), maxCustomWordRules))
	for index, rawRule := range rules {
		raw := strings.TrimRight(rawRule, "\r\n")
		trimmedCheck := strings.TrimSpace(raw)
		if index >= maxCustomWordRules || trimmedCheck == "" || strings.HasPrefix(trimmedCheck, "#") || len(raw) > maxCustomWordLength {
			continue
		}
		rule, ok := compiledWordRules.get(raw)
		if !ok {
			continue
		}
		var matched bool
		switch rule.kind {
		case customWordBlock:
			value, matched = replaceCustomRegex(value, rule.replaced, "")
		case customWordReplace:
			value, matched = replaceCustomRegex(value, rule.replaced, rule.replacement)
		case customWordOffset:
			value, matched = offsetCustomEpisodes(value, rule.front, rule.back, rule.offset)
		case customWordReplaceAndOffset:
			value, matched = replaceCustomRegex(value, rule.replaced, rule.replacement)
			if matched {
				value, matched = offsetCustomEpisodes(value, rule.front, rule.back, rule.offset)
			}
		}
		if matched {
			applied = append(applied, trimmedCheck)
		}
	}
	return value, applied
}

func (c *customWordRuleCache) get(raw string) (compiledCustomWordRule, bool) {
	c.mu.Lock()
	if rule, ok := c.entries[raw]; ok {
		c.mu.Unlock()
		return rule, rule.valid
	}
	c.mu.Unlock()

	rule := compileCustomWordRule(raw)
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.entries[raw]; ok {
		return existing, existing.valid
	}
	if len(c.order) < maxCompiledWordRules {
		c.order = append(c.order, raw)
	} else {
		delete(c.entries, c.order[c.next])
		c.order[c.next] = raw
		c.next = (c.next + 1) % maxCompiledWordRules
	}
	c.entries[raw] = rule
	return rule, rule.valid
}

func compileCustomWordRule(raw string) compiledCustomWordRule {
	parsed, ok := parseCustomWordRule(raw)
	if !ok {
		return compiledCustomWordRule{}
	}
	compiled := compiledCustomWordRule{
		kind: parsed.kind, replacement: normalizeCustomReplacement(parsed.replacement), offset: parsed.offset,
	}
	var err error
	if parsed.kind == customWordBlock || parsed.kind == customWordReplace || parsed.kind == customWordReplaceAndOffset {
		compiled.replaced, err = compilePCREPattern(parsed.replaced, regexp2.None)
		if err != nil {
			return compiledCustomWordRule{}
		}
	}
	if parsed.kind == customWordOffset || parsed.kind == customWordReplaceAndOffset {
		compiled.front, err = compileOptionalPattern(parsed.front)
		if err != nil {
			return compiledCustomWordRule{}
		}
		compiled.back, err = compileOptionalPattern(parsed.back)
		if err != nil {
			return compiledCustomWordRule{}
		}
	}
	compiled.valid = true
	return compiled
}

func compilePCREPattern(pattern string, opts regexp2.RegexOptions) (*regexp2.Regexp, error) {
	re, err := regexp2.Compile(pattern, opts)
	if err != nil {
		return nil, err
	}
	re.MatchTimeout = customRegexTimeout
	return re, nil
}

func parseCustomWordRule(raw string) (customWordRule, bool) {
	raw = strings.TrimRight(raw, "\r\n")
	if left, right, ok := splitCustomDelimiter(raw, "&&"); ok {
		replaced, replacement, replaceOK := parseReplacementRule(left)
		front, back, offset, offsetOK := parseOffsetRule(right)
		if replaceOK && offsetOK {
			return customWordRule{
				kind: customWordReplaceAndOffset, replaced: replaced, replacement: replacement,
				front: front, back: back, offset: offset,
			}, true
		}
		return customWordRule{}, false
	}
	if replaced, replacement, ok := parseReplacementRule(raw); ok {
		return customWordRule{kind: customWordReplace, replaced: replaced, replacement: replacement}, true
	}
	if front, back, offset, ok := parseOffsetRule(raw); ok {
		return customWordRule{kind: customWordOffset, front: front, back: back, offset: offset}, true
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return customWordRule{}, false
	}
	return customWordRule{kind: customWordBlock, replaced: trimmed}, true
}

func parseReplacementRule(value string) (string, string, bool) {
	value = strings.TrimRight(value, "\r\n")
	replaced, rawRight, ok := splitCustomDelimiter(value, "=>")
	if !ok || strings.TrimSpace(replaced) == "" {
		return "", "", false
	}
	// 对齐 V2 WordsMatcher：`=>` 后紧跟的单个分隔空格不是替换内容，
	// 但若用户显式写了多个空格（如 `=>   ` 用于把匹配串替换成空格分隔），保留单个空格。
	afterSep := strings.TrimPrefix(rawRight, " ")
	replacement := strings.TrimSpace(afterSep)
	if replacement == "" && len(afterSep) > 0 {
		replacement = " "
	}
	return strings.TrimSpace(replaced), replacement, true
}

func parseOffsetRule(value string) (string, string, string, bool) {
	front, remainder, ok := splitCustomDelimiter(value, "<>")
	if !ok {
		return "", "", "", false
	}
	back, offset, ok := splitCustomDelimiter(remainder, ">>")
	if !ok || strings.TrimSpace(offset) == "" {
		return "", "", "", false
	}
	return strings.TrimSpace(front), strings.TrimSpace(back), strings.TrimSpace(offset), true
}

func splitCustomDelimiter(value, delimiter string) (string, string, bool) {
	index := strings.Index(value, delimiter)
	if index < 0 {
		return "", "", false
	}
	return value[:index], value[index+len(delimiter):], true
}

func replaceCustomRegex(value string, compiled *regexp2.Regexp, replacement string) (string, bool) {
	if compiled == nil || value == "" {
		return value, false
	}
	match, err := compiled.FindStringMatch(value)
	if err != nil || match == nil {
		return value, false
	}
	runes := []rune(value)
	var result strings.Builder
	result.Grow(len(value))
	previous := 0
	matchedAny := false
	for match != nil {
		// 防止零宽无限循环
		if match.Index < previous {
			nextMatch, nextErr := compiled.FindNextMatch(match)
			if nextErr != nil {
				break
			}
			match = nextMatch
			continue
		}
		matchedAny = true
		if match.Index <= len(runes) {
			result.WriteString(string(runes[previous:match.Index]))
		}
		result.WriteString(expandRegexp2Replacement(match, replacement))
		previous = min(match.Index+match.Length, len(runes))
		if match.Length == 0 {
			if previous < len(runes) {
				result.WriteRune(runes[previous])
				previous++
			} else {
				break
			}
		}
		nextMatch, nextErr := compiled.FindNextMatch(match)
		if nextErr != nil {
			break
		}
		match = nextMatch
	}
	if !matchedAny {
		return value, false
	}
	if previous < len(runes) {
		result.WriteString(string(runes[previous:]))
	}
	return result.String(), true
}

func expandRegexp2Replacement(match *regexp2.Match, template string) string {
	if template == "" || !strings.Contains(template, "${") {
		return template
	}
	groups := match.Groups()
	var out strings.Builder
	out.Grow(len(template) + 16)
	for i := 0; i < len(template); {
		if i+2 < len(template) && template[i] == '$' && template[i+1] == '{' {
			if end := strings.IndexByte(template[i+2:], '}'); end >= 0 {
				token := template[i+2 : i+2+end]
				if idx, convErr := strconv.Atoi(token); convErr == nil {
					if idx >= 0 && idx < len(groups) {
						out.WriteString(groups[idx].String())
					}
				} else if g := match.GroupByName(token); g != nil {
					out.WriteString(g.String())
				}
				i += end + 3
				continue
			}
		}
		out.WriteByte(template[i])
		i++
	}
	return out.String()
}

func normalizeCustomReplacement(value string) string {
	var result strings.Builder
	result.Grow(len(value))
	for index := 0; index < len(value); {
		if value[index] != '\\' || index+1 >= len(value) {
			result.WriteByte(value[index])
			index++
			continue
		}
		if value[index+1] >= '0' && value[index+1] <= '9' {
			end := index + 2
			for end < len(value) && value[end] >= '0' && value[end] <= '9' {
				end++
			}
			result.WriteString("${")
			result.WriteString(value[index+1 : end])
			result.WriteByte('}')
			index = end
			continue
		}
		if strings.HasPrefix(value[index:], `\g<`) {
			if end := strings.IndexByte(value[index+3:], '>'); end >= 0 {
				name := value[index+3 : index+3+end]
				if validCaptureName(name) {
					result.WriteString("${")
					result.WriteString(name)
					result.WriteByte('}')
					index += end + 4
					continue
				}
			}
		}
		result.WriteByte(value[index])
		result.WriteByte(value[index+1])
		index += 2
	}
	return result.String()
}

func validCaptureName(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

func offsetCustomEpisodes(value string, front, back *regexp2.Regexp, expression string) (string, bool) {
	matches := customEpisodeNumberRE.FindAllStringIndex(value, -1)
	if len(matches) == 0 {
		return value, false
	}
	type replacement struct {
		start int
		end   int
		value string
	}
	replacements := make([]replacement, 0, len(matches))
	for _, match := range matches {
		if front != nil {
			ok, err := front.MatchString(value[:match[0]])
			if err != nil || !ok {
				continue
			}
		}
		if back != nil {
			ok, err := back.MatchString(value[match[1]:])
			if err != nil || !ok {
				continue
			}
		}
		original := value[match[0]:match[1]]
		episode, ok := parseLocalizedNumber(original)
		if !ok {
			return value, false
		}
		adjusted, offsetErr := ApplyEpisodeOffset(episode, expression)
		if offsetErr != nil {
			return value, false
		}
		replacements = append(replacements, replacement{
			start: match[0], end: match[1], value: formatLocalizedNumber(original, adjusted),
		})
	}
	if len(replacements) == 0 {
		return value, false
	}
	var result strings.Builder
	result.Grow(len(value) + len(replacements)*2)
	previous := 0
	for _, item := range replacements {
		result.WriteString(value[previous:item.start])
		result.WriteString(item.value)
		previous = item.end
	}
	result.WriteString(value[previous:])
	return result.String(), true
}

func compileOptionalPattern(pattern string) (*regexp2.Regexp, error) {
	if pattern == "" {
		return nil, nil
	}
	return compilePCREPattern(pattern, regexp2.None)
}

var (
	compiledExcludeMu    sync.Mutex
	compiledExcludeRules = make(map[string]*regexp2.Regexp)
)

func getCompiledIgnoreCasePCRE(pattern string) (*regexp2.Regexp, bool) {
	compiledExcludeMu.Lock()
	if existing, found := compiledExcludeRules[pattern]; found {
		compiledExcludeMu.Unlock()
		return existing, existing != nil
	}
	compiledExcludeMu.Unlock()

	re, err := compilePCREPattern(pattern, regexp2.IgnoreCase)
	compiledExcludeMu.Lock()
	defer compiledExcludeMu.Unlock()
	if len(compiledExcludeRules) >= maxCompiledWordRules {
		compiledExcludeRules = make(map[string]*regexp2.Regexp)
	}
	if err != nil {
		compiledExcludeRules[pattern] = nil
		return nil, false
	}
	compiledExcludeRules[pattern] = re
	return re, true
}

// MatchTransferExclude 对齐 V2 `TransferExcludeWords`：任一屏蔽词正则命中路径即跳过整理。
func MatchTransferExclude(filePath string, excludeWords []string) bool {
	normalized := strings.ReplaceAll(strings.TrimSpace(filePath), `\`, "/")
	if normalized == "" || len(excludeWords) == 0 {
		return false
	}
	for index, raw := range excludeWords {
		if index >= maxCustomWordRules {
			break
		}
		pattern := strings.TrimSpace(strings.TrimRight(raw, "\r\n"))
		if pattern == "" || strings.HasPrefix(pattern, "#") || len(pattern) > maxCustomWordLength {
			continue
		}
		re, ok := getCompiledIgnoreCasePCRE(pattern)
		if !ok {
			continue
		}
		if matched, err := re.MatchString(normalized); err == nil && matched {
			return true
		}
	}
	return false
}

func formatLocalizedNumber(original string, value int) string {
	if _, err := strconv.Atoi(original); err == nil {
		if len(original) > 1 && original[0] == '0' {
			return fmt.Sprintf("%0*d", len(original), value)
		}
		return strconv.Itoa(value)
	}
	return formatChineseNumber(value)
}

func parseLocalizedNumber(value string) (int, bool) {
	if number, err := strconv.Atoi(value); err == nil {
		return number, true
	}
	digits := map[rune]int{
		'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3,
		'四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	}
	hasUnit := strings.ContainsAny(value, "十百千万")
	if !hasUnit {
		result := 0
		for _, r := range value {
			digit, ok := digits[r]
			if !ok {
				return 0, false
			}
			result = result*10 + digit
		}
		return result, value != ""
	}
	total, section, number := 0, 0, 0
	seen := false
	for _, r := range value {
		if digit, ok := digits[r]; ok {
			number = digit
			seen = true
			continue
		}
		unit := 0
		switch r {
		case '十':
			unit = 10
		case '百':
			unit = 100
		case '千':
			unit = 1000
		case '万':
			if number != 0 {
				section += number
			}
			if section == 0 {
				section = 1
			}
			total += section * 10000
			section, number, seen = 0, 0, true
			continue
		default:
			return 0, false
		}
		if number == 0 {
			number = 1
		}
		section += number * unit
		number, seen = 0, true
	}
	return total + section + number, seen
}

func formatChineseNumber(value int) string {
	if value == 0 {
		return "零"
	}
	if value < 0 || value > 9999 {
		return strconv.Itoa(value)
	}
	digits := []string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九"}
	units := []string{"", "十", "百", "千"}
	parts := make([]string, 0, 7)
	zeroPending := false
	for divisor, unitIndex := 1000, 3; divisor >= 1; divisor, unitIndex = divisor/10, unitIndex-1 {
		digit := value / divisor
		value %= divisor
		if digit == 0 {
			if len(parts) > 0 && value > 0 {
				zeroPending = true
			}
			continue
		}
		if zeroPending {
			parts = append(parts, "零")
			zeroPending = false
		}
		if !(digit == 1 && unitIndex == 1 && len(parts) == 0) {
			parts = append(parts, digits[digit])
		}
		parts = append(parts, units[unitIndex])
	}
	return strings.Join(parts, "")
}

// ApplyEpisodeOffset 对受控的 EP 算术表达式求值。
func ApplyEpisodeOffset(episode int, expression string) (int, error) {
	if episode <= 0 || len(expression) > maxOffsetExpression {
		return episode, errors.New("集号或表达式无效")
	}
	parser := episodeExpressionParser{input: expression, episode: float64(episode)}
	value, err := parser.parse()
	if err != nil {
		return episode, err
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return episode, errors.New("集数表达式结果不是有限数值")
	}
	result := int(value)
	if result < 1 || result > 9999 {
		return episode, errors.New("结果集号超出安全范围")
	}
	return result, nil
}

type episodeExpressionParser struct {
	input   string
	pos     int
	episode float64
	nodes   int
}

func (p *episodeExpressionParser) parse() (float64, error) {
	value, err := p.parseAdditive(0)
	if err != nil {
		return 0, err
	}
	p.skipSpace()
	if p.pos != len(p.input) {
		return 0, fmt.Errorf("集数表达式在 %q 附近存在无效内容", p.input[p.pos:])
	}
	return value, nil
}

func (p *episodeExpressionParser) parseAdditive(depth int) (float64, error) {
	left, err := p.parseMultiplicative(depth)
	if err != nil {
		return 0, err
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.input) || (p.input[p.pos] != '+' && p.input[p.pos] != '-') {
			return left, nil
		}
		operator := p.input[p.pos]
		p.pos++
		right, rightErr := p.parseMultiplicative(depth)
		if rightErr != nil {
			return 0, rightErr
		}
		if operator == '+' {
			left += right
		} else {
			left -= right
		}
		if err := p.addNode(); err != nil {
			return 0, err
		}
	}
}

func (p *episodeExpressionParser) parseMultiplicative(depth int) (float64, error) {
	left, err := p.parseUnary(depth)
	if err != nil {
		return 0, err
	}
	for {
		p.skipSpace()
		operator := ""
		for _, candidate := range []string{"//", "*", "/", "%"} {
			if strings.HasPrefix(p.input[p.pos:], candidate) {
				operator = candidate
				break
			}
		}
		if operator == "" {
			return left, nil
		}
		p.pos += len(operator)
		right, rightErr := p.parseUnary(depth)
		if rightErr != nil {
			return 0, rightErr
		}
		if (operator == "/" || operator == "//" || operator == "%") && right == 0 {
			return 0, errors.New("集数表达式除零")
		}
		switch operator {
		case "*":
			left *= right
		case "/":
			left /= right
		case "//":
			left = math.Floor(left / right)
		case "%":
			left -= math.Floor(left/right) * right
		}
		if err := p.addNode(); err != nil {
			return 0, err
		}
	}
}

func (p *episodeExpressionParser) parseUnary(depth int) (float64, error) {
	if depth >= maxFilterDepth {
		return 0, errors.New("集数表达式嵌套过深")
	}
	p.skipSpace()
	if p.pos < len(p.input) && (p.input[p.pos] == '+' || p.input[p.pos] == '-') {
		operator := p.input[p.pos]
		p.pos++
		value, err := p.parseUnary(depth + 1)
		if err != nil {
			return 0, err
		}
		if err := p.addNode(); err != nil {
			return 0, err
		}
		if operator == '-' {
			return -value, nil
		}
		return value, nil
	}
	return p.parsePrimary(depth)
}

func (p *episodeExpressionParser) parsePrimary(depth int) (float64, error) {
	p.skipSpace()
	if p.pos >= len(p.input) {
		return 0, errors.New("集数表达式意外结束")
	}
	if strings.HasPrefix(p.input[p.pos:], "EP") {
		p.pos += 2
		if err := p.addNode(); err != nil {
			return 0, err
		}
		return p.episode, nil
	}
	if p.input[p.pos] == '(' {
		p.pos++
		value, err := p.parseAdditive(depth + 1)
		if err != nil {
			return 0, err
		}
		p.skipSpace()
		if p.pos >= len(p.input) || p.input[p.pos] != ')' {
			return 0, errors.New("集数表达式缺少右括号")
		}
		p.pos++
		return value, nil
	}
	start := p.pos
	for p.pos < len(p.input) && p.input[p.pos] >= '0' && p.input[p.pos] <= '9' {
		p.pos++
	}
	if start == p.pos {
		return 0, fmt.Errorf("集数表达式包含无效字符 %q", p.input[p.pos])
	}
	value, err := strconv.ParseFloat(p.input[start:p.pos], 64)
	if err != nil {
		return 0, errors.New("集数表达式数字无效")
	}
	if err := p.addNode(); err != nil {
		return 0, err
	}
	return value, nil
}

func (p *episodeExpressionParser) skipSpace() {
	for p.pos < len(p.input) && (p.input[p.pos] == ' ' || p.input[p.pos] == '\t' || p.input[p.pos] == '\r' || p.input[p.pos] == '\n') {
		p.pos++
	}
}

func (p *episodeExpressionParser) addNode() error {
	p.nodes++
	if p.nodes > maxOffsetNodes {
		return fmt.Errorf("集数表达式节点超过 %d", maxOffsetNodes)
	}
	return nil
}
