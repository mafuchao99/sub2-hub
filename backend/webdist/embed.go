package webdist

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embeddedFiles embed.FS

func FS() fs.FS {
	sub, err := fs.Sub(embeddedFiles, "dist")
	if err != nil {
		return nil
	}
	return sub
}
