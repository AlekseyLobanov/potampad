//go:build potampad_web

package webui

import "embed"

//go:embed all:dist
var assets embed.FS

const assetDir = "dist"
