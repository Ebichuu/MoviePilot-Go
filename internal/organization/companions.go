package organization

import (
	"os"
	"path/filepath"
	"strings"
)

// CompanionKind 标识与主视频文件配套整理的附属文件类型。
type CompanionKind string

const (
	CompanionSubtitle CompanionKind = "subtitle"
	CompanionAudio    CompanionKind = "audio"
)

// CompanionFile 描述一个待随主视频一起整理的配套字幕或外挂音轨文件。
type CompanionFile struct {
	SourcePath string
	TargetPath string
	Kind       CompanionKind
	LangTag    string
	Ext        string
}

// FindCompanionFiles 扫描 videoSourcePath 同目录下的配套字幕（RMT_SUBEXT）与外挂音轨（RMT_AUDIOEXT），
// 按主视频目标路径生成对应的目标文件名（保留语言/默认标记，纯无标记字幕自动追加 DEFAULT_SUB 标记）。
func FindCompanionFiles(videoSourcePath, videoTargetPath string) []CompanionFile {
	srcDir := filepath.Dir(videoSourcePath)
	srcBase := filepath.Base(videoSourcePath)
	srcExt := filepath.Ext(srcBase)
	srcStem := strings.TrimSuffix(srcBase, srcExt)
	if srcStem == "" {
		return nil
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return nil
	}

	dstDir := filepath.Dir(videoTargetPath)
	dstBase := filepath.Base(videoTargetPath)
	dstStem := strings.TrimSuffix(dstBase, filepath.Ext(dstBase))
	lowerSrcStem := strings.ToLower(srcStem)
	defaultSub := strings.TrimSpace(DefaultSubTag())

	var result []CompanionFile
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := filepath.Ext(name)
		var kind CompanionKind
		switch {
		case IsSubExt(ext):
			kind = CompanionSubtitle
		case IsAudioExt(ext):
			kind = CompanionAudio
		default:
			continue
		}
		stem := strings.TrimSuffix(name, ext)
		lowerStem := strings.ToLower(stem)
		if lowerStem != lowerSrcStem && !strings.HasPrefix(lowerStem, lowerSrcStem+".") && !strings.HasPrefix(lowerStem, lowerSrcStem+"_") && !strings.HasPrefix(lowerStem, lowerSrcStem+"-") {
			continue
		}
		suffix := strings.TrimLeft(stem[len(srcStem):], "._- ")
		var targetName string
		if suffix != "" {
			targetName = dstStem + "." + suffix + ext
		} else if kind == CompanionSubtitle && defaultSub != "" {
			targetName = dstStem + "." + defaultSub + ".default" + ext
		} else {
			targetName = dstStem + ext
		}
		result = append(result, CompanionFile{
			SourcePath: filepath.Join(srcDir, name),
			TargetPath: filepath.Join(dstDir, targetName),
			Kind:       kind,
			LangTag:    suffix,
			Ext:        ext,
		})
	}
	return result
}
