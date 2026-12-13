package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	alipanUploadChunkSize = 10 << 20  // 10 MiB per part
	u115PreHashSize       = 128 << 10 // 115 Open API preid 为前 128 KiB 的 SHA1（对齐 V2 u115.py）
)

// FileWriter 是可选能力：将文件内容流式写入/上传到指定存储路径（用于跨存储整理）。
type FileWriter interface {
	Write(ctx context.Context, storageName, path string, reader io.Reader, size int64) error
}

// Write 将内容流原子写入受限本地根目录内的目标路径（自动创建父目录）。
func (p *LocalProvider) Write(ctx context.Context, storageName, requested string, reader io.Reader, _ int64) error {
	if reader == nil {
		return ErrInvalidRequest
	}
	root, err := p.root(storageName)
	if err != nil {
		return err
	}
	if ctx == nil {
		return ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	requested = strings.TrimSpace(requested)
	if strings.HasPrefix(requested, "/") && !strings.HasPrefix(requested, "//") {
		requested = strings.TrimLeft(requested, "/")
	}
	if requested == "" {
		return ErrInvalidRequest
	}
	target, err := resolvePath(root, requested)
	if err != nil {
		return err
	}
	if target == root {
		return ErrPathRejected
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return ErrOperationFailed
	}
	tmp, err := os.CreateTemp(parent, ".mp-upload-*.tmp")
	if err != nil {
		return ErrOperationFailed
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, reader); err != nil {
		_ = tmp.Close()
		return ErrOperationFailed
	}
	if err := tmp.Close(); err != nil {
		return ErrOperationFailed
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return ErrOperationFailed
	}
	cleanup = false
	return nil
}

// Write 将内容流上传至 SMB 共享路径（自动创建缺失父目录）。
func (p *SMBProvider) Write(ctx context.Context, storageName, requested string, reader io.Reader, _ int64) error {
	if reader == nil {
		return ErrInvalidRequest
	}
	share, cfg, err := p.openShare(ctx, storageName)
	if err != nil {
		return err
	}
	defer func() { _ = share.Close() }()

	rel, displayPath, err := resolveSMBRelativePath(cfg.Root, requested)
	if err != nil {
		return err
	}
	if displayPath == "/" || rel == "." {
		return ErrInvalidRequest
	}
	if parent := path.Dir(rel); parent != "." && parent != "/" && parent != "" {
		if err := share.MkdirAll(parent, 0o755); err != nil {
			return ErrOperationFailed
		}
	}
	file, err := share.Create(rel)
	if err != nil {
		return ErrOperationFailed
	}
	if _, err := io.Copy(file, reader); err != nil {
		_ = file.Close()
		return ErrOperationFailed
	}
	if err := file.Close(); err != nil {
		return ErrOperationFailed
	}
	return nil
}

// Open 通过 Alist `/api/fs/get` 获取直链并打开只读流。
func (p *AlistProvider) Open(ctx context.Context, storageName, requested string) (io.ReadCloser, string, error) {
	if err := p.require(ctx, storageName); err != nil {
		return nil, "", err
	}
	if err := p.ensureToken(ctx); err != nil {
		return nil, "", err
	}
	var info struct {
		Name   string `json:"name"`
		IsDir  bool   `json:"is_dir"`
		RawURL string `json:"raw_url"`
	}
	if err := p.request(ctx, "/api/fs/get", map[string]any{
		"path": p.remotePath(requested), "password": "",
	}, &info); err != nil {
		return nil, "", err
	}
	if info.IsDir || strings.TrimSpace(info.RawURL) == "" {
		return nil, "", ErrOperationFailed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(info.RawURL), nil)
	if err != nil {
		return nil, "", ErrOperationFailed
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, "", ErrOperationFailed
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, "", ErrOperationFailed
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = mime.TypeByExtension(strings.ToLower(path.Ext(info.Name)))
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	return resp.Body, ct, nil
}

// Write 通过 Alist `/api/fs/put` 流式上传文件到远端存储。
func (p *AlistProvider) Write(ctx context.Context, storageName, requested string, reader io.Reader, size int64) error {
	if reader == nil {
		return ErrInvalidRequest
	}
	if err := p.require(ctx, storageName); err != nil {
		return err
	}
	if err := p.ensureToken(ctx); err != nil {
		return err
	}
	remote := p.remotePath(requested)
	if remote == "/" {
		return ErrInvalidRequest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, p.config.URL+"/api/fs/put", reader)
	if err != nil {
		return ErrInvalidRequest
	}
	req.Header.Set("File-Path", url.PathEscape(remote))
	req.Header.Set("Content-Type", "application/octet-stream")
	if size >= 0 {
		req.ContentLength = size
	}
	if token := p.loadToken(); token != "" {
		req.Header.Set("Authorization", token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return ErrOperationFailed
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, alistMaxBody))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ErrOperationFailed
	}
	var env alistResponse
	if json.Unmarshal(raw, &env) == nil && env.Code != 0 && env.Code != 200 {
		return ErrOperationFailed
	}
	return nil
}

// ensureFolder 逐级解析或创建阿里云盘目标目录并返回目录 file_id。
func (p *AlipanProvider) ensureFolder(ctx context.Context, accessToken, driveID, dirPath string) (string, error) {
	if dirPath == "/" || dirPath == "." || dirPath == "" {
		return "root", nil
	}
	if existing, err := p.resolveByPath(ctx, accessToken, driveID, dirPath); err == nil && existing.FileID != "" {
		return existing.FileID, nil
	}
	p.mu.Lock()
	baseURL := p.config.BaseURL
	p.mu.Unlock()

	parentID := "root"
	current := ""
	for _, seg := range strings.Split(strings.Trim(dirPath, "/"), "/") {
		if seg == "" {
			continue
		}
		current += "/" + seg
		if existing, err := p.resolveByPath(ctx, accessToken, driveID, current); err == nil && existing.FileID != "" {
			parentID = existing.FileID
			continue
		}
		var created struct {
			FileID  string `json:"file_id"`
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := p.doJSON(ctx, http.MethodPost, baseURL+"/adrive/v1.0/openFile/create", accessToken, map[string]any{
			"drive_id":       driveID,
			"parent_file_id": parentID,
			"name":           seg,
			"type":           "folder",
		}, &created); err != nil || created.Code != "" || created.FileID == "" {
			return "", ErrOperationFailed
		}
		parentID = created.FileID
	}
	return parentID, nil
}

// Write 通过阿里云盘 Open API 分片上传文件（支持自动建目录与秒传响应）。
func (p *AlipanProvider) Write(ctx context.Context, storageName, requested string, reader io.Reader, _ int64) error {
	if reader == nil {
		return ErrInvalidRequest
	}
	if err := p.require(ctx, storageName); err != nil {
		return err
	}
	accessToken, driveID, err := p.ensureAccessToken(ctx)
	if err != nil || driveID == "" {
		return ErrOperationFailed
	}
	cleanPath, err := normalizeVirtualPath(requested)
	if err != nil {
		return err
	}
	if cleanPath == "/" {
		return ErrInvalidRequest
	}
	parentID, err := p.ensureFolder(ctx, accessToken, driveID, path.Dir(cleanPath))
	if err != nil {
		return err
	}

	// 将流落入临时文件以计算精确大小、前 1KB SHA1 并支持可靠分片上传。
	tmpFile, totalSize, preHash, err := spoolForUpload(reader, 1024)
	if err != nil {
		return ErrOperationFailed
	}
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpFile.Name())
	}()

	numParts := int((totalSize + alipanUploadChunkSize - 1) / alipanUploadChunkSize)
	if numParts == 0 {
		numParts = 1
	}
	partSpecs := make([]map[string]int, numParts)
	for i := 0; i < numParts; i++ {
		partSpecs[i] = map[string]int{"part_number": i + 1}
	}

	p.mu.Lock()
	baseURL := p.config.BaseURL
	p.mu.Unlock()

	var createResp struct {
		FileID       string `json:"file_id"`
		UploadID     string `json:"upload_id"`
		RapidUpload  bool   `json:"rapid_upload"`
		Exist        bool   `json:"exist"`
		PartInfoList []struct {
			PartNumber int    `json:"part_number"`
			UploadURL  string `json:"upload_url"`
		} `json:"part_info_list"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := p.doJSON(ctx, http.MethodPost, baseURL+"/adrive/v1.0/openFile/create", accessToken, map[string]any{
		"drive_id":        driveID,
		"parent_file_id":  parentID,
		"name":            path.Base(cleanPath),
		"type":            "file",
		"check_name_mode": "auto_rename",
		"size":            totalSize,
		"pre_hash":        preHash,
		"part_info_list":  partSpecs,
	}, &createResp); err != nil || createResp.Code != "" {
		return ErrOperationFailed
	}
	if createResp.RapidUpload || createResp.Exist {
		return nil
	}
	if createResp.FileID == "" || createResp.UploadID == "" {
		return ErrOperationFailed
	}

	for _, part := range createResp.PartInfoList {
		if err := ctx.Err(); err != nil {
			return err
		}
		offset := int64(part.PartNumber-1) * alipanUploadChunkSize
		remaining := totalSize - offset
		if remaining < 0 {
			remaining = 0
		}
		chunkLen := remaining
		if chunkLen > alipanUploadChunkSize {
			chunkLen = alipanUploadChunkSize
		}
		chunk := make([]byte, chunkLen)
		if chunkLen > 0 {
			if _, err := tmpFile.ReadAt(chunk, offset); err != nil && err != io.EOF {
				return ErrOperationFailed
			}
		}
		putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, part.UploadURL, bytes.NewReader(chunk))
		if err != nil {
			return ErrOperationFailed
		}
		putReq.ContentLength = int64(len(chunk))
		putResp, err := p.client.Do(putReq)
		if err != nil {
			return ErrOperationFailed
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(putResp.Body, 4096))
		_ = putResp.Body.Close()
		if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
			return ErrOperationFailed
		}
	}

	var completeResp struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := p.doJSON(ctx, http.MethodPost, baseURL+"/adrive/v1.0/openFile/complete", accessToken, map[string]any{
		"drive_id":  driveID,
		"file_id":   createResp.FileID,
		"upload_id": createResp.UploadID,
	}, &completeResp); err != nil || completeResp.Code != "" {
		return ErrOperationFailed
	}
	return nil
}

// ensureFolder 逐级解析或创建 115 网盘目标目录并返回目录 cid。
func (p *U115Provider) ensureFolder(ctx context.Context, accessToken, dirPath string) (string, error) {
	if dirPath == "/" || dirPath == "." || dirPath == "" {
		return "0", nil
	}
	if existing, err := p.resolveByPath(ctx, accessToken, dirPath); err == nil {
		if cid := jsonRawToString(existing.FileID); cid != "" {
			return cid, nil
		}
	}
	p.mu.Lock()
	baseURL := p.config.BaseURL
	p.mu.Unlock()

	parentID := "0"
	current := ""
	for _, seg := range strings.Split(strings.Trim(dirPath, "/"), "/") {
		if seg == "" {
			continue
		}
		current += "/" + seg
		if existing, err := p.resolveByPath(ctx, accessToken, current); err == nil {
			if cid := jsonRawToString(existing.FileID); cid != "" {
				parentID = cid
				continue
			}
		}
		form := url.Values{}
		form.Set("pid", parentID)
		form.Set("file_name", seg)
		var resp struct {
			State bool `json:"state"`
			Code  int  `json:"code"`
			Data  struct {
				FileID json.RawMessage `json:"file_id"`
			} `json:"data"`
		}
		if err := p.doForm(ctx, http.MethodPost, baseURL+"/open/folder/add", accessToken, form, &resp); err != nil {
			return "", ErrOperationFailed
		}
		if cid := jsonRawToString(resp.Data.FileID); cid != "" {
			parentID = cid
			continue
		}
		if existing, err := p.resolveByPath(ctx, accessToken, current); err == nil {
			if cid := jsonRawToString(existing.FileID); cid != "" {
				parentID = cid
				continue
			}
		}
		return "", ErrOperationFailed
	}
	return parentID, nil
}

type u115UploadInitData struct {
	Status    int    `json:"status"`
	PickCode  string `json:"pick_code"`
	SignKey   string `json:"sign_key"`
	SignCheck string `json:"sign_check"`
	Bucket    string `json:"bucket"`
	Object    string `json:"object"`
	UploadURL string `json:"upload_url"`
	Callback  struct {
		Callback    string `json:"callback"`
		CallbackVar string `json:"callback_var"`
	} `json:"callback"`
}

// Write 复刻 V2 115 Open API 上传全流程：
// 1. `/open/upload/init`（前 128KiB + 全量大写 SHA1）
// 2. status==7 二次区间校验（sign_check -> sign_val 重试 init）
// 3. status==2 秒传直接成功
// 4. status==1 走直传 URL 或 `/open/upload/get_token` 阿里云 OSS STS 签名 PUT（含 callback）。
func (p *U115Provider) Write(ctx context.Context, storageName, requested string, reader io.Reader, _ int64) error {
	if reader == nil {
		return ErrInvalidRequest
	}
	if err := p.require(ctx, storageName); err != nil {
		return err
	}
	accessToken, err := p.ensureAccessToken(ctx)
	if err != nil {
		return ErrOperationFailed
	}
	cleanPath, err := normalizeVirtualPath(requested)
	if err != nil {
		return err
	}
	if cleanPath == "/" {
		return ErrInvalidRequest
	}
	targetCID, err := p.ensureFolder(ctx, accessToken, path.Dir(cleanPath))
	if err != nil {
		return err
	}

	tmpFile, totalSize, preSHA1, fullSHA1, err := spoolForU115Upload(reader)
	if err != nil {
		return ErrOperationFailed
	}
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpFile.Name())
	}()

	p.mu.Lock()
	baseURL := p.config.BaseURL
	p.mu.Unlock()

	callInit := func(signKey, signVal string) (u115UploadInitData, error) {
		form := url.Values{}
		form.Set("file_name", path.Base(cleanPath))
		form.Set("file_size", strconv.FormatInt(totalSize, 10))
		form.Set("target", "U_1_"+targetCID)
		form.Set("fileid", strings.ToUpper(fullSHA1))
		form.Set("preid", strings.ToUpper(preSHA1))
		if signKey != "" && signVal != "" {
			form.Set("sign_key", signKey)
			form.Set("sign_val", strings.ToUpper(signVal))
		}
		var resp struct {
			State bool               `json:"state"`
			Code  int                `json:"code"`
			Data  u115UploadInitData `json:"data"`
		}
		if err := p.doForm(ctx, http.MethodPost, baseURL+"/open/upload/init", accessToken, form, &resp); err != nil {
			return u115UploadInitData{}, ErrOperationFailed
		}
		if !resp.State && resp.Code != 0 {
			return u115UploadInitData{}, ErrOperationFailed
		}
		return resp.Data, nil
	}

	initData, err := callInit("", "")
	if err != nil {
		return err
	}
	// status == 7 表示 115 要求对指定字节区间 [start, end] 做二次 SHA1 校验。
	if initData.Status == 7 && strings.TrimSpace(initData.SignKey) != "" && strings.TrimSpace(initData.SignCheck) != "" {
		signVal, rangeErr := computeFileRangeSHA1(tmpFile, initData.SignCheck)
		if rangeErr != nil {
			return ErrOperationFailed
		}
		initData, err = callInit(initData.SignKey, signVal)
		if err != nil {
			return err
		}
	}
	// status == 2 表示 115 秒传直接命中完成。
	if initData.Status == 2 {
		return nil
	}
	// 兼容直接返回 upload_url 的网关/mock。
	if strings.TrimSpace(initData.UploadURL) != "" {
		putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimSpace(initData.UploadURL), io.NewSectionReader(tmpFile, 0, totalSize))
		if err != nil {
			return ErrOperationFailed
		}
		putReq.ContentLength = totalSize
		putReq.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(io.NewSectionReader(tmpFile, 0, totalSize)), nil
		}
		putResp, err := p.client.Do(putReq)
		if err != nil {
			return ErrOperationFailed
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(putResp.Body, 4096))
		_ = putResp.Body.Close()
		if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
			return ErrOperationFailed
		}
		return nil
	}
	// 真实 115 Open API 非秒传流程：获取 OSS STS 凭证并执行带 callback 的签名 PUT。
	if strings.TrimSpace(initData.Bucket) != "" && strings.TrimSpace(initData.Object) != "" {
		return p.uploadToOSS(ctx, baseURL, accessToken, tmpFile, totalSize, initData)
	}
	return ErrOperationFailed
}

func computeFileRangeSHA1(f *os.File, signCheck string) (string, error) {
	parts := strings.Split(strings.TrimSpace(signCheck), "-")
	if len(parts) != 2 {
		return "", ErrOperationFailed
	}
	start, err1 := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	end, err2 := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err1 != nil || err2 != nil || start < 0 || end < start {
		return "", ErrOperationFailed
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	h := sha1.New()
	if _, err := io.CopyN(h, f, end-start+1); err != nil && err != io.EOF {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}

const u115MaxSTSTokenRetries = 5

func (p *U115Provider) uploadToOSS(
	ctx context.Context,
	baseURL, accessToken string,
	tmpFile *os.File,
	totalSize int64,
	initData u115UploadInitData,
) error {
	for attempt := 0; attempt <= u115MaxSTSTokenRetries; attempt++ {
		var tokenResp struct {
			State bool `json:"state"`
			Code  int  `json:"code"`
			Data  struct {
				Endpoint        string `json:"endpoint"`
				AccessKeyID     string `json:"AccessKeyId"`
				AccessKeySecret string `json:"AccessKeySecret"`
				SecurityToken   string `json:"SecurityToken"`
			} `json:"data"`
		}
		if err := p.doForm(ctx, http.MethodGet, baseURL+"/open/upload/get_token", accessToken, nil, &tokenResp); err != nil {
			return ErrOperationFailed
		}
		if (!tokenResp.State && tokenResp.Code != 0) ||
			strings.TrimSpace(tokenResp.Data.Endpoint) == "" ||
			strings.TrimSpace(tokenResp.Data.AccessKeyID) == "" ||
			strings.TrimSpace(tokenResp.Data.AccessKeySecret) == "" {
			return ErrOperationFailed
		}

		rawEndpoint := strings.TrimSpace(tokenResp.Data.Endpoint)
		bucket := strings.TrimSpace(initData.Bucket)
		object := strings.TrimLeft(strings.TrimSpace(initData.Object), "/")
		var targetURL string
		if strings.HasPrefix(strings.ToLower(rawEndpoint), "http://") {
			targetURL = fmt.Sprintf("%s/%s", strings.TrimRight(rawEndpoint, "/"), object)
		} else {
			host := strings.TrimRight(strings.TrimPrefix(rawEndpoint, "https://"), "/")
			targetURL = fmt.Sprintf("https://%s.%s/%s", bucket, host, object)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, io.NewSectionReader(tmpFile, 0, totalSize))
		if err != nil {
			return ErrOperationFailed
		}
		req.ContentLength = totalSize
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(io.NewSectionReader(tmpFile, 0, totalSize)), nil
		}
		contentType := "application/octet-stream"
		dateStr := time.Now().UTC().Format(http.TimeFormat)
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Date", dateStr)

		ossHeaders := map[string]string{}
		if st := strings.TrimSpace(tokenResp.Data.SecurityToken); st != "" {
			req.Header.Set("x-oss-security-token", st)
			ossHeaders["x-oss-security-token"] = st
		}
		if cb := strings.TrimSpace(initData.Callback.Callback); cb != "" {
			encodedCB := base64.StdEncoding.EncodeToString([]byte(cb))
			req.Header.Set("x-oss-callback", encodedCB)
			ossHeaders["x-oss-callback"] = encodedCB
		}
		if cbVar := strings.TrimSpace(initData.Callback.CallbackVar); cbVar != "" {
			encodedVar := base64.StdEncoding.EncodeToString([]byte(cbVar))
			req.Header.Set("x-oss-callback-var", encodedVar)
			ossHeaders["x-oss-callback-var"] = encodedVar
		}

		// 阿里云 OSS V1 HMAC-SHA1 签名。
		keys := make([]string, 0, len(ossHeaders))
		for k := range ossHeaders {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var canonHeaders strings.Builder
		for _, k := range keys {
			canonHeaders.WriteString(k)
			canonHeaders.WriteByte(':')
			canonHeaders.WriteString(ossHeaders[k])
			canonHeaders.WriteByte('\n')
		}
		stringToSign := fmt.Sprintf("PUT\n\n%s\n%s\n%s/%s/%s",
			contentType, dateStr, canonHeaders.String(), bucket, object)
		mac := hmac.New(sha1.New, []byte(strings.TrimSpace(tokenResp.Data.AccessKeySecret)))
		_, _ = mac.Write([]byte(stringToSign))
		signature := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		req.Header.Set("Authorization", fmt.Sprintf("OSS %s:%s", strings.TrimSpace(tokenResp.Data.AccessKeyID), signature))

		resp, err := p.client.Do(req)
		if err != nil {
			return ErrOperationFailed
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		if resp.StatusCode == http.StatusForbidden &&
			strings.Contains(string(respBody), "SecurityTokenExpired") &&
			attempt < u115MaxSTSTokenRetries {
			slog.Default().Warn("115 网盘上传凭证过期（SecurityTokenExpired），刷新凭证后重试",
				"attempt", attempt+1,
				"object", object,
			)
			continue
		}
		return ErrOperationFailed
	}
	return ErrOperationFailed
}

func spoolForUpload(reader io.Reader, preBytes int64) (*os.File, int64, string, error) {
	tmp, err := os.CreateTemp("", "mp-alipan-upload-*")
	if err != nil {
		return nil, 0, "", err
	}
	preHasher := sha1.New()
	var total int64
	buf := make([]byte, 32*1024)
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if total < preBytes {
				remain := preBytes - total
				take := int64(n)
				if take > remain {
					take = remain
				}
				_, _ = preHasher.Write(buf[:take])
			}
			if _, wErr := tmp.Write(buf[:n]); wErr != nil {
				_ = tmp.Close()
				_ = os.Remove(tmp.Name())
				return nil, 0, "", wErr
			}
			total += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
			return nil, 0, "", readErr
		}
	}
	return tmp, total, hex.EncodeToString(preHasher.Sum(nil)), nil
}

func spoolForU115Upload(reader io.Reader) (*os.File, int64, string, string, error) {
	tmp, err := os.CreateTemp("", "mp-u115-upload-*")
	if err != nil {
		return nil, 0, "", "", err
	}
	preHasher := sha1.New()
	fullHasher := sha1.New()
	var total int64
	buf := make([]byte, 32*1024)
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			_, _ = fullHasher.Write(buf[:n])
			if total < u115PreHashSize {
				remain := u115PreHashSize - total
				take := int64(n)
				if take > remain {
					take = remain
				}
				_, _ = preHasher.Write(buf[:take])
			}
			if _, wErr := tmp.Write(buf[:n]); wErr != nil {
				_ = tmp.Close()
				_ = os.Remove(tmp.Name())
				return nil, 0, "", "", wErr
			}
			total += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
			return nil, 0, "", "", readErr
		}
	}
	return tmp, total, hex.EncodeToString(preHasher.Sum(nil)), hex.EncodeToString(fullHasher.Sum(nil)), nil
}

var _ FileWriter = (*LocalProvider)(nil)
var _ FileWriter = (*SMBProvider)(nil)
var _ FileOpener = (*AlistProvider)(nil)
var _ FileWriter = (*AlistProvider)(nil)
var _ FileWriter = (*AlipanProvider)(nil)
var _ FileWriter = (*U115Provider)(nil)
