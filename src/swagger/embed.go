package swagger

import "embed"

//go:embed openapi.json
var embeddedFiles embed.FS

// EmbeddedSpec returns the generated OpenAPI superset embedded in the binary.
func EmbeddedSpec() ([]byte, error) {
	return embeddedFiles.ReadFile("openapi.json")
}
