package emailtemplates

import (
	"embed"
	"io/fs"
)

// Files contains the built-in operator notification templates.
//
//go:embed *.tmpl
var Files embed.FS

func FS() fs.FS { return Files }
