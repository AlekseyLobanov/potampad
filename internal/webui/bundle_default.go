//go:build !potampad_web

package webui

import "embed"

//go:embed all:fallback
var assets embed.FS

const assetDir = "fallback"
