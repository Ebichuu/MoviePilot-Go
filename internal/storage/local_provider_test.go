package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// resolvePath 对齐 V2 LocalStorage 路径语义：不做根目录沙箱拦截。
func TestResolvePathMatchesV2Semantics(t *testing.T) {
	root := filepath.FromSlash("/srv/media")

	if got, err := resolvePath(root, ""); err != nil || got != root {
		t.Fatalf("空路径应返回根目录: %q %v", got, err)
	}
	if got, err := resolvePath(root, "电影/2026"); err != nil || got != filepath.Join(root, "电影", "2026") {
		t.Fatalf("相对路径应落在根目录下: %q %v", got, err)
	}
	if got, err := resolvePath(root, "./电影/../音乐"); err != nil || got != filepath.Join(root, "音乐") {
		t.Fatalf("合法的 . / .. 组合应被清理: %q %v", got, err)
	}
	if got, err := resolvePath(root, "../outside"); err != nil || got != filepath.Join(root, "..", "outside") {
		t.Fatalf("../ 路径应按相对路径解析: %q %v", got, err)
	}

	absRoot := t.TempDir()
	if got, err := resolvePath(absRoot, filepath.Join(absRoot, "电影", "2026")); err != nil || got != filepath.Join(absRoot, "电影", "2026") {
		t.Fatalf("根目录内的完整路径应被允许: %q %v", got, err)
	}
	outsideAbs := filepath.Join(absRoot, "..", "outside")
	if got, err := resolvePath(absRoot, outsideAbs); err != nil || got != filepath.Clean(outsideAbs) {
		t.Fatalf("根目录外的完整路径应按原样解析: %q %v", got, err)
	}

	if runtime.GOOS == "windows" {
		if got, err := resolvePath(root, "/C:/Windows/win.ini"); err != nil || got != filepath.Clean(`C:\Windows\win.ini`) {
			t.Fatalf("Windows /C:/ 前缀路径解析错误: %q %v", got, err)
		}
	} else {
		if got, err := resolvePath(root, "/etc/passwd"); err != nil || got != "/etc/passwd" {
			t.Fatalf("绝对路径解析错误: %q %v", got, err)
		}
	}
}

func TestLocalProviderRegisterAndRoot(t *testing.T) {
	dir := t.TempDir()
	provider := NewLocalProvider(map[string]string{"local": dir})

	root, err := provider.root("local")
	if err != nil {
		t.Fatalf("已注册的存储应可取根目录: %v", err)
	}
	if root != filepath.Clean(dir) {
		t.Fatalf("根目录 = %q，期望 %q", root, filepath.Clean(dir))
	}
	if _, err := provider.root("  local  "); err != nil {
		t.Fatalf("存储名应去空格: %v", err)
	}
	if _, err := provider.root("nope"); !errors.Is(err, ErrUnsupportedStorage) {
		t.Fatalf("未注册的存储应返回 ErrUnsupportedStorage，实际 %v", err)
	}

	// 空名/空目录的注册应被忽略而不是清空已有映射。
	provider.Register("", dir)
	provider.Register("local", "   ")
	if _, err := provider.root("local"); err != nil {
		t.Fatalf("空参数注册不应破坏已有映射: %v", err)
	}

	var nilProvider *LocalProvider
	if _, err := nilProvider.root("local"); !errors.Is(err, ErrUnsupportedStorage) {
		t.Fatalf("nil 提供者应返回 ErrUnsupportedStorage，实际 %v", err)
	}
	if _, err := nilProvider.List(context.Background(), "local", "", "", ""); !errors.Is(err, ErrUnsupportedStorage) {
		t.Fatalf("nil 提供者的 List 不应 panic，应返回 ErrUnsupportedStorage，实际 %v", err)
	}
}

func seedStorageTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "电影"), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	files := map[string]string{
		"b.mkv":       "b",
		"a.txt":       "a",
		"电影/c.nfo":    "c",
		"电影/第10集.mkv": "d",
		"电影/第2集.mkv":  "e",
	}
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("写入 %s 失败: %v", name, err)
		}
	}
	// 固定 mtime，避免「按时间排序」受写入顺序抖动影响。
	old := time.Now().Add(-2 * time.Hour)
	newer := time.Now().Add(-1 * time.Hour)
	_ = os.Chtimes(filepath.Join(root, "a.txt"), old, old)
	_ = os.Chtimes(filepath.Join(root, "b.mkv"), newer, newer)
	return root
}

func TestLocalProviderListProjectsEntries(t *testing.T) {
	root := seedStorageTree(t)
	provider := NewLocalProvider(map[string]string{"local": root})

	items, err := provider.List(context.Background(), "local", "", "name", "")
	if err != nil {
		t.Fatalf("List 失败: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("根目录应有 3 个条目，实际 %d: %+v", len(items), items)
	}
	// sortKey=name 走自然排序：目录在前还是文件在前不保证，但顺序必须稳定且可预测。
	if items[0].Name != "a.txt" {
		t.Fatalf("按名称排序后第一项应为 a.txt，实际 %q", items[0].Name)
	}
	byName := make(map[string]Item, len(items))
	for _, item := range items {
		byName[item.Name] = item
		if item.Storage != "local" {
			t.Fatalf("条目应带存储名: %+v", item)
		}
		if item.ModifyTime == nil || *item.ModifyTime <= 0 {
			t.Fatalf("条目应带修改时间: %+v", item)
		}
		if item.Children == nil {
			t.Fatalf("Children 必须是空切片而不是 nil（避免序列化成 null）: %+v", item)
		}
	}
	if dir := byName["电影"]; dir.Type != "dir" || dir.Size != nil || dir.Path != filepath.ToSlash(filepath.Join(root, "电影"))+"/" {
		t.Fatalf("目录条目类型/体积/路径不对: %+v", dir)
	}
	dirRaw, err := json.Marshal(byName["电影"])
	if err != nil {
		t.Fatalf("json.Marshal(dir) error: %v", err)
	}
	var dirJSON map[string]any
	if err := json.Unmarshal(dirRaw, &dirJSON); err != nil {
		t.Fatalf("json.Unmarshal(dir) error: %v", err)
	}
	if extVal, hasExt := dirJSON["extension"]; !hasExt || extVal != nil {
		t.Fatalf("目录 JSON extension 应为显式 null，实际 has=%v val=%#v (%s)", hasExt, extVal, string(dirRaw))
	}
	if file := byName["b.mkv"]; file.Type != "file" || file.Extension != "mkv" || file.Size == nil || *file.Size != 1 {
		t.Fatalf("文件条目投影不对: %+v", file)
	}
	wantFilePath := filepath.ToSlash(filepath.Join(root, "b.mkv"))
	if file := byName["b.mkv"]; file.Path != wantFilePath || file.Basename != "b" || file.FileID != "b.mkv" {
		t.Fatalf("文件条目路径/基名不对: got %+v, want path %q", file, wantFilePath)
	}
}

func TestLocalProviderListSortsByModifyTimeByDefault(t *testing.T) {
	root := seedStorageTree(t)
	provider := NewLocalProvider(map[string]string{"local": root})

	items, err := provider.List(context.Background(), "local", "", "", "")
	if err != nil {
		t.Fatalf("List 失败: %v", err)
	}
	// 默认按修改时间倒序：b.mkv（-1h）应排在 a.txt（-2h）之前。
	position := make(map[string]int, len(items))
	for index, item := range items {
		position[item.Name] = index
	}
	if position["b.mkv"] > position["a.txt"] {
		t.Fatalf("应按修改时间倒序，实际顺序 %+v", items)
	}
}

func TestLocalProviderListFiltersByGlobKeyword(t *testing.T) {
	root := seedStorageTree(t)
	provider := NewLocalProvider(map[string]string{"local": root})

	items, err := provider.List(context.Background(), "local", "电影", "name", "*.MKV")
	if err != nil {
		t.Fatalf("List 失败: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("关键字 *.MKV 应匹配 2 个文件（大小写不敏感），实际 %d: %+v", len(items), items)
	}
	for _, item := range items {
		if !strings.HasSuffix(item.Name, ".mkv") {
			t.Fatalf("不应匹配 %q", item.Name)
		}
		wantPath := filepath.ToSlash(filepath.Join(root, "电影", item.Name))
		if item.Path != wantPath {
			t.Fatalf("子目录条目的 Path 应为完整路径 %q，实际 %+v", wantPath, item)
		}
	}
}

func TestLocalProviderListInputValidation(t *testing.T) {
	root := seedStorageTree(t)
	provider := NewLocalProvider(map[string]string{"local": root})

	if _, err := provider.List(nil, "local", "", "", ""); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil context 应返回 ErrInvalidRequest，实际 %v", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := provider.List(cancelled, "local", "", "", ""); err == nil {
		t.Fatal("已取消的 context 应返回错误")
	}
	if _, err := provider.List(context.Background(), "local", "不存在", "", ""); !errors.Is(err, ErrOperationFailed) {
		t.Fatalf("不存在的目录应返回 ErrOperationFailed，实际 %v", err)
	}
}

func TestLocalProviderMkdir(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("准备根目录失败: %v", err)
	}
	provider := NewLocalProvider(map[string]string{"local": root})

	ok, err := provider.Mkdir(context.Background(), "local", "a", "b")
	if err != nil || !ok {
		t.Fatalf("创建目录失败: %v %v", ok, err)
	}
	if info, err := os.Stat(filepath.Join(root, "a", "b")); err != nil || !info.IsDir() {
		t.Fatalf("目录未创建: %v", err)
	}

	for _, name := range []string{"", "   "} {
		if ok, err := provider.Mkdir(context.Background(), "local", "", name); !errors.Is(err, ErrInvalidRequest) || ok {
			t.Fatalf("空目录名 %q 应被拒: %v %v", name, ok, err)
		}
	}
	// 对齐 V2 LocalStorage：允许在目录名或父路径中使用相对段（.. / 子路径）。
	if ok, err := provider.Mkdir(context.Background(), "local", "a", "../sibling"); err != nil || !ok {
		t.Fatalf("相对目录名应按 V2 行为创建: %v %v", ok, err)
	}
	if info, err := os.Stat(filepath.Join(root, "sibling")); err != nil || !info.IsDir() {
		t.Fatalf("相对目录未创建: %v", err)
	}
}

func TestLocalProviderDelete(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	target := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("准备目录失败: %v", err)
	}
	outside := filepath.Join(parent, "outside.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatalf("准备外部文件失败: %v", err)
	}
	provider := NewLocalProvider(map[string]string{"local": root})

	ok, err := provider.Delete(context.Background(), "local", "a")
	if err != nil || !ok {
		t.Fatalf("删除失败: %v %v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(root, "a")); !os.IsNotExist(err) {
		t.Fatalf("目录应已被删除: %v", err)
	}

	if ok, err := provider.Delete(context.Background(), "local", ""); !errors.Is(err, ErrInvalidRequest) || ok {
		t.Fatalf("空路径应被拒: %v %v", ok, err)
	}
	if ok, err := provider.Delete(context.Background(), "missing", "a"); !errors.Is(err, ErrUnsupportedStorage) || ok {
		t.Fatalf("未注册存储应被拒: %v %v", ok, err)
	}
	// 对齐 V2 LocalStorage：允许相对路径 ../ 与根目录 . 删除。
	if ok, err := provider.Delete(context.Background(), "local", "../outside.txt"); err != nil || !ok {
		t.Fatalf("../ 删除应按 V2 行为成功: %v %v", ok, err)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("外部文件应已被删除: %v", err)
	}
	if ok, err := provider.Delete(context.Background(), "local", "."); err != nil || !ok {
		t.Fatalf("删除根目录应按 V2 行为成功: %v %v", ok, err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("根目录应已被删除: %v", err)
	}
}

func TestLocalProviderRename(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatalf("准备目录失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("准备文件失败: %v", err)
	}
	provider := NewLocalProvider(map[string]string{"local": root})

	ok, err := provider.Rename(context.Background(), "local", "work/a.txt", "b.txt", false)
	if err != nil || !ok {
		t.Fatalf("重命名失败: %v %v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(work, "b.txt")); err != nil {
		t.Fatalf("新名字应存在: %v", err)
	}

	if ok, err := provider.Rename(context.Background(), "local", "work/b.txt", "", false); !errors.Is(err, ErrInvalidRequest) || ok {
		t.Fatalf("空新名应被拒: %v %v", ok, err)
	}
	// 对齐 V2 LocalStorage：允许在 new_name 中使用 ../ 跨目录重命名。
	if ok, err := provider.Rename(context.Background(), "local", "work/b.txt", "../moved.txt", false); err != nil || !ok {
		t.Fatalf("相对新名重命名应按 V2 行为成功: %v %v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(root, "moved.txt")); err != nil {
		t.Fatalf("移动后的文件应存在: %v", err)
	}
}

func TestLocalProviderUsageAndTransType(t *testing.T) {
	root := t.TempDir()
	provider := NewLocalProvider(map[string]string{"local": root})

	usage, err := provider.Usage(context.Background(), "local")
	if err != nil {
		t.Fatalf("Usage 失败: %v", err)
	}
	// 有些文件系统取不到容量，此时返回零值也算成功；但绝不能是负数。
	if usage.Total < 0 || usage.Available < 0 {
		t.Fatalf("容量不应为负: %+v", usage)
	}

	transType, err := provider.TransType(context.Background(), "local")
	if err != nil {
		t.Fatalf("TransType 失败: %v", err)
	}
	if transType == nil {
		t.Fatal("本地存储的整理方式应为空对象而不是 nil")
	}

	if _, err := provider.Usage(context.Background(), "missing"); !errors.Is(err, ErrUnsupportedStorage) {
		t.Fatalf("未注册存储的 Usage 应报错，实际 %v", err)
	}
	if _, err := provider.TransType(context.Background(), "missing"); !errors.Is(err, ErrUnsupportedStorage) {
		t.Fatalf("未注册存储的 TransType 应报错，实际 %v", err)
	}
}
