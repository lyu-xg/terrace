// Package terrace embeds the static web UI assets for the single-binary server.
package terrace

import "embed"

// StaticFS contains the web frontend under static/.
//
//go:embed all:static
var StaticFS embed.FS

// PromptFS contains the role prompts used by Terrace.
//
//go:embed app/prompt_text/*.md
var PromptFS embed.FS
