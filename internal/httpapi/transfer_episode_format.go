package httpapi

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/organization"
)

type episodePatternCandidate struct {
	name     string
	re       *regexp.Regexp
	template func(match []string) string
}

var episodeFormatCandidates = []episodePatternCandidate{
	{
		name: "SxxExx",
		re:   regexp.MustCompile(`(?i)\b(S\d{1,2}E)(\d{1,4})\b`),
		template: func(m []string) string {
			return strings.ToUpper(m[1]) + "{ep}"
		},
	},
	{
		name: "EPxx",
		re:   regexp.MustCompile(`(?i)\b(EP)(\d{1,4})\b`),
		template: func(m []string) string {
			return strings.ToUpper(m[1]) + "{ep}"
		},
	},
	{
		name: "第xx集",
		re:   regexp.MustCompile(`第\s*(\d{1,4})\s*([集话話])`),
		template: func(m []string) string {
			return "第{ep}" + m[2]
		},
	},
	{
		name: "BracketEp",
		re:   regexp.MustCompile(`\[(\d{1,4})(?:v\d+)?\]`),
		template: func(_ []string) string {
			return "[{ep}]"
		},
	},
	{
		name: "DashEp",
		re:   regexp.MustCompile(`\s-\s(\d{1,4})(?:\s|\[|\.|$)`),
		template: func(_ []string) string {
			return " - {ep}"
		},
	},
	{
		name: "Exx",
		re:   regexp.MustCompile(`(?i)(?:^|[\s._-])(E)(\d{1,4})(?:$|[\s._-])`),
		template: func(m []string) string {
			return strings.ToUpper(m[1]) + "{ep}"
		},
	},
}

// recommendEpisodeFormat 对应 V2 `POST /transfer/episode-format/recommend`：
// 根据整季文件名清单分析最稳定的集号命名模式，返回 V2 兼容的 `{ep}` 定位格式与识别统计。
func (d Dependencies) recommendEpisodeFormat(w http.ResponseWriter, r *http.Request) {
	var raw any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "请提供有效的文件清单"})
		return
	}
	files := d.collectEpisodeCandidateFileNames(r.Context(), raw)
	if len(files) == 0 {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "文件清单为空，无法推荐集号格式"})
		return
	}

	bestFormat := ""
	bestRuleName := ""
	bestPattern := ""
	bestSampleFile := ""
	bestMatches := 0
	var bestEpisodes []int

	for _, cand := range episodeFormatCandidates {
		templateCounts := make(map[string]int)
		episodesByTpl := make(map[string][]int)
		sampleByTpl := make(map[string]string)
		for _, name := range files {
			m := cand.re.FindStringSubmatch(name)
			if len(m) == 0 {
				continue
			}
			// 集号捕获组总是第一个纯数字子串。
			epNum := 0
			for _, sub := range m[1:] {
				if parsed, err := strconv.Atoi(sub); err == nil && parsed > 0 {
					epNum = parsed
					break
				}
			}
			if epNum <= 0 {
				continue
			}
			tpl := cand.template(m)
			templateCounts[tpl]++
			episodesByTpl[tpl] = append(episodesByTpl[tpl], epNum)
			if sampleByTpl[tpl] == "" {
				sampleByTpl[tpl] = name
			}
		}
		for tpl, count := range templateCounts {
			if count > bestMatches {
				bestMatches = count
				bestFormat = tpl
				bestRuleName = cand.name
				bestPattern = cand.re.String()
				bestSampleFile = sampleByTpl[tpl]
				bestEpisodes = episodesByTpl[tpl]
			}
		}
	}

	if bestFormat == "" || bestMatches == 0 {
		writeJSON(w, http.StatusOK, Response{
			Success: false,
			Message: "未能从文件清单中识别到统一的集号格式",
		})
		return
	}

	sort.Ints(bestEpisodes)
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Message: "集号格式推荐成功",
		Data: map[string]any{
			"episode_format": bestFormat,
			"rule_name":      bestRuleName,
			"pattern":        bestPattern,
			"sample_file":    bestSampleFile,
			"matched_count":  bestMatches,
			"total_count":    len(files),
			"episodes":       bestEpisodes,
		},
	})
}

func (d Dependencies) collectEpisodeCandidateFileNames(ctx context.Context, raw any) []string {
	var out []string
	var collect func(v any)
	collect = func(v any) {
		switch typed := v.(type) {
		case string:
			name := path.Base(strings.ReplaceAll(strings.TrimSpace(typed), `\`, "/"))
			if name != "" && name != "." && name != "/" {
				out = append(out, name)
			}
		case []any:
			for _, item := range typed {
				collect(item)
			}
		case map[string]any:
			matchedContainer := false
			for _, key := range []string{"files", "fileitems", "fileitem", "items", "paths", "names"} {
				if list, ok := typed[key]; ok && list != nil {
					matchedContainer = true
					collect(list)
				}
			}
			if matchedContainer {
				return
			}
			itemType, _ := typed["type"].(string)
			itemStorage, _ := typed["storage"].(string)
			itemPath, _ := typed["path"].(string)
			if strings.EqualFold(strings.TrimSpace(itemType), "dir") && strings.TrimSpace(itemPath) != "" {
				st := strings.TrimSpace(itemStorage)
				if st == "" {
					st = "local"
				}
				if expanded := d.listDirVideoNamesForRecommend(ctx, st, strings.TrimSpace(itemPath)); len(expanded) > 0 {
					out = append(out, expanded...)
					return
				}
			}
			for _, key := range []string{"name", "path", "filename"} {
				if s, ok := typed[key].(string); ok && strings.TrimSpace(s) != "" {
					collect(s)
					break
				}
			}
		}
	}
	collect(raw)
	return out
}

func (d Dependencies) listDirVideoNamesForRecommend(ctx context.Context, storageName, dirPath string) []string {
	var names []string
	if strings.EqualFold(storageName, "local") {
		resolved := d.resolveLocalStoragePath(dirPath)
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil
		}
		_ = filepath.WalkDir(resolved, func(_ string, entry fs.DirEntry, wErr error) error {
			if wErr != nil || entry.IsDir() {
				return nil
			}
			if !strings.HasPrefix(entry.Name(), ".") && organization.IsVideoFilename(entry.Name()) {
				names = append(names, entry.Name())
			}
			if len(names) >= 200 {
				return fs.SkipAll
			}
			return nil
		})
		return names
	}
	provider := d.storageProvider()
	if provider == nil {
		return nil
	}
	d.walkRemoteFiles(ctx, storageName, dirPath, 0, 0, func(remotePath string) {
		if len(names) < 200 {
			names = append(names, path.Base(strings.ReplaceAll(remotePath, `\`, "/")))
		}
	})
	return names
}

func extractCandidateFileNames(raw any) []string {
	return (Dependencies{}).collectEpisodeCandidateFileNames(context.Background(), raw)
}
