package api

import _ "embed"

//go:embed openapi.yaml
var openAPISpecYAML []byte

// OpenAPISpec 返回内嵌的 OpenAPI YAML 契约。
func OpenAPISpec() []byte { return openAPISpecYAML }
