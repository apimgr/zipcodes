package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"expvar"
	"fmt"
	"net/http"
	"net/http/pprof"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/routes"
	"github.com/go-chi/chi/v5"
)

func hashOperatorToken(token string) [32]byte {
	return sha256.Sum256([]byte(token))
}

func (s *Server) registerDebugRoutes() {
	if !s.debugEnabled {
		return
	}
	definitions := []routes.Definition{
		{Method: http.MethodGet, Path: "/debug/pprof", Handler: http.HandlerFunc(pprof.Index)},
		{Method: http.MethodGet, Path: "/debug/pprof/cmdline", Handler: http.HandlerFunc(s.handleDebugPprofCmdline)},
		{Method: http.MethodGet, Path: "/debug/pprof/profile", Handler: http.HandlerFunc(pprof.Profile)},
		{Method: http.MethodGet, Path: "/debug/pprof/symbol", Handler: http.HandlerFunc(pprof.Symbol)},
		{Method: http.MethodPost, Path: "/debug/pprof/symbol", Handler: http.HandlerFunc(pprof.Symbol)},
		{Method: http.MethodGet, Path: "/debug/pprof/trace", Handler: http.HandlerFunc(pprof.Trace)},
		{Method: http.MethodGet, Path: "/debug/pprof/heap", Handler: http.HandlerFunc(pprof.Handler("heap").ServeHTTP)},
		{Method: http.MethodGet, Path: "/debug/pprof/goroutine", Handler: http.HandlerFunc(pprof.Handler("goroutine").ServeHTTP)},
		{Method: http.MethodGet, Path: "/debug/pprof/allocs", Handler: http.HandlerFunc(pprof.Handler("allocs").ServeHTTP)},
		{Method: http.MethodGet, Path: "/debug/pprof/block", Handler: http.HandlerFunc(pprof.Handler("block").ServeHTTP)},
		{Method: http.MethodGet, Path: "/debug/pprof/mutex", Handler: http.HandlerFunc(pprof.Handler("mutex").ServeHTTP)},
		{Method: http.MethodGet, Path: "/debug/pprof/threadcreate", Handler: http.HandlerFunc(pprof.Handler("threadcreate").ServeHTTP)},
		{Method: http.MethodGet, Path: "/debug/vars", Handler: http.HandlerFunc(s.handleDebugVars)},
		{Method: http.MethodGet, Path: "/debug/config", Handler: http.HandlerFunc(s.handleDebugConfig)},
		{Method: http.MethodGet, Path: "/debug/routes", Handler: http.HandlerFunc(s.handleDebugRoutes)},
		{Method: http.MethodGet, Path: "/debug/cache", Handler: http.HandlerFunc(s.handleDebugCache)},
		{Method: http.MethodGet, Path: "/debug/db", Handler: http.HandlerFunc(s.handleDebugDB)},
		{Method: http.MethodGet, Path: "/debug/scheduler", Handler: http.HandlerFunc(s.handleDebugScheduler)},
		{Method: http.MethodGet, Path: "/debug/memory", Handler: http.HandlerFunc(s.handleDebugMemory)},
		{Method: http.MethodGet, Path: "/debug/goroutines", Handler: http.HandlerFunc(s.handleDebugGoroutines)},
		{Method: http.MethodGet, Path: "/debug/components", Handler: http.HandlerFunc(s.handleDebugComponents)},
		{Method: http.MethodGet, Path: "/debug/error500", Handler: http.HandlerFunc(s.handleDebugError500)},
	}
	for _, definition := range definitions {
		definition.Auth = "operator"
		definition.Listed = false
		definition.Internal = true
		definition.DebugOnly = true
		definition.Handler = http.HandlerFunc(s.debugAccessMiddleware(definition.Handler).ServeHTTP)
		s.registerAPIRoute(definition)
	}
	s.debugRoutesRegistered = true
}

func (s *Server) debugAccessMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.debugEnabled {
			s.handleNotFound(w, r)
			return
		}
		provided := r.Header.Get("Authorization")
		const prefix = "Bearer "
		if !strings.HasPrefix(provided, prefix) || len(provided) == len(prefix) {
			respondError(w, http.StatusUnauthorized, "Operator token required")
			return
		}
		got := sha256.Sum256([]byte(strings.TrimPrefix(provided, prefix)))
		s.configMu.RLock()
		want := s.operatorTokenHash
		current := s.config
		tokenConfigured := operatorTokenUsable(current)
		s.configMu.RUnlock()
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 || !tokenConfigured {
			respondError(w, http.StatusUnauthorized, "Operator token required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleDebugPprofCmdline(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintf(w, "%s\x00", filepath.Base(os.Args[0]))
}

func (s *Server) handleDebugVars(w http.ResponseWriter, _ *http.Request) {
	values := make(map[string]json.RawMessage)
	expvar.Do(func(variable expvar.KeyValue) {
		if variable.Key == "cmdline" {
			binaryName, _ := json.Marshal(filepath.Base(os.Args[0]))
			values[variable.Key] = binaryName
			return
		}
		value := json.RawMessage(variable.Value.String())
		if !json.Valid(value) {
			encoded, _ := json.Marshal(variable.Value.String())
			value = encoded
		}
		values[variable.Key] = value
	})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(values); err != nil {
		return
	}
}

func (s *Server) handleDebugConfig(w http.ResponseWriter, _ *http.Request) {
	current := s.configSnapshot()
	if current == nil {
		respondError(w, http.StatusInternalServerError, "Configuration is unavailable")
		return
	}
	copy := *current
	copy.Secrets = config.SecretsConfig{}
	copy.Data.CVE.APIKey = ""
	encoded, err := json.Marshal(copy)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Configuration could not be serialized")
		return
	}
	var sanitized any
	if err := json.Unmarshal(encoded, &sanitized); err != nil {
		respondError(w, http.StatusInternalServerError, "Configuration could not be sanitized")
		return
	}
	sanitized = sanitizeDebugValue(sanitized)
	respondJSON(w, http.StatusOK, sanitized)
}

func sanitizeDebugValue(value any) any {
	switch current := value.(type) {
	case map[string]any:
		for key, item := range current {
			if sensitiveDebugConfigKey(key) {
				current[key] = "[REDACTED]"
				continue
			}
			if strings.EqualFold(key, "url") {
				if text, ok := item.(string); ok {
					current[key] = sanitizeDebugURL(text)
					continue
				}
			}
			current[key] = sanitizeDebugValue(item)
		}
		return current
	case []any:
		for index := range current {
			current[index] = sanitizeDebugValue(current[index])
		}
		return current
	default:
		return value
	}
}

func sensitiveDebugConfigKey(key string) bool {
	normalized := strings.ToLower(strings.NewReplacer("_", "", "-", "", ".", "").Replace(key))
	for _, marker := range []string{"password", "secret", "token", "apikey", "privatekey", "encryptionkey", "credential"} {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return false
}

func sanitizeDebugURL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil {
		return value
	}
	if parsed.User != nil {
		parsed.User = url.User("[REDACTED]")
	}
	query := parsed.Query()
	for key := range query {
		if sensitiveDebugConfigKey(key) {
			query.Set(key, "[REDACTED]")
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func (s *Server) handleDebugRoutes(w http.ResponseWriter, _ *http.Request) {
	routes := make([]map[string]string, 0)
	if err := chi.Walk(s.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes = append(routes, map[string]string{"method": method, "route": route})
		return nil
	}); err != nil {
		respondError(w, http.StatusInternalServerError, "Failed to walk routes")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"count": len(routes), "routes": routes})
}

func (s *Server) handleDebugCache(w http.ResponseWriter, _ *http.Request) {
	status := "unavailable"
	localEntries := 0
	if s.cacheCounters != nil {
		status = s.cacheCounters.status()
		s.cacheCounters.mu.Lock()
		localEntries = len(s.cacheCounters.local)
		s.cacheCounters.mu.Unlock()
	}
	respondJSON(w, http.StatusOK, map[string]any{"status": status, "local_entries": localEntries})
}

func (s *Server) handleDebugDB(w http.ResponseWriter, _ *http.Request) {
	if s.db == nil {
		respondError(w, http.StatusServiceUnavailable, "Database is unavailable")
		return
	}
	open, inUse := s.db.ConnectionStats()
	stats, err := s.db.GetStats()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Database statistics are unavailable")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"open_connections": open, "in_use": inUse, "data": stats})
}

func (s *Server) handleDebugScheduler(w http.ResponseWriter, _ *http.Request) {
	tasks := make([]map[string]any, 0)
	if s.taskScheduler != nil {
		for _, task := range s.taskScheduler.GetTasks() {
			tasks = append(tasks, map[string]any{
				"name": task.Name, "interval": task.Interval.String(), "last_run": task.LastRun,
				"next_run": task.NextRun, "enabled": task.Enabled,
				"retry_on_fail": task.RetryOnFail, "retry_delay": task.RetryDelay.String(),
			})
		}
	}
	respondJSON(w, http.StatusOK, tasks)
}

func (s *Server) handleDebugMemory(w http.ResponseWriter, _ *http.Request) {
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	respondJSON(w, http.StatusOK, map[string]any{
		"alloc_mb": memory.Alloc / 1024 / 1024, "total_alloc_mb": memory.TotalAlloc / 1024 / 1024,
		"sys_mb": memory.Sys / 1024 / 1024, "num_gc": memory.NumGC,
		"heap_objects": memory.HeapObjects, "goroutines": runtime.NumGoroutine(),
	})
}

func (s *Server) handleDebugGoroutines(w http.ResponseWriter, _ *http.Request) {
	const maxStackSize = 1024 * 1024
	stack := make([]byte, maxStackSize)
	length := runtime.Stack(stack, true)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if length == len(stack) {
		_, _ = w.Write(stack)
		_, _ = w.Write([]byte("\n[stack output truncated]\n"))
		return
	}
	_, _ = w.Write(stack[:length])
}

func (s *Server) handleDebugError500(w http.ResponseWriter, r *http.Request) {
	s.writeRequestError(w, r, http.StatusInternalServerError, "An internal error occurred. Please try again later.")
}
