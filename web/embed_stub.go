//go:build !embed_web

package web

import "io/fs"

// EmbeddedFS 默认构建不内嵌前端静态文件，由磁盘目录提供服务。
func EmbeddedFS() fs.FS {
	return nil
}
