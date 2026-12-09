package httpapi

import (
	"fmt"
	"net/http"
	"path"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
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
	if template == "" {
		template = defaultTransferNameTemplate
		if usedPathParam && !isDir {
			parsed := media.Parse(base, media.Options{})
			if strings.TrimSpace(parsed.Season()) != "" || strings.TrimSpace(parsed.Episode()) != "" {
				template = defaultTVFileTransferNameTemplate
			}
		}
	}
	var (
		named string
		err   error
	)
	if isDir {
		named, err = renderTransferNameWithType(base, template, true)
	} else {
		named, err = renderTransferName(base, template)
	}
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
	parsed := media.Parse(base, media.Options{})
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
	context := map[string]any{
		"file":  base,
		"ext":   ext,
		"title": titleVal,
		"year":  strings.TrimSpace(parsed.Year),
		"type":  strings.TrimSpace(string(parsed.Type)),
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
