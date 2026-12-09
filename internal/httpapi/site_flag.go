package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
)

type siteFlag struct {
	Set   bool
	Value int
}

func (flag *siteFlag) UnmarshalJSON(data []byte) error {
	switch string(bytes.TrimSpace(data)) {
	case "true", "1":
		*flag = siteFlag{Set: true, Value: 1}
	case "false", "0":
		*flag = siteFlag{Set: true, Value: 0}
	case "null", `""`:
		*flag = siteFlag{}
	default:
		return errors.New("site flag must be true, false, 0, 1, or null")
	}
	return nil
}

// siteOptionalBool 兼容 V2 前端表单的布尔/0/1/字符串/空串/null。
type siteOptionalBool struct {
	Set   bool
	Value bool
}

func (b *siteOptionalBool) UnmarshalJSON(data []byte) error {
	switch strings.ToLower(string(bytes.TrimSpace(data))) {
	case "true", "1", `"true"`, `"1"`:
		*b = siteOptionalBool{Set: true, Value: true}
	case "false", "0", `"false"`, `"0"`:
		*b = siteOptionalBool{Set: true, Value: false}
	case "null", `""`, "":
		*b = siteOptionalBool{}
	default:
		return errors.New("site boolean field must be true, false, 0, 1, or null")
	}
	return nil
}

// siteOptionalInt 兼容 V2 前端表单的整数/数字字符串/空串/null（如 VTextField 清空后传 ""）。
type siteOptionalInt struct {
	Set   bool
	Value int
}

func (v *siteOptionalInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*v = siteOptionalInt{}
		return nil
	}
	if trimmed[0] == '"' {
		var raw string
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return err
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			*v = siteOptionalInt{}
			return nil
		}
		n, err := parseSiteIntegerToken(raw)
		if err != nil {
			return err
		}
		*v = siteOptionalInt{Set: true, Value: n}
		return nil
	}
	n, err := parseSiteIntegerToken(string(trimmed))
	if err != nil {
		return err
	}
	*v = siteOptionalInt{Set: true, Value: n}
	return nil
}

func parseSiteIntegerToken(raw string) (int, error) {
	if n, err := strconv.Atoi(raw); err == nil {
		return n, nil
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f {
		return int(f), nil
	}
	return 0, errors.New("site numeric field must be an integer")
}
