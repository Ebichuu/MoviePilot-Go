//go:build embed_web

package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist-next
var embeddedDistNext embed.FS

// EmbeddedFS 返回内嵌的新前端静态文件根目录（通过 -tags embed_web 启用）。
func EmbeddedFS() fs.FS {
	sub, err := fs.Sub(embeddedDistNext, "dist-next")
	if err != nil {
		return nil
	}
	return sub
}
