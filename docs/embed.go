// SPDX-License-Identifier: GPL-3.0-or-later

// Package docs embeds the documentation that the service itself serves (the MCP resource
// mimamori://docs/options). go:embed cannot reach a parent directory, so the file lives here.
package docs

import _ "embed"

// Options is docs/OPTIONS.md, the reference of the configuration options.
//
//go:embed OPTIONS.md
var Options string
