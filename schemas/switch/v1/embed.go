// Package switchschema contains the inputs for the lanctl API v1 contract.
package switchschema

import "embed"

// Files supplies the schema sources to the offline OpenAPI exporter.
//
//go:embed mutation.json resources.json openapi-base.json
var Files embed.FS
