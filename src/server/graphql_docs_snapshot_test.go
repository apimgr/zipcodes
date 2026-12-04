package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func TestGraphQLDocumentationServesEmbeddedSchemaSnapshot(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close in-memory database: %v", err)
		}
	}()
	instance := New(db, config.DefaultConfig(), "127.0.0.1", "8080", "test", "", "", nil)
	response := httptest.NewRecorder()
	instance.Router().ServeHTTP(response, httptest.NewRequest("GET", "/server/docs/graphql", nil))
	body := response.Body.String()
	if response.Code != 200 {
		t.Fatalf("GraphQL docs status = %d: %s", response.Code, body)
	}
	for _, expected := range []string{"graphql-schema-heading", "GraphQL schema (SDL)", "type Query {", "zipcodesCode(code: String!): Zipcode"} {
		if !strings.Contains(body, expected) {
			t.Errorf("GraphQL docs response missing %q", expected)
		}
	}
}
