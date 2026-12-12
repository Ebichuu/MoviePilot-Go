package defs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOverridePartialMergeInvalidIsolationAndCustomIDAllocation(t *testing.T) {
	dir := t.TempDir()

	// 1. 同名覆盖只改 urls，其他字段沿用内置 0023-mteam.yaml
	overridePath := filepath.Join(dir, "0023-mteam.yaml")
	if err := os.WriteFile(overridePath, []byte("urls:\n  - https://mirror.m-team.cc/\n"), 0o644); err != nil {
		t.Fatalf("write override: %v", err)
	}

	// 2. 写错一个覆盖/自定义文件，不能影响正常站点加载
	brokenPath := filepath.Join(dir, "broken.yaml")
	if err := os.WriteFile(brokenPath, []byte("name: [\ninvalid"), 0o644); err != nil {
		t.Fatalf("write broken: %v", err)
	}

	// 3. 新增自定义站（未写 id），应自动分配 10001 并写回文件
	customPath := filepath.Join(dir, "myprivatesite.yaml")
	customYAML := "key: myprivatesite\nname: MyPrivate\nschema: NexusPHP\nurls:\n  - https://myprivate.example.org/\n"
	if err := os.WriteFile(customPath, []byte(customYAML), 0o644); err != nil {
		t.Fatalf("write custom: %v", err)
	}

	cat, err := Load(dir, nil)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	mteam, ok := cat.ByID(23)
	if !ok {
		t.Fatal("expected mteam (23) loaded")
	}
	if !mteam.Overridden || mteam.PrimaryURL() != "https://mirror.m-team.cc/" {
		t.Fatalf("override not applied: %+v", mteam)
	}
	if mteam.Schema != "mTorrent" {
		t.Fatalf("expected non-overridden schema preserved, got %q", mteam.Schema)
	}

	if len(cat.Invalid()) == 0 {
		t.Fatal("expected broken.yaml recorded in Invalid()")
	}

	customDef, ok := cat.ByID(CustomSiteIDStart)
	if !ok || customDef.Key != "myprivatesite" || !customDef.CustomAdded {
		t.Fatalf("expected custom site assigned ID %d, got ok=%v def=%+v", CustomSiteIDStart, ok, customDef)
	}
	written, err := os.ReadFile(customPath)
	if err != nil || !strings.Contains(string(written), "id: 10001") {
		t.Fatalf("expected assigned id 10001 written back to file, got:\n%s", string(written))
	}
}
