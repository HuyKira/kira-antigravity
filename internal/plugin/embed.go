// Package plugin embeds the Kira Studio Antigravity plugin so a standalone
// binary (downloaded from GitHub Releases, no repo checkout) can install the
// plugin with `kira-antigravity install-plugin`.
package plugin

import "embed"

// Assets embeds the complete plugin directory (sidecar UI, MCP config, rules,
// skill). Keep in sync with the repository's plugin/ directory; the Makefile
// refreshes this copy before every build.
//
//go:embed all:dist
var Assets embed.FS
