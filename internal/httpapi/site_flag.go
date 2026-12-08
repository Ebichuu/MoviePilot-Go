package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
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
		n, err := strconv.Atoi(raw)
		if err != nil {
			return errors.New("site numeric field must be an integer")
		}
		*v = siteOptionalInt{Set: true, Value: n}
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return errors.New("site numeric field must be an integer")
	}
	*v = siteOptionalInt{Set: true, Value: n}
	return nil
}
