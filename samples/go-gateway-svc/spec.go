package gogatewaysvc

import _ "embed"

// OpenAPISpec embeds the canonical OpenAPI 3.0.3 contract for runtime validation and serving.
//
//go:embed openapi.yaml
var OpenAPISpec []byte
