// Package web embeds the plain HTML/JS dashboard (ADR-0013).
package web

import "embed"

//go:embed static
var FS embed.FS
