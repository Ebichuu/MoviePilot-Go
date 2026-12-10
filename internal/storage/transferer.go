package storage

import (
	"context"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Move 在本地受限根目录内跨目录移动文件或目录（自动创建父目录，跨设备回退复制后删除）。
func (p *LocalProvider) Move(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	if ctx == nil {
		return false, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	root, err := p.root(storageName)
	if err != nil {
		return false, err
	}
	src, err := resolveLocalTransferPath(root, srcPath)
	if err != nil || src == root {
		return false, ErrPathRejected
	}
	dst, err := resolveLocalTransferPath(root, dstPath)
	if err != nil || dst == root {
		return false, ErrPathRejected
	}
	if src == dst {
		return true, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, ErrOperationFailed
	}
	if err := os.Rename(src, dst); err == nil {
		return true, nil
	}
	// 跨挂载点回退为复制 + 删除源。
	if ok, copyErr := p.Copy(ctx, storageName, srcPath, dstPath); copyErr != nil || !ok {
		return false, ErrOperationFailed
	}
	if err := os.Remove(src); err != nil {
		return false, ErrOperationFailed
	}
	return true, nil
}

// Copy 在本地受限根目录内跨目录复制文件。
func (p *LocalProvider) Copy(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	if ctx == nil {
		return false, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	root, err := p.root(storageName)
	if err != nil {
		return false, err
	}
	src, err := resolveLocalTransferPath(root, srcPath)
	if err != nil || src == root {
		return false, ErrPathRejected
	}
	dst, err := resolveLocalTransferPath(root, dstPath)
	if err != nil || dst == root {
		return false, ErrPathRejected
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, ErrOperationFailed
	}
	in, err := os.Open(src)
	if err != nil {
		return false, ErrOperationFailed
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		return false, ErrOperationFailed
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return false, ErrOperationFailed
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return false, ErrOperationFailed
	}
	return true, nil
}

// Move 在阿里云盘同盘内跨目录移动并按需重命名。
func (p *AlipanProvider) Move(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	if err := p.require(ctx, storageName); err != nil {
		return false, err
	}
	accessToken, driveID, err := p.ensureAccessToken(ctx)
	if err != nil || driveID == "" {
		return false, ErrOperationFailed
	}
	cleanSrc, err := normalizeVirtualPath(srcPath)
	if err != nil || cleanSrc == "/" {
		return false, ErrInvalidRequest
	}
	cleanDst, err := normalizeVirtualPath(dstPath)
	if err != nil || cleanDst == "/" {
		return false, ErrInvalidRequest
	}
	if cleanSrc == cleanDst {
		return true, nil
	}
	srcItem, err := p.resolveByPath(ctx, accessToken, driveID, cleanSrc)
	if err != nil || strings.TrimSpace(srcItem.FileID) == "" {
		return false, ErrOperationFailed
	}
	srcDir, dstDir := path.Dir(cleanSrc), path.Dir(cleanDst)
	srcBase, dstBase := path.Base(cleanSrc), path.Base(cleanDst)

	p.mu.Lock()
	baseURL := p.config.BaseURL
	p.mu.Unlock()

	if srcDir != dstDir {
		toParentID, err := p.ensureFolder(ctx, accessToken, driveID, dstDir)
		if err != nil {
			return false, err
		}
		var moveResp struct {
			Code string `json:"code"`
		}
		payload := map[string]any{
			"drive_id":          driveID,
			"file_id":           srcItem.FileID,
			"to_parent_file_id": toParentID,
			"check_name_mode":   "auto_rename",
		}
		if dstBase != srcBase {
			payload["new_name"] = dstBase
		}
		if err := p.doJSON(ctx, http.MethodPost, baseURL+"/adrive/v1.0/openFile/move", accessToken, payload, &moveResp); err != nil || moveResp.Code != "" {
			return false, ErrOperationFailed
		}
		return true, nil
	}
	if srcBase != dstBase {
		return p.Rename(ctx, storageName, cleanSrc, dstBase, false)
	}
	return true, nil
}

// Copy 在阿里云盘同盘内跨目录复制并按需重命名。
func (p *AlipanProvider) Copy(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	if err := p.require(ctx, storageName); err != nil {
		return false, err
	}
	accessToken, driveID, err := p.ensureAccessToken(ctx)
	if err != nil || driveID == "" {
		return false, ErrOperationFailed
	}
	cleanSrc, err := normalizeVirtualPath(srcPath)
	if err != nil || cleanSrc == "/" {
		return false, ErrInvalidRequest
	}
	cleanDst, err := normalizeVirtualPath(dstPath)
	if err != nil || cleanDst == "/" {
		return false, ErrInvalidRequest
	}
	srcItem, err := p.resolveByPath(ctx, accessToken, driveID, cleanSrc)
	if err != nil || strings.TrimSpace(srcItem.FileID) == "" {
		return false, ErrOperationFailed
	}
	dstDir := path.Dir(cleanDst)
	srcBase, dstBase := path.Base(cleanSrc), path.Base(cleanDst)
	toParentID, err := p.ensureFolder(ctx, accessToken, driveID, dstDir)
	if err != nil {
		return false, err
	}
	p.mu.Lock()
	baseURL := p.config.BaseURL
	p.mu.Unlock()

	var copyResp struct {
		FileID string `json:"file_id"`
		Code   string `json:"code"`
	}
	if err := p.doJSON(ctx, http.MethodPost, baseURL+"/adrive/v1.0/openFile/copy", accessToken, map[string]any{
		"drive_id":          driveID,
		"file_id":           srcItem.FileID,
		"to_drive_id":       driveID,
		"to_parent_file_id": toParentID,
		"auto_rename":       true,
	}, &copyResp); err != nil || copyResp.Code != "" {
		return false, ErrOperationFailed
	}
	if srcBase != dstBase && strings.TrimSpace(copyResp.FileID) != "" {
		var renameResp struct {
			Code string `json:"code"`
		}
		_ = p.doJSON(ctx, http.MethodPost, baseURL+"/adrive/v1.0/openFile/update", accessToken, map[string]any{
			"drive_id":        driveID,
			"file_id":         copyResp.FileID,
			"name":            dstBase,
			"check_name_mode": "refuse",
		}, &renameResp)
	}
	return true, nil
}

// Move 通过 Alist/OpenList `/api/fs/move` 跨目录移动并按需重命名。
func (p *AlistProvider) Move(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	if err := p.require(ctx, storageName); err != nil {
		return false, err
	}
	if err := p.ensureToken(ctx); err != nil {
		return false, err
	}
	remoteSrc := p.remotePath(srcPath)
	remoteDst := p.remotePath(dstPath)
	if remoteSrc == remoteDst {
		return true, nil
	}
	srcDir, dstDir := path.Dir(remoteSrc), path.Dir(remoteDst)
	srcBase, dstBase := path.Base(remoteSrc), path.Base(remoteDst)
	if srcDir != dstDir {
		_ = p.request(ctx, "/api/fs/mkdir", map[string]any{"path": dstDir}, nil)
		if err := p.request(ctx, "/api/fs/move", map[string]any{
			"src_dir": srcDir,
			"dst_dir": dstDir,
			"names":   []string{srcBase},
		}, nil); err != nil {
			return false, err
		}
	}
	if srcBase != dstBase {
		movedPath := path.Join(dstDir, srcBase)
		if err := p.request(ctx, "/api/fs/rename", map[string]any{
			"path": movedPath,
			"name": dstBase,
		}, nil); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Copy 通过 Alist/OpenList `/api/fs/copy` 跨目录复制并按需重命名。
func (p *AlistProvider) Copy(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	if err := p.require(ctx, storageName); err != nil {
		return false, err
	}
	if err := p.ensureToken(ctx); err != nil {
		return false, err
	}
	remoteSrc := p.remotePath(srcPath)
	remoteDst := p.remotePath(dstPath)
	srcDir, dstDir := path.Dir(remoteSrc), path.Dir(remoteDst)
	srcBase, dstBase := path.Base(remoteSrc), path.Base(remoteDst)
	_ = p.request(ctx, "/api/fs/mkdir", map[string]any{"path": dstDir}, nil)
	if err := p.request(ctx, "/api/fs/copy", map[string]any{
		"src_dir": srcDir,
		"dst_dir": dstDir,
		"names":   []string{srcBase},
	}, nil); err != nil {
		return false, err
	}
	if srcBase != dstBase {
		copiedPath := path.Join(dstDir, srcBase)
		if err := p.request(ctx, "/api/fs/rename", map[string]any{
			"path": copiedPath,
			"name": dstBase,
		}, nil); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Move 在 SMB 共享内跨目录移动文件或目录。
func (p *SMBProvider) Move(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	share, cfg, err := p.openShare(ctx, storageName)
	if err != nil {
		return false, err
	}
	defer func() { _ = share.Close() }()

	relSrc, displaySrc, err := resolveSMBRelativePath(cfg.Root, srcPath)
	if err != nil || displaySrc == "/" || relSrc == "." {
		return false, ErrInvalidRequest
	}
	relDst, displayDst, err := resolveSMBRelativePath(cfg.Root, dstPath)
	if err != nil || displayDst == "/" || relDst == "." {
		return false, ErrInvalidRequest
	}
	if relSrc == relDst {
		return true, nil
	}
	if parent := path.Dir(relDst); parent != "." && parent != "/" && parent != "" {
		if err := share.MkdirAll(parent, 0o755); err != nil {
			return false, ErrOperationFailed
		}
	}
	if err := share.Rename(relSrc, relDst); err != nil {
		return false, ErrOperationFailed
	}
	return true, nil
}

// Copy 在 SMB 共享内跨目录复制文件。
func (p *SMBProvider) Copy(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	share, cfg, err := p.openShare(ctx, storageName)
	if err != nil {
		return false, err
	}
	defer func() { _ = share.Close() }()

	relSrc, displaySrc, err := resolveSMBRelativePath(cfg.Root, srcPath)
	if err != nil || displaySrc == "/" || relSrc == "." {
		return false, ErrInvalidRequest
	}
	relDst, displayDst, err := resolveSMBRelativePath(cfg.Root, dstPath)
	if err != nil || displayDst == "/" || relDst == "." {
		return false, ErrInvalidRequest
	}
	if parent := path.Dir(relDst); parent != "." && parent != "/" && parent != "" {
		if err := share.MkdirAll(parent, 0o755); err != nil {
			return false, ErrOperationFailed
		}
	}
	in, err := share.Open(relSrc)
	if err != nil {
		return false, ErrOperationFailed
	}
	defer func() { _ = in.Close() }()
	out, err := share.Create(relDst)
	if err != nil {
		return false, ErrOperationFailed
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return false, ErrOperationFailed
	}
	if err := out.Close(); err != nil {
		return false, ErrOperationFailed
	}
	return true, nil
}

// Move 通过 rclone RC `/operations/movefile` 跨目录移动文件。
func (p *RcloneProvider) Move(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	if err := p.require(ctx, storageName); err != nil {
		return false, err
	}
	srcRemote := strings.Trim(strings.TrimSpace(srcPath), "/")
	dstRemote := strings.Trim(strings.TrimSpace(dstPath), "/")
	if srcRemote == "" || dstRemote == "" {
		return false, ErrInvalidRequest
	}
	if err := p.call(ctx, "/operations/movefile", map[string]any{
		"srcFs":     p.config.FileSystem,
		"srcRemote": srcRemote,
		"dstFs":     p.config.FileSystem,
		"dstRemote": dstRemote,
	}, nil); err != nil {
		return false, err
	}
	return true, nil
}

// Copy 通过 rclone RC `/operations/copyfile` 跨目录复制文件。
func (p *RcloneProvider) Copy(ctx context.Context, storageName, srcPath, dstPath string) (bool, error) {
	if err := p.require(ctx, storageName); err != nil {
		return false, err
	}
	srcRemote := strings.Trim(strings.TrimSpace(srcPath), "/")
	dstRemote := strings.Trim(strings.TrimSpace(dstPath), "/")
	if srcRemote == "" || dstRemote == "" {
		return false, ErrInvalidRequest
	}
	if err := p.call(ctx, "/operations/copyfile", map[string]any{
		"srcFs":     p.config.FileSystem,
		"srcRemote": srcRemote,
		"dstFs":     p.config.FileSystem,
		"dstRemote": dstRemote,
	}, nil); err != nil {
		return false, err
	}
	return true, nil
}

func resolveLocalTransferPath(root, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if target, err := resolvePath(root, trimmed); err == nil {
		return target, nil
	}
	if strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") {
		return resolvePath(root, strings.TrimLeft(trimmed, "/"))
	}
	return "", ErrPathRejected
}

var _ FileTransferer = (*LocalProvider)(nil)
var _ FileTransferer = (*AlipanProvider)(nil)
var _ FileTransferer = (*AlistProvider)(nil)
var _ FileTransferer = (*SMBProvider)(nil)
var _ FileTransferer = (*RcloneProvider)(nil)
