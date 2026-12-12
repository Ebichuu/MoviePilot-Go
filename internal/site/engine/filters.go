package engine

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
)

var (
	reNumber     = regexp.MustCompile(`-?[\d]+(?:\.[\d]+)?`)
	reSize       = regexp.MustCompile(`(?i)([\d]+(?:\.[\d]+)?)\s*([ZEPTGMK]?i?B)\b`)
	reInfoHashV1 = regexp.MustCompile(`(?i)^(?:[a-f0-9]{40}|[a-z2-7]{32})$`)
	reInfoHashV2 = regexp.MustCompile(`(?i)^[a-f0-9]{64}$`)
	reMagnetHash = regexp.MustCompile(`(?i)urn:btih:([a-f0-9]{40}|[a-z2-7]{32})|urn:btmh:1220([a-f0-9]{64})`)
	reTTLPart    = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(years?|yrs?|年|months?|mos?|月|weeks?|wks?|周|星期|days?|天|日|hours?|hrs?|时|小時|小时|minutes?|mins?|分|分钟|分鐘|seconds?|secs?|秒)`)
	reIMDbID     = regexp.MustCompile(`(?i)\b(tt\d{6,9})\b`)
)

// ApplyFilters 按顺序执行有名字的处理步骤（对齐计划第三节与 PT-depiler filters）。
func ApplyFilters(input string, filters []site.FilterSpec) string {
	val := input
	for _, f := range filters {
		val = ApplyFilter(val, f)
	}
	return val
}

// ApplyFilter 执行单个具名过滤器。
func ApplyFilter(input string, f site.FilterSpec) string {
	name := strings.ToLower(strings.TrimSpace(f.Name))
	switch name {
	case "trim":
		return strings.TrimSpace(input)
	case "tolower":
		return strings.ToLower(input)
	case "toupper":
		return strings.ToUpper(input)
	case "prepend":
		if len(f.Args) > 0 {
			return f.Args[0] + input
		}
		return input
	case "append":
		if len(f.Args) > 0 {
			return input + f.Args[0]
		}
		return input
	case "replace":
		if len(f.Args) >= 2 {
			pattern := f.Args[0]
			repl := f.Args[1]
			if strings.HasPrefix(pattern, "/") && strings.LastIndex(pattern, "/") > 0 {
				last := strings.LastIndex(pattern, "/")
				expr := pattern[1:last]
				flags := pattern[last+1:]
				if strings.Contains(flags, "i") {
					expr = "(?i)" + expr
				}
				if re, err := regexp.Compile(expr); err == nil {
					return re.ReplaceAllString(input, repl)
				}
			}
			return strings.ReplaceAll(input, pattern, repl)
		}
		return input
	case "split":
		if len(f.Args) >= 1 {
			parts := strings.Split(input, f.Args[0])
			idx := 0
			if len(f.Args) >= 2 {
				if parsed, err := strconv.Atoi(f.Args[1]); err == nil {
					idx = parsed
				}
			}
			if idx < 0 {
				idx = len(parts) + idx
			}
			if idx >= 0 && idx < len(parts) {
				return parts[idx]
			}
			return ""
		}
		return input
	case "querystring":
		return ExtractQueryParam(input, f.Args...)
	case "parsenumber":
		return strconv.FormatFloat(ParseNumber(input), 'f', -1, 64)
	case "parsesize":
		return strconv.FormatInt(ParseSize(input), 10)
	case "parsetime":
		layout := ""
		if len(f.Args) > 0 {
			layout = f.Args[0]
		}
		t := ParseTime(input, layout)
		if t.IsZero() {
			return input
		}
		return t.UTC().Format(time.RFC3339)
	case "parsettl":
		t := ParseTTL(input, time.Now())
		if t.IsZero() {
			return input
		}
		return t.UTC().Format(time.RFC3339)
	case "parseduration":
		return strconv.FormatInt(ParseDurationSeconds(input), 10)
	case "regex":
		if len(f.Args) >= 1 {
			if re, err := regexp.Compile(f.Args[0]); err == nil {
				m := re.FindStringSubmatch(input)
				group := 1
				if len(f.Args) >= 2 {
					if g, err := strconv.Atoi(f.Args[1]); err == nil {
						group = g
					}
				}
				if group >= 0 && group < len(m) {
					return m[group]
				}
				if len(m) > 0 {
					return m[0]
				}
			}
		}
		return ""
	case "infohashtomagnet":
		return InfoHashToMagnet(input)
	case "magnettoinfohash":
		return MagnetToInfoHash(input)
	case "extimdb", "imdb":
		return ExtractIMDbID(input)
	default:
		return input
	}
}

// KnownFilter 返回过滤器名称是否为已支持的内置处理步骤（供静态校验使用）。
func KnownFilter(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "trim", "tolower", "toupper", "prepend", "append", "replace", "split",
		"querystring", "parsenumber", "parsesize", "parsetime", "parsettl",
		"parseduration", "regex", "infohashtomagnet", "magnettoinfohash", "extimdb", "imdb":
		return true
	default:
		return false
	}
}

// ExtractQueryParam 从 URL 或相对路径里按顺序提取第一个命中的查询参数。
func ExtractQueryParam(raw string, keys ...string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(keys) == 0 {
		return ""
	}
	if !strings.Contains(trimmed, "://") {
		if strings.HasPrefix(trimmed, "?") {
			trimmed = "http://localhost/" + trimmed
		} else {
			trimmed = "http://localhost/" + strings.TrimLeft(trimmed, "/")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	q := u.Query()
	for _, k := range keys {
		if q.Has(k) {
			return q.Get(k)
		}
	}
	return ""
}

// ParseNumber 从字符串中提取第一个数字。
func ParseNumber(raw string) float64 {
	cleaned := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(raw), ",", ""), "\u00a0", "")
	m := reNumber.FindString(cleaned)
	if m == "" {
		return 0
	}
	v, err := strconv.ParseFloat(m, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// ParseInt 从字符串中提取整数。
func ParseInt(raw string) int {
	return int(math.Round(ParseNumber(raw)))
}

// ParseSize 把 "12.34 GB"、"512 MiB" 等大小字符串转为字节数。
func ParseSize(raw string) int64 {
	cleaned := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(raw), ",", ""), "\u00a0", " ")
	m := reSize.FindStringSubmatch(cleaned)
	if len(m) < 3 {
		if n, err := strconv.ParseInt(cleaned, 10, 64); err == nil && n >= 0 {
			return n
		}
		return 0
	}
	num, err := strconv.ParseFloat(m[1], 64)
	if err != nil || math.IsNaN(num) || math.IsInf(num, 0) || num < 0 {
		return 0
	}
	unit := strings.ToUpper(strings.TrimSpace(m[2]))
	var mult float64 = 1
	switch unit {
	case "B":
		mult = 1
	case "KB", "KIB":
		mult = 1024
	case "MB", "MIB":
		mult = 1024 * 1024
	case "GB", "GIB":
		mult = 1024 * 1024 * 1024
	case "TB", "TIB":
		mult = 1024 * 1024 * 1024 * 1024
	case "PB", "PIB":
		mult = 1024 * 1024 * 1024 * 1024 * 1024
	case "EB", "EIB":
		mult = 1024 * 1024 * 1024 * 1024 * 1024 * 1024
	default:
		mult = 1
	}
	res := num * mult
	if res > float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(res)
}

// ParseTime 解析常见站点日期时间字符串，也支持 PT-depiler 风格格式（如 yyyy-MM-dd HH:mm:ss）。
func ParseTime(raw string, customFormat ...string) time.Time {
	text := strings.TrimSpace(raw)
	if text == "" {
		return time.Time{}
	}
	if ts, err := strconv.ParseInt(text, 10, 64); err == nil && ts > 0 {
		if ts > 1_000_000_000_000 {
			return time.UnixMilli(ts)
		}
		return time.Unix(ts, 0)
	}
	layouts := make([]string, 0, 12)
	for _, f := range customFormat {
		if f = strings.TrimSpace(f); f != "" {
			layouts = append(layouts, convertDateLayout(f))
		}
	}
	layouts = append(layouts,
		time.RFC3339Nano,
		time.RFC3339,
		time.RFC1123Z,
		time.RFC1123,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-0215:04:05",
		"2006/01/02 15:04:05",
		"2006-01-02",
	)
	for _, layout := range layouts {
		if parsed, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return parsed
		}
	}
	if ttl := ParseTTL(text, time.Now()); !ttl.IsZero() {
		return ttl
	}
	return time.Time{}
}

func convertDateLayout(ptdLayout string) string {
	r := strings.NewReplacer(
		"yyyy", "2006",
		"YYYY", "2006",
		"MM", "01",
		"dd", "02",
		"DD", "02",
		"HH", "15",
		"mm", "04",
		"ss", "05",
	)
	return r.Replace(ptdLayout)
}

// ParseDurationSeconds 把 "1天2小时30分" 或 "2 hours 5 mins ago" 转为秒数。
func ParseDurationSeconds(raw string) int64 {
	matches := reTTLPart.FindAllStringSubmatch(raw, -1)
	if len(matches) == 0 {
		return 0
	}
	var total float64
	for _, m := range matches {
		val, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		unit := strings.ToLower(m[2])
		switch {
		case strings.HasPrefix(unit, "y") || unit == "年":
			total += val * 365 * 86400
		case strings.HasPrefix(unit, "mo") || unit == "月":
			total += val * 30 * 86400
		case strings.HasPrefix(unit, "w") || unit == "周" || unit == "星期":
			total += val * 7 * 86400
		case strings.HasPrefix(unit, "d") || unit == "天" || unit == "日":
			total += val * 86400
		case strings.HasPrefix(unit, "h") || unit == "时" || unit == "小时" || unit == "小時":
			total += val * 3600
		case strings.HasPrefix(unit, "m") || unit == "分" || unit == "分钟" || unit == "分鐘":
			total += val * 60
		case strings.HasPrefix(unit, "s") || unit == "秒":
			total += val
		}
	}
	return int64(total)
}

// ParseTTL 将相对时间（例如 "3天2时前"）转为基于 now 的时间戳。
func ParseTTL(raw string, now time.Time) time.Time {
	secs := ParseDurationSeconds(raw)
	if secs <= 0 {
		return time.Time{}
	}
	return now.Add(-time.Duration(secs) * time.Second)
}

// InfoHashToMagnet 将 infohash 转换为公开 magnet 链接。
func InfoHashToMagnet(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if reInfoHashV1.MatchString(trimmed) {
		return fmt.Sprintf("magnet:?xt=urn:btih:%s", trimmed)
	}
	if reInfoHashV2.MatchString(trimmed) {
		return fmt.Sprintf("magnet:?xt=urn:btmh:1220%s", trimmed)
	}
	return raw
}

// MagnetToInfoHash 从 magnet 链接提取 infohash。
func MagnetToInfoHash(raw string) string {
	m := reMagnetHash.FindStringSubmatch(raw)
	if len(m) >= 2 && m[1] != "" {
		return m[1]
	}
	if len(m) >= 3 && m[2] != "" {
		return m[2]
	}
	return ""
}

// ExtractIMDbID 从文本或链接提取 tt 编号。
func ExtractIMDbID(raw string) string {
	return reIMDbID.FindString(raw)
}
