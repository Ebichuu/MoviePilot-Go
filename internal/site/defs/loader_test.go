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

type stubValidator struct {
	schemas  map[string]bool
	handlers map[string]bool
}

func (v stubValidator) HasSchema(name string) bool {
	return v.schemas[strings.ToLower(strings.TrimSpace(name))]
}

func (v stubValidator) HasCustomHandler(name string, _ int) bool {
	return v.handlers[strings.ToLower(strings.TrimSpace(name))]
}

func (v stubValidator) SchemaNames() []string {
	return []string{"generic", "mtorrent", "nexusphp", "rss"}
}

func TestLoadWithValidatorRejectsUnknownSchemaAndCustomHandler(t *testing.T) {
	dir := t.TempDir()

	// 1. 未知 schema（如 GenericRSS）应在加载期被拦截进 Invalid()，不注册且不写回 id
	badSchemaPath := filepath.Join(dir, "bad_schema.yaml")
	badSchemaYAML := "key: bad_schema\nname: BadSchema\nschema: GenericRSS\nurls:\n  - https://bad-schema.example.org/\n"
	if err := os.WriteFile(badSchemaPath, []byte(badSchemaYAML), 0o644); err != nil {
		t.Fatalf("write bad_schema: %v", err)
	}

	// 2. 未知 custom_handler 也应在加载期被拦截
	badHandlerPath := filepath.Join(dir, "bad_handler.yaml")
	badHandlerYAML := "key: bad_handler\nname: BadHandler\nschema: NexusPHP\ncustom_handler: nonexistent_drv\nurls:\n  - https://bad-handler.example.org/\n"
	if err := os.WriteFile(badHandlerPath, []byte(badHandlerYAML), 0o644); err != nil {
		t.Fatalf("write bad_handler: %v", err)
	}

	// 3. 合法自定义站应正常加载
	goodPath := filepath.Join(dir, "good_rss.yaml")
	goodYAML := "key: good_rss\nname: GoodRSS\nschema: rss\nurls:\n  - https://good-rss.example.org/\n"
	if err := os.WriteFile(goodPath, []byte(goodYAML), 0o644); err != nil {
		t.Fatalf("write good_rss: %v", err)
	}

	validator := stubValidator{
		schemas:  map[string]bool{"nexusphp": true, "mtorrent": true, "rss": true, "generic": true, "unit3d": true, "gazelle": true, "gazellejsonapi": true, "torznab": true, "avistaznetwork": true, "luminance": true, "tbsource": true, "rartracker": true, "tcg": true, "fluxtorrent": true, "discuzx": true, "filelist": true, "iptorrents": true, "mikan": true, "rousipro": true, "yemapt": true, "sunnypt": true, "tnode": true, "torrentleech": true, "smallhorse": true, "abstractbittorrentsite": true, "abstractprivatesite": true, "html": true},
		handlers: map[string]bool{"mteam": true},
	}

	cat, err := LoadWithValidator(dir, nil, validator)
	if err != nil {
		t.Fatalf("LoadWithValidator failed: %v", err)
	}

	if _, ok := cat.ByKey("bad_schema"); ok {
		t.Fatal("unknown schema site must not be registered")
	}
	if _, ok := cat.ByKey("bad_handler"); ok {
		t.Fatal("unknown custom_handler site must not be registered")
	}
	if _, ok := cat.ByKey("good_rss"); !ok {
		t.Fatal("valid rss custom site should be registered")
	}

	rawBad, err := os.ReadFile(badSchemaPath)
	if err != nil {
		t.Fatalf("read bad_schema: %v", err)
	}
	if strings.Contains(string(rawBad), "id:") {
		t.Fatalf("invalid custom file must not be mutated with auto-assigned id:\n%s", string(rawBad))
	}

	var sawBadSchema, sawBadHandler bool
	for _, inv := range cat.Invalid() {
		if inv.FileName == "bad_schema.yaml" && strings.Contains(inv.Error, "GenericRSS") && strings.Contains(inv.Error, "rss") {
			sawBadSchema = true
		}
		if inv.FileName == "bad_handler.yaml" && strings.Contains(inv.Error, "nonexistent_drv") {
			sawBadHandler = true
		}
	}
	if !sawBadSchema {
		t.Fatalf("expected bad_schema.yaml in Invalid() with schema hint, got %+v", cat.Invalid())
	}
	if !sawBadHandler {
		t.Fatalf("expected bad_handler.yaml in Invalid(), got %+v", cat.Invalid())
	}
}

func TestLoadRejectsDuplicateHostConflicts(t *testing.T) {
	dir := t.TempDir()

	// 1. 自定义站点与内置站点（0023-mteam.yaml -> kp.m-team.cc）域名冲突
	conflictBuiltin := filepath.Join(dir, "conflict_mteam.yaml")
	if err := os.WriteFile(conflictBuiltin, []byte("key: conflict_mteam\nname: ConflictMTeam\nschema: NexusPHP\nurls:\n  - https://kp.m-team.cc/\n"), 0o644); err != nil {
		t.Fatalf("write conflict_mteam: %v", err)
	}

	// 2. 两个自定义站点争夺同一个域名（含 www 变体），先加载者胜出，后者进入 Invalid()
	firstCustom := filepath.Join(dir, "a_first_custom.yaml")
	if err := os.WriteFile(firstCustom, []byte("key: first_custom\nname: FirstCustom\nschema: rss\nurls:\n  - https://shared-host.example.org/\n"), 0o644); err != nil {
		t.Fatalf("write first_custom: %v", err)
	}
	secondCustom := filepath.Join(dir, "b_second_custom.yaml")
	if err := os.WriteFile(secondCustom, []byte("key: second_custom\nname: SecondCustom\nschema: rss\nurls:\n  - https://www.shared-host.example.org/\n"), 0o644); err != nil {
		t.Fatalf("write second_custom: %v", err)
	}

	// 3. 覆盖内置站点时把域名改成另一个内置站（0005-springsunday.net），应被拒绝且保留原内置定义
	badOverride := filepath.Join(dir, "0023-mteam.yaml")
	if err := os.WriteFile(badOverride, []byte("urls:\n  - https://springsunday.net/\n"), 0o644); err != nil {
		t.Fatalf("write bad override: %v", err)
	}

	cat, err := Load(dir, nil)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if _, ok := cat.ByKey("conflict_mteam"); ok {
		t.Fatal("custom site conflicting with builtin host must not be loaded")
	}
	if def, ok := cat.ByDomain("shared-host.example.org"); !ok || def.Key != "first_custom" {
		t.Fatalf("expected first_custom to own shared-host.example.org, got ok=%v def=%+v", ok, def)
	}
	if _, ok := cat.ByKey("second_custom"); ok {
		t.Fatal("second custom site conflicting with first_custom host must not be loaded")
	}
	mteam, ok := cat.ByID(23)
	if !ok || mteam.Overridden || mteam.PrimaryURL() != "https://kp.m-team.cc/" {
		t.Fatalf("conflicting override must leave builtin mteam intact, got %+v", mteam)
	}

	var sawBuiltinConflict, sawCustomConflict, sawOverrideConflict bool
	for _, inv := range cat.Invalid() {
		switch inv.FileName {
		case "conflict_mteam.yaml":
			if strings.Contains(inv.Error, "kp.m-team.cc") {
				sawBuiltinConflict = true
			}
		case "b_second_custom.yaml":
			if strings.Contains(inv.Error, "shared-host.example.org") {
				sawCustomConflict = true
			}
		case "0023-mteam.yaml":
			if strings.Contains(inv.Error, "springsunday.net") {
				sawOverrideConflict = true
			}
		}
	}
	if !sawBuiltinConflict || !sawCustomConflict || !sawOverrideConflict {
		t.Fatalf("missing expected conflict errors in Invalid(): %+v", cat.Invalid())
	}
}
