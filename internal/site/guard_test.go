package site_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func repoRootFromGuard(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法确定 guard_test.go 路径")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// TestNoLegacyIndexerImportsOrDirectory 强制执行计划第十节：
// 整个仓库不再存在 internal/indexer 目录，且任何 Go 文件不得再引用 internal/indexer。
func TestNoLegacyIndexerImportsOrDirectory(t *testing.T) {
	t.Parallel()

	root := repoRootFromGuard(t)
	if _, err := os.Stat(filepath.Join(root, "internal", "indexer")); err == nil {
		t.Fatal("旧目录 internal/indexer 仍存在，必须彻底删除")
	}

	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			// 跳过版本控制、依赖与本机缓存/证据快照目录：它们不在仓库源码里（.gitignore），
			// 但可能含有旧代码副本或 Go 工具链自带的非法测试语料，会让守卫误报。
			if strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" ||
				name == "frontend" || name == "artifacts" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("解析 %s 失败: %v", path, parseErr)
			return nil
		}
		for _, imp := range file.Imports {
			importPath, unqErr := strconv.Unquote(imp.Path.Value)
			if unqErr != nil {
				continue
			}
			if importPath == "github.com/moviepilot-go/moviepilot-go/internal/indexer" ||
				strings.HasPrefix(importPath, "github.com/moviepilot-go/moviepilot-go/internal/indexer/") {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("%s 仍引用旧包 %s", filepath.ToSlash(rel), importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历仓库失败: %v", err)
	}
}

// TestSingleSiteTransportExitGuard 强制执行计划第六节：
// internal/site 内部除 transport 外，任何业务代码不得自行构造 http.Client / http.Transport 或直接调用 http.Get/Post/Do；
// 站点域相关业务文件也不得绕过统一出口直接请求 PT 站点接口。
func TestSingleSiteTransportExitGuard(t *testing.T) {
	t.Parallel()

	root := repoRootFromGuard(t)
	siteDir := filepath.Join(root, "internal", "site")
	fset := token.NewFileSet()

	err := filepath.WalkDir(siteDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		relSlash := filepath.ToSlash(rel)
		// 仅 internal/site/transport 及其私有子包允许直接操作 http.Client / http.Transport。
		if strings.HasPrefix(relSlash, "internal/site/transport/") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Errorf("解析 %s 失败: %v", relSlash, parseErr)
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CompositeLit:
				if sel, ok := node.Type.(*ast.SelectorExpr); ok {
					if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "http" {
						if sel.Sel.Name == "Client" || sel.Sel.Name == "Transport" {
							t.Errorf("%s 绕过唯一出口构造了 http.%s", relSlash, sel.Sel.Name)
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
					if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "http" {
						switch sel.Sel.Name {
						case "Get", "Post", "PostForm", "Head":
							t.Errorf("%s 绕过唯一出口调用了 http.%s", relSlash, sel.Sel.Name)
						}
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("扫描 internal/site 失败: %v", err)
	}
}
