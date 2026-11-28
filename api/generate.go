// Package api contains the embedded API contract and generated server bindings.
package api

import _ "embed"

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.1 -config codegen.yaml openapi.yaml

//go:embed openapi.yaml
var Specification []byte
