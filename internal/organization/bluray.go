package organization

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/media"
)

// IsBluRayDir 判断给定目录是否为蓝光原盘根目录（包含 BDMV 或 CERTIFICATE 子目录，对齐 V2 SystemUtils.is_bluray_dir）。
func IsBluRayDir(dirPath string) bool {
	cleaned := strings.TrimSpace(dirPath)
	if cleaned == "" {
		return false
	}
	dirInfo, err := os.Stat(cleaned)
	if err != nil || !dirInfo.IsDir() {
		return false
	}
	// 对齐 V2 SystemUtils.is_bluray_dir：存在 BDMV 或 CERTIFICATE 子目录即视为蓝光原盘目录，
	// 同时兼容大小写敏感文件系统中的小写目录名。
	for _, marker := range []string{"BDMV", "bdmv", "CERTIFICATE", "certificate"} {
		if info, err := os.Stat(filepath.Join(cleaned, marker)); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// FindBluRayRoot 检测文件路径是否位于蓝光原盘目录（.../MovieDir/BDMV/STREAM/00001.m2ts）内；
// 若命中则返回原盘根目录路径与 true，避免整理器拆散原盘内部 .m2ts 流文件。
func FindBluRayRoot(filePath string) (string, bool) {
	norm := strings.ReplaceAll(strings.TrimSpace(filePath), `\`, "/")
	if norm == "" {
		return "", false
	}
	parts := strings.Split(norm, "/")
	for i := len(parts) - 1; i >= 1; i-- {
		upper := strings.ToUpper(strings.TrimSpace(parts[i]))
		if upper == "BDMV" || upper == "CERTIFICATE" {
			root := strings.Join(parts[:i], "/")
			if root != "" {
				return filepath.FromSlash(root), true
			}
		}
	}
	if IsBluRayDir(filePath) {
		return filepath.Clean(filePath), true
	}
	return "", false
}

// RenderBluRayTargetDir 为蓝光原盘根目录生成相对于媒体库根目录的目标文件夹路径（保持内部 BDMV/CERTIFICATE 结构完整）。
func RenderBluRayTargetDir(discDirPath string, templates NamingTemplates) (string, error) {
	cleaned := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(discDirPath), `\`, "/"), "/")
	if cleaned == "" || cleaned == "." || cleaned == "/" {
		return "", errors.New("蓝光原盘目录不能为空")
	}
	parsed := media.ParsePath(cleaned, media.Options{})
	title := strings.TrimSpace(parsed.Name())
	if title == "" {
		title = path.Base(cleaned)
	}
	relFile, err := RenderRelativeTarget(NamingInput{
		SourcePath: cleaned + ".bdmv",
		MediaType:  string(parsed.Type),
		Title:      title,
		Year:       parsed.Year,
		Season:     parsed.BeginSeason,
	}, templates)
	if err != nil {
		return "", err
	}
	targetDir := path.Dir(relFile)
	if targetDir == "" || targetDir == "." || targetDir == "/" {
		targetDir = sanitizePathSegment(title)
		if parsed.Year != "" {
			targetDir += " (" + parsed.Year + ")"
		}
	}
	return targetDir, nil
}
