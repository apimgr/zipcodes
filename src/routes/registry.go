package routes

import (
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
)

// Definition is the shared contract for an API operation and its mounted handler.
type Definition struct {
	Method      string
	Path        string
	PathParams  map[string]any
	OperationID string
	Summary     string
	Auth        string
	Listed      bool
	Internal    bool
	DebugOnly   bool
	Request     any
	Response    any
	Primary     string
	Message     string
	Binary      string
	Handler     http.HandlerFunc
}

// Registry owns the API route definitions used to mount handlers and generate
// API-facing documentation and response behavior.
type Registry struct {
	mu     sync.RWMutex
	routes []Definition
	keys   map[string]struct{}
}

func NewRegistry() *Registry {
	return &Registry{keys: make(map[string]struct{})}
}

// Add registers one route definition and mounts its handler on the router.
func (registry *Registry) Add(router chi.Router, definition Definition) error {
	if registry == nil || router == nil {
		return fmt.Errorf("route registry and router are required")
	}
	definition.Method = strings.ToUpper(strings.TrimSpace(definition.Method))
	definition.Path = strings.TrimSpace(definition.Path)
	if definition.Method == "" || !strings.HasPrefix(definition.Path, "/") || definition.Handler == nil {
		return fmt.Errorf("route method, absolute path, and handler are required")
	}
	key := definition.Method + " " + definition.Path
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if _, exists := registry.keys[key]; exists {
		return fmt.Errorf("route %s is already registered", key)
	}
	registry.keys[key] = struct{}{}
	registry.routes = append(registry.routes, definition)
	router.Method(definition.Method, definition.Path, definition.Handler)
	if definition.Method == http.MethodGet {
		router.Method(http.MethodHead, definition.Path, definition.Handler)
	}
	return nil
}

// Routes returns a stable snapshot of the registry in registration order.
func (registry *Registry) Routes() []Definition {
	if registry == nil {
		return nil
	}
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	return append([]Definition(nil), registry.routes...)
}

// Match finds a route by method and a path that may contain chi parameters.
func (registry *Registry) Match(method, path string) (Definition, bool) {
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == http.MethodHead {
		method = http.MethodGet
	}
	path = strings.TrimSuffix(path, ".txt")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for _, definition := range registry.Routes() {
		if definition.Method != method {
			continue
		}
		pattern := strings.Split(strings.Trim(definition.Path, "/"), "/")
		if len(pattern) != len(parts) {
			continue
		}
		matched := true
		for i, segment := range pattern {
			if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
				continue
			}
			if segment != parts[i] {
				matched = false
				break
			}
		}
		if matched {
			return definition, true
		}
	}
	return Definition{}, false
}
