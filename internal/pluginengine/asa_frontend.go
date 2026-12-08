package pluginengine

import (
	"embed"
	"io/fs"
)

//go:embed all:asa_frontend/dist
var asaFrontendEmbed embed.FS

func asaFrontendFS() fs.FS {
	sub, err := fs.Sub(asaFrontendEmbed, "asa_frontend")
	if err != nil {
		return asaFrontendEmbed
	}
	return sub
}
