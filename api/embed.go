// Package api embeds the OpenAPI contract (source of truth for packages/api-client) and the Swagger UI page.
package api

import _ "embed"

//go:embed openapi.yaml
var OpenAPI []byte

//go:embed swagger.html
var SwaggerHTML []byte
