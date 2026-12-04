package graphql

import "embed"

//go:embed schema.graphql
var schemaSnapshot embed.FS

// EmbeddedSchema returns the committed code-first GraphQL schema snapshot.
func EmbeddedSchema() ([]byte, error) {
	return schemaSnapshot.ReadFile("schema.graphql")
}
