package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/config"
	"github.com/moviepilot-go/moviepilot-go/internal/storage"
)

func TestManualTransferLegacyDirectoryTargetAppendsInferredVideoExtension(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dlDir := filepath.Join(root, "downloads")
	libDir := filepath.Join(root, "media", "电影")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srcFile := filepath.Join(dlDir, "Extensionless.Test.2010.1080p")
	mkvHeader := []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a'}
	if err := os.WriteFile(srcFile, mkvHeader, 0o600); err != nil {
		t.Fatal(err)
	}

	deps := Dependencies{
		Config:  config.Config{StorageLocalPath: root},
		Storage: storage.NewLocalProvider(map[string]string{"local": root}),
	}
	body, _ := json.Marshal(map[string]any{
		"storage":        "local",
		"target_storage": "local",
		"source_path":    srcFile,
		"target_path":    libDir,
		"transfer_type":  "copy",
	})
	rec := httptest.NewRecorder()
	deps.manualTransfer(rec, httptest.NewRequest(http.MethodPost, "/api/v1/transfer/manual", strings.NewReader(string(body))))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v; body=%s", err, rec.Body.String())
	}
	if !resp.Success {
		t.Fatalf("manualTransfer failed: %+v", resp)
	}
	wantTarget := filepath.Join(libDir, "Extensionless.Test.2010.1080p.mkv")
	if _, err := os.Stat(wantTarget); err != nil {
		t.Fatalf("expected inferred .mkv target %q to exist: %v (resp=%+v)", wantTarget, err, resp)
	}
}
