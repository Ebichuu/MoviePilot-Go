package organization

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/moviepilot-go/moviepilot-go/internal/events"
	"github.com/moviepilot-go/moviepilot-go/internal/media"
	"github.com/moviepilot-go/moviepilot-go/internal/organizer"
)

// TransferEventEmitter broadcasts transfer lifecycle events to an event bus or callback.
type TransferEventEmitter func(eventType string, payload map[string]any)

// EventBusEmitter adapts an *events.Bus into a TransferEventEmitter.
func EventBusEmitter(bus *events.Bus) TransferEventEmitter {
	if bus == nil {
		return nil
	}
	return func(eventType string, payload map[string]any) {
		bus.Publish(events.Event{
			Type:    eventType,
			Payload: payload,
		})
	}
}

// ShouldDeleteReplacedFiles returns true when overwriteMode triggers best-version
// wash/replace cleanup of older versions of the same movie or episode.
// Aligned with V2 transhandler.py: only overwrite_mode == "latest" deletes other
// versions in the target directory; "always" and "size" only handle same-filename overwrites.
func ShouldDeleteReplacedFiles(overwriteMode string) bool {
	return strings.EqualFold(strings.TrimSpace(overwriteMode), "latest")
}

// ParseTransferMode maps V2 transfer mode strings (copy/move/link/hardlink/softlink/symlink)
// into organizer.Mode.
func ParseTransferMode(raw string) (organizer.Mode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "copy":
		return organizer.Copy, true
	case "move":
		return organizer.Move, true
	case "link", "hardlink":
		return organizer.Hardlink, true
	case "softlink", "symlink":
		return organizer.Symlink, true
	default:
		return "", false
	}
}

// TransferRequest describes one unified local transfer executed through the shared pipeline.
type TransferRequest struct {
	EntryPoint      string
	SourcePath      string
	SourceRoot      string
	TargetPath      string
	TargetRoot      string
	Mode            organizer.Mode
	OverwriteMode   string
	Templates       NamingTemplates
	MediaType       string
	Category        string
	TypeFolder      bool
	CategoryFolder  bool
	PreviousTargets []string
	SkipCompanions  map[string]struct{}
	EmitEvent       TransferEventEmitter
	OnProgress      func(bytes int64)
}

// TransferResult summarizes the outcome of ExecuteLocalTransfer.
type TransferResult struct {
	SourcePath            string
	TargetPath            string
	IsBluRay              bool
	FilesTransferred      int
	BytesTransferred      int64
	ReplacedFiles         []string
	CompanionsTransferred []CompanionFile
	CompanionsFailed      []CompanionFile
}

// FinalizeVideoRequest carries parameters for post-transfer wash cleanup and companion migration.
type FinalizeVideoRequest struct {
	EntryPoint      string
	SourcePath      string
	SourceRoot      string
	TargetPath      string
	TargetRoot      string
	Mode            organizer.Mode
	OverwriteMode   string
	PreviousTargets []string
	SkipCompanions  map[string]struct{}
	EmitEvent       TransferEventEmitter
}

// FinalizeVideoResult records old files removed and companion files migrated.
type FinalizeVideoResult struct {
	ReplacedFiles         []string
	CompanionsTransferred []CompanionFile
	CompanionsFailed      []CompanionFile
}

// ExecuteLocalTransfer is the unified local transfer pipeline shared across all 5 entry points
// (directory monitor, download-complete organization, manual transfer simple, manual transfer V2,
// and workflow transfer). It handles:
//  1. Blu-ray BDMV disc detection and whole-disc directory structure preservation;
//  2. Regular file fingerprinting, atomic plan building, and verified execution;
//  3. Best-version / overwrite old-version cleanup (DeleteReplacedFiles);
//  4. Companion subtitle (RMT_SUBEXT) and external audio (RMT_AUDIOEXT) migration;
//  5. Consistent transfer.failed / subtitle.transfer.* / audio.transfer.* event emission.
func ExecuteLocalTransfer(ctx context.Context, req TransferRequest) (TransferResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	src := filepath.Clean(strings.TrimSpace(req.SourcePath))
	if src == "" || src == "." {
		err := errors.New("源路径不能为空")
		emitTransferFailed(req.EmitEvent, req.EntryPoint, src, req.TargetPath, string(req.Mode), false, err)
		return TransferResult{}, err
	}
	mode := req.Mode
	if mode == "" {
		mode = organizer.Move
	}

	// 1. Blu-ray BDMV disc detection (either disc root dir or a path inside BDMV/CERTIFICATE).
	if discRoot, isBDMV := resolveBluRaySource(src); isBDMV {
		return executeBluRayTransfer(ctx, req, discRoot, mode)
	}

	target := filepath.Clean(strings.TrimSpace(req.TargetPath))
	if target == "" || target == "." {
		err := errors.New("目标路径不能为空")
		emitTransferFailed(req.EmitEvent, req.EntryPoint, src, target, string(mode), false, err)
		return TransferResult{}, err
	}
	sourceRoot := filepath.Clean(strings.TrimSpace(req.SourceRoot))
	if sourceRoot == "" || sourceRoot == "." {
		sourceRoot = filepath.Dir(src)
	}
	targetRoot := filepath.Clean(strings.TrimSpace(req.TargetRoot))
	if targetRoot == "" || targetRoot == "." {
		targetRoot = filepath.Dir(target)
	}

	size, sum, err := organizer.FingerprintFile(ctx, src)
	if err != nil {
		wrapped := fmt.Errorf("计算文件指纹失败: %w", err)
		emitTransferFailed(req.EmitEvent, req.EntryPoint, src, target, string(mode), false, wrapped)
		return TransferResult{}, wrapped
	}
	plan, err := organizer.BuildPlan(targetRoot, []organizer.Operation{{
		Source:         src,
		Target:         target,
		Mode:           mode,
		OverwriteMode:  strings.ToLower(strings.TrimSpace(req.OverwriteMode)),
		ExpectedSize:   size,
		ExpectedSHA256: sum,
	}})
	if err != nil {
		wrapped := fmt.Errorf("构建整理计划失败: %w", err)
		emitTransferFailed(req.EmitEvent, req.EntryPoint, src, target, string(mode), false, wrapped)
		return TransferResult{}, wrapped
	}
	if err := organizer.ExecuteWithinSourceRoot(ctx, sourceRoot, plan); err != nil {
		emitTransferFailed(req.EmitEvent, req.EntryPoint, src, target, string(mode), false, err)
		return TransferResult{}, err
	}
	if req.OnProgress != nil {
		req.OnProgress(size)
	}

	res := TransferResult{
		SourcePath:       src,
		TargetPath:       target,
		IsBluRay:         false,
		FilesTransferred: 1,
		BytesTransferred: size,
	}
	if IsVideoFilename(src) || IsVideoFilename(target) {
		fin := FinalizeLocalVideoTransfer(ctx, FinalizeVideoRequest{
			EntryPoint:      req.EntryPoint,
			SourcePath:      src,
			SourceRoot:      sourceRoot,
			TargetPath:      target,
			TargetRoot:      targetRoot,
			Mode:            mode,
			OverwriteMode:   req.OverwriteMode,
			PreviousTargets: req.PreviousTargets,
			SkipCompanions:  req.SkipCompanions,
			EmitEvent:       req.EmitEvent,
		})
		res.ReplacedFiles = fin.ReplacedFiles
		res.CompanionsTransferred = fin.CompanionsTransferred
		res.CompanionsFailed = fin.CompanionsFailed
	}
	return res, nil
}

// FinalizeLocalVideoTransfer runs best-version old-file cleanup and companion
// subtitle/audio track migration after a primary video file has been transferred.
func FinalizeLocalVideoTransfer(ctx context.Context, req FinalizeVideoRequest) FinalizeVideoResult {
	var res FinalizeVideoResult
	if ctx == nil {
		ctx = context.Background()
	}
	src := filepath.Clean(strings.TrimSpace(req.SourcePath))
	dst := filepath.Clean(strings.TrimSpace(req.TargetPath))
	if src == "" || src == "." || dst == "" || dst == "." {
		return res
	}
	mode := req.Mode
	if mode == "" {
		mode = organizer.Move
	}
	overwriteMode := strings.ToLower(strings.TrimSpace(req.OverwriteMode))

	if ShouldDeleteReplacedFiles(overwriteMode) || len(req.PreviousTargets) > 0 {
		if deleted, _ := DeleteReplacedFiles(dst, req.PreviousTargets); len(deleted) > 0 {
			res.ReplacedFiles = deleted
		}
	}

	sourceRoot := filepath.Clean(strings.TrimSpace(req.SourceRoot))
	if sourceRoot == "" || sourceRoot == "." {
		sourceRoot = filepath.Dir(src)
	}
	targetRoot := filepath.Clean(strings.TrimSpace(req.TargetRoot))
	if targetRoot == "" || targetRoot == "." {
		targetRoot = filepath.Dir(dst)
	}

	companions := FindCompanionFiles(src, dst)
	for _, comp := range companions {
		if len(req.SkipCompanions) > 0 {
			if _, skip := req.SkipCompanions[strings.ToLower(filepath.Clean(comp.SourcePath))]; skip {
				continue
			}
		}
		size, sum, fpErr := organizer.FingerprintFile(ctx, comp.SourcePath)
		var transferErr error
		if fpErr != nil {
			transferErr = fpErr
		} else if plan, perr := organizer.BuildPlan(targetRoot, []organizer.Operation{{
			Source:         comp.SourcePath,
			Target:         comp.TargetPath,
			Mode:           mode,
			OverwriteMode:  overwriteMode,
			ExpectedSize:   size,
			ExpectedSHA256: sum,
		}}); perr != nil {
			transferErr = perr
		} else {
			transferErr = organizer.ExecuteWithinSourceRoot(ctx, sourceRoot, plan)
		}

		payload := map[string]any{
			"entry_point": req.EntryPoint,
			"source_path": comp.SourcePath,
			"target_path": comp.TargetPath,
			"kind":        string(comp.Kind),
			"lang":        comp.LangTag,
		}
		if transferErr != nil {
			res.CompanionsFailed = append(res.CompanionsFailed, comp)
			if req.EmitEvent != nil {
				payload["error"] = transferErr.Error()
				if comp.Kind == CompanionAudio {
					req.EmitEvent(events.TypeAudioTransferFailed, payload)
				} else {
					req.EmitEvent(events.TypeSubtitleTransferFailed, payload)
				}
			}
			continue
		}
		res.CompanionsTransferred = append(res.CompanionsTransferred, comp)
		if req.EmitEvent != nil {
			if comp.Kind == CompanionAudio {
				req.EmitEvent(events.TypeAudioTransferComplete, payload)
			} else {
				req.EmitEvent(events.TypeSubtitleTransferComplete, payload)
			}
		}
	}
	return res
}

func resolveBluRaySource(src string) (string, bool) {
	if IsBluRayDir(src) {
		return filepath.Clean(src), true
	}
	if root, ok := FindBluRayRoot(src); ok && IsBluRayDir(root) {
		return filepath.Clean(root), true
	}
	return "", false
}

func executeBluRayTransfer(
	ctx context.Context,
	req TransferRequest,
	discRoot string,
	mode organizer.Mode,
) (TransferResult, error) {
	targetDir, targetRoot, err := resolveBluRayTargetDir(req, discRoot)
	if err != nil {
		emitTransferFailed(req.EmitEvent, req.EntryPoint, discRoot, req.TargetPath, string(mode), true, err)
		return TransferResult{}, err
	}
	sourceRoot := filepath.Clean(strings.TrimSpace(req.SourceRoot))
	if sourceRoot == "" || sourceRoot == "." {
		sourceRoot = discRoot
	}
	overwriteMode := strings.ToLower(strings.TrimSpace(req.OverwriteMode))

	var ops []organizer.Operation
	var totalBytes int64
	walkErr := filepath.WalkDir(discRoot, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, rErr := filepath.Rel(discRoot, p)
		if rErr != nil {
			return rErr
		}
		size, sum, fpErr := organizer.FingerprintFile(ctx, p)
		if fpErr != nil {
			return fpErr
		}
		totalBytes += size
		ops = append(ops, organizer.Operation{
			Source:         p,
			Target:         filepath.Join(targetDir, rel),
			Mode:           mode,
			OverwriteMode:  overwriteMode,
			ExpectedSize:   size,
			ExpectedSHA256: sum,
		})
		return nil
	})
	if walkErr != nil {
		emitTransferFailed(req.EmitEvent, req.EntryPoint, discRoot, targetDir, string(mode), true, walkErr)
		return TransferResult{}, walkErr
	}
	if len(ops) == 0 {
		return TransferResult{
			SourcePath: discRoot,
			TargetPath: targetDir,
			IsBluRay:   true,
		}, nil
	}
	plan, err := organizer.BuildPlan(targetRoot, ops)
	if err != nil {
		emitTransferFailed(req.EmitEvent, req.EntryPoint, discRoot, targetDir, string(mode), true, err)
		return TransferResult{}, err
	}
	if err := organizer.ExecuteWithinSourceRoot(ctx, sourceRoot, plan); err != nil {
		emitTransferFailed(req.EmitEvent, req.EntryPoint, discRoot, targetDir, string(mode), true, err)
		return TransferResult{}, err
	}
	if req.OnProgress != nil {
		req.OnProgress(totalBytes)
	}
	return TransferResult{
		SourcePath:       discRoot,
		TargetPath:       targetDir,
		IsBluRay:         true,
		FilesTransferred: len(ops),
		BytesTransferred: totalBytes,
	}, nil
}

func resolveBluRayTargetDir(req TransferRequest, discRoot string) (targetDir string, targetRoot string, err error) {
	explicitTarget := filepath.Clean(strings.TrimSpace(req.TargetPath))
	if explicitTarget == "." {
		explicitTarget = ""
	}
	explicitRoot := filepath.Clean(strings.TrimSpace(req.TargetRoot))
	if explicitRoot == "." {
		explicitRoot = ""
	}

	if explicitTarget != "" {
		if IsVideoFilename(explicitTarget) {
			targetDir = filepath.Dir(explicitTarget)
		} else {
			targetDir = explicitTarget
		}
		if explicitRoot != "" {
			targetRoot = explicitRoot
		} else {
			targetRoot = filepath.Dir(targetDir)
		}
		return targetDir, targetRoot, nil
	}

	if explicitRoot == "" {
		return "", "", errors.New("蓝光原盘整理缺少目标路径")
	}
	relDir, renderErr := RenderBluRayTargetDir(discRoot, req.Templates)
	if renderErr != nil {
		return "", "", renderErr
	}
	parsed := media.ParsePath(discRoot, media.Options{})
	mediaType := strings.TrimSpace(req.MediaType)
	if mediaType == "" {
		mediaType = string(parsed.Type)
	}
	category := strings.TrimSpace(req.Category)
	prefix := make([]string, 0, 2)
	if req.TypeFolder && mediaType != "" && mediaType != string(media.TypeUnknown) {
		prefix = append(prefix, mediaType)
	}
	if req.CategoryFolder && category != "" {
		prefix = append(prefix, category)
	}
	if len(prefix) > 0 {
		relDir = path.Join(append(prefix, relDir)...)
	}
	return filepath.Clean(filepath.Join(explicitRoot, filepath.FromSlash(relDir))), explicitRoot, nil
}

func emitTransferFailed(emit TransferEventEmitter, entryPoint, source, target, mode string, isBluRay bool, err error) {
	if emit == nil || err == nil {
		return
	}
	payload := map[string]any{
		"source":      entryPoint,
		"source_path": source,
		"target_path": target,
		"mode":        mode,
		"error":       err.Error(),
	}
	if isBluRay {
		payload["bluray"] = true
	}
	emit(events.TypeTransferFailed, payload)
}
