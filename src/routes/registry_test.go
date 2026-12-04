package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestRegistryMountsAndMatchesDefinitions(t *testing.T) {
	registry := NewRegistry()
	router := chi.NewRouter()
	definition := Definition{
		Method: http.MethodGet,
		Path:   "/api/{apiVersion}/items/{id}",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(chi.URLParam(r, "id")))
		}),
	}
	if err := registry.Add(router, definition); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/items/42", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "42" {
		t.Fatalf("mounted route response = %d %q", response.Code, response.Body.String())
	}
	if matched, ok := registry.Match(http.MethodGet, "/api/v2/items/42.txt"); !ok || matched.Path != definition.Path {
		t.Fatalf("matched text representation = %#v, %v", matched, ok)
	}
	if _, ok := registry.Match(http.MethodPost, "/api/v1/items/42"); ok {
		t.Fatal("route matched an unregistered method")
	}
}

func TestRegistryRejectsInvalidAndDuplicateDefinitions(t *testing.T) {
	registry := NewRegistry()
	router := chi.NewRouter()
	if err := registry.Add(router, Definition{}); err == nil {
		t.Fatal("empty route definition was accepted")
	}
	definition := Definition{Method: http.MethodGet, Path: "/items", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	if err := registry.Add(router, definition); err != nil {
		t.Fatal(err)
	}
	if err := registry.Add(router, definition); err == nil {
		t.Fatal("duplicate route definition was accepted")
	}
}
