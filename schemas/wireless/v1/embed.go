// Package schema embeds the wireless API contract for offline export.
package schema

import "embed"

//go:embed openapi.json mutation.json response.json resources.json
var Files embed.FS
