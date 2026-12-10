package httpapi

import (
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/metadata"
	"github.com/moviepilot-go/moviepilot-go/internal/organization"
	"github.com/moviepilot-go/moviepilot-go/internal/templating"
)

// transferName 对应 V2 `GET /transfer/name?path=&filetype=`（文件管理器智能重命名）与
// `GET /transfer/name?filename=&template=`（重命名模板预览）：
// 用内置模板引擎渲染整理后的文件或目录名。
func (d Dependencies) transferName(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	filename := strings.TrimSpace(query.Get("filename"))
	rawPath := strings.TrimSpace(query.Get("path"))
	fileType := strings.ToLower(strings.TrimSpace(query.Get("filetype")))
	usedPathParam := false
	if filename == "" && rawPath != "" {
		filename = rawPath
		usedPathParam = true
	}
	if filename == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "filename不能为空"})
		return
	}
	isDir := fileType == "dir" || fileType == "folder" || fileType == "directory"
	normalized := strings.TrimRight(strings.ReplaceAll(filename, "\\", "/"), "/")
	if normalized == "" {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "filename不能为空"})
		return
	}
	base := path.Base(normalized)
	template := strings.TrimSpace(query.Get("template"))
	parseOpts := d.mediaParseOptions(r.Context(), nil)
	// 对齐 V2 `GET /transfer/name?path=...&filetype=...`：未传自定义 template 时使用 V2 默认电影/剧集重命名模板。
	if usedPathParam && template == "" {
		parsed := media.ParsePath(normalized, parseOpts)
		title := strings.TrimSpace(parsed.Name())
		year := strings.TrimSpace(parsed.Year)
		mediaType := ""
		if parsed.Type != "" && parsed.Type != media.TypeUnknown {
			mediaType = normalizeV2MediaTypeLabel(string(parsed.Type))
		}
		if d.Metadata != nil && title != "" {
			if searchRes, sErr := d.Metadata.Search(r.Context(), metadata.Query{Keyword: title}); sErr == nil && len(searchRes.Matches) > 0 {
				best := searchRes.Matches[0].Media
				if strings.TrimSpace(best.Title) != "" {
					title = strings.TrimSpace(best.Title)
				}
				if best.Year > 0 {
					year = strconv.Itoa(best.Year)
				}
				if strings.TrimSpace(best.Type) != "" {
					mediaType = normalizeV2MediaTypeLabel(best.Type)
				}
			}
		}
		rel, rErr := organization.RenderRelativeTarget(organization.NamingInput{
			SourcePath: normalized,
			MediaType:  mediaType,
			Title:      title,
			Year:       year,
		}, d.namingTemplates())
		if rErr == nil && strings.TrimSpace(rel) != "" {
			named := path.Base(rel)
			if isDir {
				parts := strings.Split(strings.Trim(rel, "/"), "/")
				if len(parts) > 0 && strings.TrimSpace(parts[0]) != "" {
					named = parts[0]
				}
			}
			writeJSON(w, http.StatusOK, Response{
				Success: true,
				Data:    map[string]any{"name": named, "file": base},
			})
			return
		}
	}
	if template == "" {
		template = defaultTransferNameTemplate
		if usedPathParam && !isDir {
			parsed := media.Parse(base, parseOpts)
			if strings.TrimSpace(parsed.Season()) != "" || strings.TrimSpace(parsed.Episode()) != "" {
				template = defaultTVFileTransferNameTemplate
			}
		}
	}
	var (
		named string
		err   error
	)
	named, err = renderTransferNameWithOptions(base, template, isDir, parseOpts)
	if err != nil {
		writeJSON(w, http.StatusOK, Response{Success: false, Message: "命名模板渲染失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, Response{
		Success: true,
		Data:    map[string]any{"name": named, "template": template, "file": base},
	})
}

const (
	defaultTransferNameTemplate       = "{{ title }}{% if year %} ({{ year }}){% endif %}"
	defaultTVFileTransferNameTemplate = "{{ title }}{% if year %} ({{ year }}){% endif %}{% if season_episode %} - {{ season_episode }}{% endif %}"
)

// renderTransferName 用内置模板引擎渲染文件名；扩展名缺失时补回原扩展名。
func renderTransferName(base, template string) (string, error) {
	return renderTransferNameWithType(base, template, false)
}

func renderTransferNameWithType(base, template string, isDir bool) (string, error) {
	return renderTransferNameWithOptions(base, template, isDir, media.Options{})
}

func renderTransferNameWithOptions(base, template string, isDir bool, parseOpts media.Options) (string, error) {
	parsed := media.Parse(base, parseOpts)
	seasonRaw := strings.TrimSpace(parsed.Season())
	episodeRaw := strings.TrimSpace(parsed.Episode())
	ext := ""
	if !isDir {
		ext = strings.TrimPrefix(path.Ext(base), ".")
	}
	titleVal := strings.TrimSpace(parsed.Name())
	if titleVal == "" {
		if ext != "" {
			titleVal = strings.TrimSuffix(base, "."+ext)
		} else {
			titleVal = base
		}
	}
	editionParts := make([]string, 0, 2)
	if rt := strings.TrimSpace(parsed.ResourceType); rt != "" {
		editionParts = append(editionParts, rt)
	}
	if re := strings.TrimSpace(parsed.ResourceEffect); re != "" {
		editionParts = append(editionParts, re)
	}
	edition := strings.Join(editionParts, " ")
	termParts := make([]string, 0, 4)
	for _, p := range []string{edition, strings.TrimSpace(parsed.Resolution), strings.TrimSpace(parsed.VideoEncode), strings.TrimSpace(parsed.AudioEncode)} {
		if p != "" {
			termParts = append(termParts, p)
		}
	}
	fpsStr := ""
	if parsed.FPS > 0 {
		fpsStr = strconv.Itoa(parsed.FPS)
	}
	team := strings.TrimSpace(parsed.ResourceTeam)
	if team == "" {
		team = extractMetaReleaseGroup(base)
	}
	extWithDot := ""
	if ext != "" {
		extWithDot = "." + ext
	}
	context := map[string]any{
		"file":          base,
		"original_name": base,
		"ext":           ext,
		"fileExt":       extWithDot,
		"title":         titleVal,
		"name":          titleVal,
		"en_title":      strings.TrimSpace(parsed.EnglishName),
		"en_name":       strings.TrimSpace(parsed.EnglishName),
		"cn_title":      strings.TrimSpace(parsed.ChineseName),
		"year":          strings.TrimSpace(parsed.Year),
		"type":          strings.TrimSpace(string(parsed.Type)),
		"videoFormat":   strings.TrimSpace(parsed.Resolution),
		"videoCodec":    strings.TrimSpace(parsed.VideoEncode),
		"audioCodec":    strings.TrimSpace(parsed.AudioEncode),
		"resourceType":  strings.TrimSpace(parsed.ResourceType),
		"effect":        strings.TrimSpace(parsed.ResourceEffect),
		"edition":       edition,
		"resource_term": strings.Join(termParts, " "),
		"releaseGroup":  team,
		"resourceTeam":  team,
		"webSource":     extractMetaWebSource(base),
		"customization": strings.TrimSpace(parsed.Customization),
		"fps":           fpsStr,
		"part":          strings.TrimSpace(parsed.Part),
	}
	if seasonRaw != "" {
		context["season"] = strings.TrimLeft(seasonRaw, "Ss")
	}
	if episodeRaw != "" {
		context["episode"] = strings.TrimLeft(episodeRaw, "Ee")
	}
	if seasonRaw != "" && episodeRaw != "" {
		context["season_episode"] = seasonRaw + episodeRaw
	} else if seasonRaw != "" || episodeRaw != "" {
		context["season_episode"] = seasonRaw + episodeRaw
	}
	rendered, err := templating.Render(template, context)
	if err != nil {
		return "", err
	}
	named := strings.TrimSpace(rendered)
	if named == "" {
		return "", fmt.Errorf("模板渲染结果为空")
	}
	if !isDir && ext != "" && !strings.HasSuffix(strings.ToLower(named), "."+strings.ToLower(ext)) {
		named = fmt.Sprintf("%s.%s", named, ext)
	}
	return named, nil
}
