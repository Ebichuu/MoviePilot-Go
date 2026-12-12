package defs

import "embed"

// BuiltinFS 打包内置站点定义（一个站一个明文 YAML 文件）。
//
//go:embed *.yaml
var BuiltinFS embed.FS
