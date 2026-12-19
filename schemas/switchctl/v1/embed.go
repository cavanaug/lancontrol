// Package switchctlschema contains the inputs for the switchctl API v1 contract.
package switchctlschema

import "embed"

// Files supplies the schema sources to the offline OpenAPI exporter.
//
//go:embed mutation.json resources.json openapi-base.json
var Files embed.FS
