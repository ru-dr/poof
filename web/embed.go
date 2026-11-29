// Package web holds the browser ui. index.html and assets/ are embedded into the binary;
// tests/ and other dev files are not.
package web

import "embed"

//go:embed index.html assets
var FS embed.FS
