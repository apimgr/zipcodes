package graphql

import (
	"strings"
	"testing"
)

func TestEmbeddedSchemaMatchesCodeFirstSchema(t *testing.T) {
	generated, err := SchemaSDL()
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	if generated != string(embedded) {
		t.Fatal("embedded GraphQL schema differs from the code-first schema")
	}
	for _, required := range []string{"type Query {", "search(lat: Float, lng: Float, q: String, radius: Float, zip: String): SearchPageData", "type SearchPageData {", "apiRoot: APIRootData", "type APIRootData {", "apiVersion: String", "baseUrl: String", "homepage: HomepageData", "type HomepageSection {", "serverAbout: AboutData", "type AboutData {", "serverDpo: DPOData", "type DPOData {", "privacyUrl: String", "region: String"} {
		if !strings.Contains(generated, required) {
			t.Errorf("schema snapshot is missing %q", required)
		}
	}
}
