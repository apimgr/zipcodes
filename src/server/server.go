package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/zipcodes/src/api"
	"github.com/apimgr/zipcodes/src/blocklist"
	runtimecache "github.com/apimgr/zipcodes/src/cache"
	"github.com/apimgr/zipcodes/src/common/health"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/geoip"
	graphqldocs "github.com/apimgr/zipcodes/src/graphql"
	"github.com/apimgr/zipcodes/src/mode"
	"github.com/apimgr/zipcodes/src/overlay"
	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/routes"
	"github.com/apimgr/zipcodes/src/scheduler"
	"github.com/apimgr/zipcodes/src/server/metrics"
	"github.com/apimgr/zipcodes/src/swagger"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/shirou/gopsutil/v4/disk"
)

//go:embed static
var staticFiles embed.FS

// For use in handlers
var staticFS fs.FS

func init() {
	var err error
	staticFS, err = fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
}

// Server represents the HTTP server
type Server struct {
	router                *chi.Mux
	apiRoutes             *routes.Registry
	db                    *database.DB
	config                *config.ServerConfig
	address               string
	port                  string
	version               string
	buildDate             string
	commit                string
	zipcodesData          []byte
	trustedProxies        []*net.IPNet
	startedAt             time.Time
	dataDir               string
	configDir             string
	cacheCounters         *rateCache
	activeRequests        atomic.Int64
	ownerTokenCache       runtimecache.Store
	debugEnabled          bool
	debugRoutesRegistered bool
	operatorTokenHash     [32]byte
	configMu              sync.RWMutex
	configReload          *config.ConfigReloadManager
	formSubmissionMu      sync.Mutex
	formSubmissions       map[formSubmissionKey]*formSubmissionOutcome
	formSubmissionTTL     time.Duration
	healthMu              sync.Mutex
	shuttingDown          bool
	healthCachedAt        time.Time
	healthCached          healthResponse
	healthValid           bool
	healthDataMu          sync.RWMutex
	healthData            healthProbeSnapshot
	healthRegistry        *health.Registry
	healthStats           *requestStats
	contactWorkflow       *ContactWorkflow
	abuseAlert            func(string, string)
	blocklists            *blocklist.Manager
	blocklistChecks       []string
	taskScheduler         *scheduler.Scheduler
	brandingAssetMu       sync.Mutex
	brandingAssets        map[string]brandingAsset
	corsMu                sync.RWMutex
	corsLearned           map[string]struct{}
	overlayMu             sync.RWMutex
	torEnabled            bool
	torState              string
	torAddress            string
	torService            *overlay.TorService
	torVanity             *overlay.VanityManager
	i2pEnabled            bool
	i2pProvider           string
	i2pState              string
	i2pAddress            string
}

// New creates a new server instance
func New(db *database.DB, cfg *config.ServerConfig, address, port, version, buildDate, commit string, zipcodesData []byte) *Server {
	if err := metrics.ConfigureHTTPHistogramBuckets(cfg.Server.Metrics.DurationBuckets, cfg.Server.Metrics.SizeBuckets); err != nil {
		log.Printf("Warning: could not configure HTTP metric buckets: %v", err)
	}
	s := &Server{
		router:            chi.NewRouter(),
		db:                db,
		config:            cfg,
		address:           address,
		port:              port,
		version:           version,
		buildDate:         buildDate,
		commit:            commit,
		zipcodesData:      zipcodesData,
		trustedProxies:    buildTrustedProxies(address, cfg.Server.TrustedProxies.Additional),
		startedAt:         time.Now().UTC(),
		corsLearned:       make(map[string]struct{}),
		dataDir:           projectpaths.GetDataDir("zipcodes"),
		configDir:         projectpaths.GetConfigDir("zipcodes"),
		cacheCounters:     newRateCache(),
		operatorTokenHash: hashOperatorToken(cfg.Secrets.Server.Token),
		formSubmissions:   make(map[formSubmissionKey]*formSubmissionOutcome),
		formSubmissionTTL: formSubmissionRetention,
		healthStats:       newRequestStats(db),
	}

	// Set embedded JSON data for API handlers
	api.SetZipcodesJSON(zipcodesData)
	api.SetDatabase(db)
	s.healthRegistry = health.NewRegistry()
	if err := s.healthRegistry.Register("configuration", false, func() string {
		current := s.configSnapshot()
		if current != nil && (current.Runtime.ConfigurationDegraded || current.Secrets.Unavailable || current.Secrets.InvalidToken) {
			return "degraded"
		}
		return "ok"
	}); err != nil {
		log.Printf("Warning: could not register configuration health check: %v", err)
	}
	for _, key := range []string{"secrets_unreadable", "server_token_invalid"} {
		checkKey := key
		if err := s.healthRegistry.Register(checkKey, false, func() string {
			current := s.configSnapshot()
			if current == nil {
				return "ok"
			}
			if checkKey == "secrets_unreadable" && current.Secrets.Unavailable || checkKey == "server_token_invalid" && current.Secrets.InvalidToken {
				return "degraded"
			}
			return "ok"
		}); err != nil {
			log.Printf("Warning: could not register %s health check: %v", checkKey, err)
		}
	}
	if err := api.RegisterHealthChecks(s.healthRegistry); err != nil {
		log.Printf("Warning: could not register ZIP data health check: %v", err)
	}
	if err := geoip.RegisterHealthChecks(s.healthRegistry); err != nil {
		log.Printf("Warning: could not register GeoIP health checks: %v", err)
	}
	for _, item := range []struct{ key, databaseKey string }{{"zipcodes_total", "total_zipcodes"}, {"states_total", "total_states"}} {
		databaseKey := item.databaseKey
		if err := s.healthRegistry.RegisterStat(item.key, func() int64 { return s.cachedDatabaseStat(databaseKey) }); err != nil {
			log.Printf("Warning: could not register %s health statistic: %v", item.key, err)
		}
	}

	s.setupMiddleware()
	s.setupRoutes()
	releaseAllowlistedTemporaryIPBlocks(db, cfg)

	return s
}

func (s *Server) cachedDatabaseStat(key string) int64 {
	s.healthDataMu.RLock()
	value := s.healthData.Stats[key]
	s.healthDataMu.RUnlock()
	count, _ := strconv.ParseInt(fmt.Sprint(value), 10, 64)
	return count
}

func (s *Server) apiBasePath() string {
	version := strings.TrimSpace(s.configSnapshot().Server.APIVersion)
	if version == "" {
		version = "v1"
	}
	return "/api/" + version
}

// SetDataDir supplies the resolved runtime data directory for system metrics.
func (s *Server) SetDataDir(directory string) {
	if strings.TrimSpace(directory) != "" {
		s.dataDir = directory
	}
}

// SetConfigDir supplies the resolved runtime configuration directory.
func (s *Server) SetConfigDir(directory string) {
	if strings.TrimSpace(directory) != "" {
		s.configDir = directory
	}
}

func (s *Server) SetOwnerTokenCache(store runtimecache.Store) {
	s.ownerTokenCache = store
}

// SetAbuseAlertHandler installs the runtime notification delivery hook.
func (s *Server) SetAbuseAlertHandler(handler func(string, string)) {
	s.configMu.Lock()
	s.abuseAlert = handler
	s.configMu.Unlock()
}

func (s *Server) notifyAbuse(address, details string) {
	s.configMu.RLock()
	handler := s.abuseAlert
	s.configMu.RUnlock()
	if handler != nil {
		handler(address, details)
	}
}

// SetTorVanityManager attaches the process-owned Tor vanity search controller.
func (s *Server) SetTorVanityManager(manager *overlay.VanityManager) {
	s.overlayMu.Lock()
	s.torVanity = manager
	s.overlayMu.Unlock()
}

// SetBlocklistManager attaches the loaded external blocklist snapshot.
func (s *Server) SetBlocklistManager(manager *blocklist.Manager) {
	s.configMu.Lock()
	for _, key := range s.blocklistChecks {
		s.healthRegistry.Unregister(key)
	}
	s.blocklistChecks = nil
	s.blocklists = manager
	s.configMu.Unlock()
	if manager == nil {
		return
	}
	for id := range manager.Statuses() {
		key := "blocklist_" + id
		if err := s.healthRegistry.Register(key, false, func() string { return s.blocklistHealthStatus(id) }); err != nil {
			log.Printf("WARN could not register %s health check: %v", key, err)
			continue
		}
		s.configMu.Lock()
		s.blocklistChecks = append(s.blocklistChecks, key)
		s.configMu.Unlock()
	}
}

func (s *Server) blocklistHealthStatus(id string) string {
	s.configMu.RLock()
	manager := s.blocklists
	s.configMu.RUnlock()
	if manager == nil {
		return "error"
	}
	status, ok := manager.Statuses()[id]
	if !ok || !status.Loaded {
		return "error"
	}
	if status.Stale || status.Err != nil {
		return "degraded"
	}
	return "ok"
}

// RegisterDatasetHealthCheck adds a non-critical external-data freshness check.
func (s *Server) RegisterDatasetHealthCheck(key string, check func() string) {
	if s == nil || check == nil {
		return
	}
	s.healthRegistry.Unregister(key)
	if err := s.healthRegistry.Register(key, false, check); err != nil {
		log.Printf("WARN could not register %s health check: %v", key, err)
	}
}

// SetScheduler connects the local-only maintenance control endpoint to runtime tasks.
func (s *Server) SetScheduler(taskScheduler *scheduler.Scheduler) {
	s.configMu.Lock()
	s.taskScheduler = taskScheduler
	s.configMu.Unlock()
}

// SetTorService publishes the managed Tor process used by the internal status endpoint.
func (s *Server) SetTorService(service *overlay.TorService) {
	s.overlayMu.Lock()
	s.torService = service
	s.overlayMu.Unlock()
}

// SetDebug enables routes that exist only for local debug and E2E runs.
func (s *Server) SetDebug(enabled bool) {
	s.debugEnabled = enabled
	if enabled && !s.debugRoutesRegistered {
		s.registerDebugRoutes()
	}
}

func (s *Server) configSnapshot() *config.ServerConfig {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return s.config
}

func operatorTokenUsable(cfg *config.ServerConfig) bool {
	return cfg != nil && !cfg.Secrets.Unavailable && !cfg.Secrets.InvalidToken && config.ValidOperatorToken(cfg.Secrets.Server.Token)
}

// ApplyConfig publishes a parsed hot-reload snapshot to request handlers.
func (s *Server) ApplyConfig(next *config.ServerConfig) {
	if next == nil {
		return
	}
	previous := s.configSnapshot()
	allowlistChanged := previous == nil || !reflect.DeepEqual(previous.Server.Security.Allowlist, next.Server.Security.Allowlist)
	if previous == nil || !reflect.DeepEqual(previous.Server.Metrics.DurationBuckets, next.Server.Metrics.DurationBuckets) || !reflect.DeepEqual(previous.Server.Metrics.SizeBuckets, next.Server.Metrics.SizeBuckets) {
		if err := metrics.ConfigureHTTPHistogramBuckets(next.Server.Metrics.DurationBuckets, next.Server.Metrics.SizeBuckets); err != nil {
			log.Printf("Warning: could not apply HTTP metric buckets: %v", err)
		}
	}
	s.configMu.Lock()
	s.config = next
	s.operatorTokenHash = hashOperatorToken(next.Secrets.Server.Token)
	s.trustedProxies = buildTrustedProxies(s.address, next.Server.TrustedProxies.Additional)
	s.configMu.Unlock()
	if previous != nil {
		auditIPPolicyChanges(s.db, previous.Server.Security, next.Server.Security)
	}
	if allowlistChanged {
		releaseAllowlistedTemporaryIPBlocks(s.db, next)
	}
	s.healthMu.Lock()
	s.healthValid = false
	s.healthMu.Unlock()
}

// SetConfigReloadManager exposes restart-required state in health responses.
func (s *Server) SetConfigReloadManager(manager *config.ConfigReloadManager) {
	s.configMu.Lock()
	s.configReload = manager
	s.configMu.Unlock()
	s.healthMu.Lock()
	s.healthValid = false
	s.healthMu.Unlock()
}

// Router returns the chi router
func (s *Server) Router() *chi.Mux {
	return s.router
}

// APIRoutes returns the route definitions used by the API router and its consumers.
func (s *Server) APIRoutes() []routes.Definition {
	return s.apiRoutes.Routes()
}

type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *bufferedResponse) Header() http.Header { return w.header }

func (w *bufferedResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *bufferedResponse) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(body)
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = s.markTorRequest(r)
		buffer := &bufferedResponse{header: make(http.Header)}
		defer func() {
			if recover() != nil {
				log.Printf("request panic recovered\n%s", debug.Stack())
				s.renderFallbackError(w, r, http.StatusInternalServerError)
				return
			}
			for name, values := range buffer.header {
				for _, value := range values {
					w.Header().Add(name, value)
				}
			}
			status := buffer.status
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			_, _ = w.Write(buffer.body.Bytes())
		}()
		next.ServeHTTP(buffer, r)
	})
}

func (s *Server) torResponsePrivacyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buffer := &bufferedResponse{header: w.Header().Clone()}
		next.ServeHTTP(buffer, r)
		for name, values := range buffer.header {
			w.Header().Del(name)
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		status := buffer.status
		if status == 0 {
			status = http.StatusOK
		}
		body := buffer.body.Bytes()
		if isTorRequest(r) {
			if textualResponse(buffer.header.Get("Content-Type")) {
				cfg := s.configSnapshot()
				body = rewriteClearnetHosts(body, cfg, s.torHealthSnapshot().Hostname, cfg.Server.Tor.ContactEmail)
				w.Header().Del("Content-Length")
			}
		} else if status >= http.StatusOK && status < http.StatusMultipleChoices && (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.Contains(strings.ToLower(buffer.header.Get("Content-Type")), "text/html") && strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") && !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/static/") {
			if onion := s.torHealthSnapshot().Hostname; onion != "" {
				onionURL := "http://" + onion + r.URL.EscapedPath()
				if query := redactSensitiveQuery(r.URL.RawQuery); query != "" {
					onionURL += "?" + query
				}
				w.Header().Set("Onion-Location", onionURL)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	})
}

func textualResponse(contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	return strings.HasPrefix(contentType, "text/") || strings.HasPrefix(contentType, "application/json") || strings.HasSuffix(contentType, "+json") || strings.HasPrefix(contentType, "application/xml") || strings.HasSuffix(contentType, "+xml") || strings.HasPrefix(contentType, "image/svg+xml")
}

type orderedJSONField struct {
	name  string
	value any
}

type orderedJSONObject []orderedJSONField

func (s *Server) apiTextNegotiationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		accept := r.Header.Get("Accept")
		textRepresentation := strings.HasSuffix(r.URL.Path, ".txt")
		basePath := strings.TrimSuffix(r.URL.Path, ".txt")
		if isGraphQLOrMCPPath(basePath) {
			if textRepresentation {
				writeAPITextFailure(w, http.StatusNotFound, "NOT_FOUND", "The requested representation is not available.")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		addVaryHeader(w.Header(), "Accept")
		addVaryHeader(w.Header(), "User-Agent")
		if isBinaryAPIRoute(basePath) {
			if textRepresentation {
				writeAPITextFailure(w, http.StatusNotFound, "NOT_FOUND", "The requested text representation is not available.")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		acceptsJSON := acceptsExplicit(accept, "application/json")
		acceptsText := acceptsExplicit(accept, "text/plain")
		textResponse := textRepresentation || (!acceptsJSON && (acceptsText || isNonInteractiveClient(r.UserAgent()) || isTextBrowser(r.UserAgent())))
		if !textResponse {
			if !acceptsJSON {
				request := r.Clone(r.Context())
				request.Header = r.Header.Clone()
				request.Header.Set("Accept", "application/json")
				r = request
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodHead {
			request := r.Clone(r.Context())
			request.URL = new(url.URL)
			*request.URL = *r.URL
			if textRepresentation {
				request.URL.Path = basePath
				request.URL.RawPath = ""
			}
			request.Header = r.Header.Clone()
			request.Header.Set("Accept", "application/json")
			buffer := &bufferedResponse{header: make(http.Header)}
			next.ServeHTTP(buffer, request)
			for name, values := range buffer.header {
				w.Header().Del(name)
				for _, value := range values {
					w.Header().Add(name, value)
				}
			}
			status := buffer.status
			if status == 0 {
				status = http.StatusOK
			}
			body := buffer.body.Bytes()
			contentType := strings.ToLower(buffer.header.Get("Content-Type"))
			if status >= http.StatusOK && status < http.StatusMultipleChoices && textRepresentation && !strings.Contains(contentType, "json") && !strings.HasPrefix(contentType, "text/") {
				status = http.StatusNotFound
				body = []byte("ERROR: NOT_FOUND: The requested text representation is not available.\n")
				contentType = "text/plain; charset=utf-8"
			} else if strings.Contains(contentType, "json") {
				definition, _ := s.apiRoutes.Match(request.Method, request.URL.Path)
				if serialized, ok := serializeAPITextResponse(request, status, body, definition); ok {
					body = serialized
					contentType = "text/plain; charset=utf-8"
				}
			} else if strings.HasPrefix(contentType, "text/") && len(body) > 0 && body[len(body)-1] != '\n' {
				body = append(body, '\n')
			}
			if contentType != "" {
				w.Header().Set("Content-Type", contentType)
			}
			addVaryHeader(w.Header(), "Accept")
			addVaryHeader(w.Header(), "User-Agent")
			w.Header().Del("Content-Length")
			w.Header().Del("ETag")
			w.WriteHeader(status)
			_, _ = w.Write(body)
			return
		}
		request := r.Clone(r.Context())
		request.URL = new(url.URL)
		*request.URL = *r.URL
		if textRepresentation {
			request.URL.Path = basePath
			request.URL.RawPath = ""
			request.Header = r.Header.Clone()
			request.Header.Set("Accept", "text/plain")
		}
		buffer := &bufferedResponse{header: make(http.Header)}
		next.ServeHTTP(buffer, request)
		for name, values := range buffer.header {
			w.Header().Del(name)
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		addVaryHeader(w.Header(), "Accept")
		addVaryHeader(w.Header(), "User-Agent")
		status := buffer.status
		if status == 0 {
			status = http.StatusOK
		}
		body := buffer.body.Bytes()
		contentType := strings.ToLower(buffer.header.Get("Content-Type"))
		if status >= http.StatusOK && status < http.StatusMultipleChoices && textRepresentation && !strings.Contains(contentType, "json") && !strings.HasPrefix(contentType, "text/") {
			status = http.StatusNotFound
			body = []byte("ERROR: NOT_FOUND: The requested text representation is not available.\n")
			contentType = "text/plain; charset=utf-8"
		} else if strings.Contains(contentType, "json") {
			definition, _ := s.apiRoutes.Match(request.Method, request.URL.Path)
			if serialized, ok := serializeAPITextResponse(request, status, body, definition); ok {
				body = serialized
				contentType = "text/plain; charset=utf-8"
			}
		} else if strings.HasPrefix(contentType, "text/") && len(body) > 0 && body[len(body)-1] != '\n' {
			body = append(body, '\n')
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.Header().Del("Content-Length")
		w.Header().Del("ETag")
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	})
}

func acceptsExplicit(accept, mediaType string) bool {
	for _, part := range strings.Split(accept, ",") {
		parsedType, params, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil || !strings.EqualFold(parsedType, mediaType) {
			continue
		}
		if quality, ok := params["q"]; ok {
			value, err := strconv.ParseFloat(quality, 64)
			if err != nil || value <= 0 {
				continue
			}
		}
		return true
	}
	return false
}

func isGraphQLOrMCPPath(path string) bool {
	return strings.HasSuffix(path, "/server/graphql") || strings.HasSuffix(path, "/server/mcp") || path == "/api/graphql" || path == "/api/mcp"
}

func isBinaryAPIRoute(path string) bool {
	return strings.Contains(path, "/cli/binaries/")
}

func addVaryHeader(header http.Header, name string) {
	for _, value := range header.Values("Vary") {
		for _, existing := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(existing), name) || strings.TrimSpace(existing) == "*" {
				return
			}
		}
	}
	header.Add("Vary", name)
}

func serializeAPITextResponse(r *http.Request, status int, body []byte, definition routes.Definition) ([]byte, bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	value, err := decodeOrderedJSON(decoder)
	if err != nil {
		return nil, false
	}
	object, _ := value.(orderedJSONObject)
	if status >= http.StatusBadRequest {
		code := orderedString(object, "error")
		message := orderedString(object, "message")
		if code == "" {
			code = "REQUEST_FAILED"
		}
		if message == "" {
			message = "The request could not be completed."
		}
		return []byte("ERROR: " + code + ": " + message + "\n"), true
	}
	if data, ok := object.lookup("data"); ok {
		return serializeAPITextValue(data, r.Method, object, definition), true
	}
	if _, healthResponse := object.lookup("status"); healthResponse && strings.HasSuffix(r.URL.Path, "/server/healthz") {
		var output strings.Builder
		flattenOrderedJSON(&output, object, "")
		return []byte(output.String()), true
	}
	return serializeAPITextValue(value, r.Method, object, definition), true
}

func serializeAPITextValue(value any, method string, envelope orderedJSONObject, definition routes.Definition) []byte {
	var output strings.Builder
	if values, ok := value.([]any); ok {
		fmt.Fprintf(&output, "OK: %d items found\n", len(values))
		for index, item := range values {
			if index > 0 {
				output.WriteByte('\n')
			}
			if object, ok := item.(orderedJSONObject); ok {
				flattenOrderedJSON(&output, object, "")
			} else {
				writeAPITextScalar(&output, item)
			}
		}
		return []byte(output.String())
	}
	if _, ok := value.(orderedJSONObject); !ok {
		writeAPITextScalar(&output, value)
		return []byte(output.String())
	}
	if definition.Primary != "" {
		if primary, ok := value.(orderedJSONObject).lookup(definition.Primary); ok {
			var output strings.Builder
			writeAPITextScalar(&output, primary)
			return []byte(output.String())
		}
	}
	message := orderedString(envelope, "message")
	if message == "" {
		message = definition.Message
		if message == "" {
			message = "Retrieved successfully"
			switch method {
			case http.MethodPost:
				message = "Created successfully"
			case http.MethodPut, http.MethodPatch:
				message = "Updated successfully"
			case http.MethodDelete:
				message = "Deleted successfully"
			}
		}
	}
	output.WriteString("OK: " + message + "\n")
	flattenOrderedJSON(&output, value.(orderedJSONObject), "")
	return []byte(output.String())
}

func flattenOrderedJSON(output *strings.Builder, object orderedJSONObject, prefix string) {
	for _, field := range object {
		if prefix == "" && (field.name == "ok" || field.name == "success") {
			continue
		}
		name := field.name
		if prefix != "" {
			name = prefix + "." + name
		}
		if nested, ok := field.value.(orderedJSONObject); ok {
			flattenOrderedJSON(output, nested, name)
			continue
		}
		if values, ok := field.value.([]any); ok {
			parts := make([]string, 0, len(values))
			for _, value := range values {
				if _, nested := value.(orderedJSONObject); nested {
					continue
				}
				parts = append(parts, apiTextScalar(value))
			}
			fmt.Fprintf(output, "%s: %s\n", name, strings.Join(parts, ", "))
			continue
		}
		fmt.Fprintf(output, "%s: %s\n", name, apiTextScalar(field.value))
	}
}

func decodeOrderedJSON(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delimiter {
	case '{':
		object := make(orderedJSONObject, 0)
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			value, err := decodeOrderedJSON(decoder)
			if err != nil {
				return nil, err
			}
			object = append(object, orderedJSONField{name: key.(string), value: value})
		}
		_, err := decoder.Token()
		return object, err
	case '[':
		values := make([]any, 0)
		for decoder.More() {
			value, err := decodeOrderedJSON(decoder)
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		_, err := decoder.Token()
		return values, err
	default:
		return nil, fmt.Errorf("unexpected JSON delimiter %q", delimiter)
	}
}

func (object orderedJSONObject) lookup(name string) (any, bool) {
	for _, field := range object {
		if field.name == name {
			return field.value, true
		}
	}
	return nil, false
}

func orderedString(object orderedJSONObject, name string) string {
	value, _ := object.lookup(name)
	text, _ := value.(string)
	return text
}

func writeAPITextScalar(output *strings.Builder, value any) {
	output.WriteString(apiTextScalar(value))
	output.WriteByte('\n')
}

func apiTextScalar(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case string:
		return typed
	default:
		return fmt.Sprint(typed)
	}
}

func writeAPITextFailure(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "ERROR: %s: %s\n", code, message)
}

// setupMiddleware configures middleware
func (s *Server) setupMiddleware() {
	s.router.Use(urlNormalizeMiddleware)
	s.router.Use(s.requestIDMiddleware)
	s.router.Use(s.pathSecurityMiddleware)
	s.router.Use(headOnlyMiddleware)
	s.router.Use(s.recoverMiddleware)
	s.router.Use(csrfRequestStateMiddleware)
	s.router.Use(s.healthStatsMiddleware)
	s.router.Use(trailingSlashRedirectMiddleware)
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			baseURLMiddleware(next, configBaseURL()).ServeHTTP(w, r)
		})
	})
	s.router.Use(func(next http.Handler) http.Handler {
		return withListenPort(next, s.port)
	})
	s.router.Use(s.seoRobotsMiddleware)

	// Resolve forwarding headers only when the immediate peer is trusted.
	s.router.Use(s.trustedProxyMiddleware)
	s.router.Use(s.torRequestMiddleware)
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cfg := s.configSnapshot()
			i18n.LanguageContextMiddlewareWithConfig(next, cfg.Server.I18N.DefaultLanguage, cfg.Server.I18N.AvailableLanguages).ServeHTTP(w, r)
		})
	})
	s.router.Use(s.languagePreferenceCookieMiddleware)
	s.router.Use(allowlistMiddleware)
	s.router.Use(s.ipBlockMiddleware)

	// Enforce public per-IP abuse limits after trusted proxy resolution.
	s.router.Use(rateLimitMiddlewareWithAlertAndWriter(s.db, s.cacheCounters, s.notifyAbuse, s.writeRateLimitResponse))
	// Threat lists reject known abusive clients and targets after rate budget is consumed.
	s.router.Use(s.blocklistMiddleware)
	// Country restrictions are a deny-only signal evaluated after rate limiting.
	s.router.Use(s.geoIPCountryMiddleware)
	s.router.Use(s.visitorFlashMiddleware)

	// Access logs are written to the configured access stream; successful health probes stay silent.
	s.router.Use(accessLogMiddleware)

	// Compression and request deadlines read the current validated configuration.
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			compression := s.configSnapshot().Server.Compression
			if compression.Enabled {
				middleware.Compress(compression.Level, compression.Types...)(next).ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	s.router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeTimeout, err := time.ParseDuration(s.configSnapshot().Server.Limits.WriteTimeout)
			if err != nil || writeTimeout <= 0 {
				writeTimeout = 30 * time.Second
			}
			middleware.Timeout(writeTimeout)(next).ServeHTTP(w, r)
		})
	})

	// Bound request-line and body sizes before handlers parse untrusted input.
	s.router.Use(requestSizeMiddleware)

	// CORS
	s.router.Use(s.corsMiddleware)

	// Security headers
	s.router.Use(s.securityHeadersMiddleware)
	s.router.Use(s.metricsMiddleware)

	// Bound executing handlers without queuing requests or counting idle connections.
	s.router.Use(s.requestAdmissionMiddleware)

	s.router.Use(s.torResponsePrivacyMiddleware)
	s.router.Use(s.apiTextNegotiationMiddleware)
	s.router.Use(s.formSubmissionMiddleware)
}

func urlNormalizeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for strings.Contains(r.URL.Path, "//") {
			r.URL.Path = strings.ReplaceAll(r.URL.Path, "//", "/")
		}
		next.ServeHTTP(w, r)
	})
}

// setupRoutes configures all routes
func (s *Server) setupRoutes() {
	s.apiRoutes = routes.NewRegistry()
	s.registerDebugRoutes()
	localeHandler := i18n.LocaleHandler()
	s.get("/locales/{lang}.json", http.HandlerFunc(localeHandler.ServeHTTP))

	// Static files
	s.get("/static/css/runtime.css", s.handleRuntimeCSS)
	s.get("/static/css/swagger-theme.css", s.handleSwaggerThemeCSS)
	s.get("/static/css/graphql-theme.css", s.handleGraphQLThemeCSS)
	fileServer := http.StripPrefix("/static/", http.FileServer(http.FS(staticFS)))
	staticHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stamp := s.version + "-" + s.commit
		w.Header().Set("ETag", `"`+stamp+`"`)
		if r.URL.Query().Get("v") == stamp {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	})
	s.get("/static/*", staticHandler)

	// Public routes
	s.get("/", s.handleSearchPage)
	s.get("/search", s.handleSearchPage)
	s.get("/geoip", s.handleGeoIPPage)
	s.get("/server", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/server/about", http.StatusMovedPermanently)
	})
	s.get("/healthz", s.handleRootHealth)
	s.get("/server/about", s.handleAbout)
	s.get("/server/help", s.handleHelp)
	s.get("/server/healthz", s.handleHealthFrontend)
	s.get("/server/tracking.js", s.handleTrackingScript)
	s.get("/server/privacy", s.handlePrivacy)
	s.get("/server/terms", s.handleTerms)
	s.get("/server/security", s.handleSecurityOverview)
	s.get("/server/contact", s.handleContact)
	s.router.Post("/server/contact", s.handleContact)
	s.get("/server/security/policy", s.handleSecurityPolicy)
	s.get("/server/security/thanks", s.handleSecurityThanks)
	s.get("/server/security/report/{trackingID}", s.handleSecurityReportStatus)
	s.get("/server/dpo", s.handleDPO)
	s.get("/server/help/mcp", s.handleMCPHelp)
	s.get("/server/preferences", s.handlePreferences)
	s.router.Post("/server/preferences", s.handlePreferences)
	s.router.Post("/server/consent", s.handleConsent)
	s.router.Post("/server/announcements/dismiss", s.handleAnnouncementDismiss)
	s.router.Post("/server/ccpa", s.handleCCPA)
	s.get("/server/preferences/sync", s.handlePreferenceSync)
	s.router.Post("/server/preferences/sync", s.handlePreferenceSync)
	s.get("/server/preferences/sync/import", s.handlePreferenceImport)
	s.get("/server/preferences/tokens", s.handleTokensPage)
	s.router.Post("/server/preferences/token/create", s.handleCreatePrimaryTokenPage)
	s.router.Post("/server/preferences/token/restore", s.handleRestorePrimaryTokenPage)
	s.router.Post("/server/preferences/token/forget", s.handleForgetOwnerTokenPage)
	s.router.Post("/server/preferences/token/reveal", s.handleRevealPrimaryTokenPage)
	s.router.Post("/server/preferences/token/rotate", s.handleRotatePrimaryTokenPage)
	s.router.Post("/server/preferences/token/revoke", s.handleRevokePrimaryTokenPage)
	s.router.Post("/server/preferences/tokens", s.handleCreateLinkedTokenPage)
	s.router.Post("/server/preferences/tokens/{id}/{action}", s.handleLinkedTokenPageAction)

	// PWA support
	s.get("/manifest.json", s.handleManifest)
	s.get("/favicon.ico", s.handleFavicon)
	s.get("/server/branding/logo", s.handleBrandingLogo)
	s.get("/server/branding/og-image", s.handleBrandingOGImage)
	s.get("/sitemap.xml", s.handleSitemap)
	s.get("/sitemap-{part}.xml", s.handleSitemap)
	s.get("/feed.xml", s.handleAtomFeed)
	s.get("/rss.xml", s.handleRSSFeed)
	s.get("/sw.js", s.handleServiceWorker)
	s.get("/robots.txt", s.handleRobotsTxt)
	s.get("/.well-known/security.txt", s.handleSecurityTxt)
	s.get("/.well-known/pgp-key.asc", s.handlePGPKey)
	s.get("/.well-known/llms.txt", s.handleLLMsTxt)
	s.get("/llms.txt", s.handleLLMsTxt)

	// Documentation routes
	s.get("/server/docs/swagger", s.handleSwaggerUI)
	s.get("/server/docs/graphql", s.handleGraphQLPlayground)
	s.router.Post("/server/docs/graphql", s.handleGraphQLPlayground)

	// Versioned API routes are mounted from their shared registry.
	s.registerVersionedAPIRoutes()
	s.registerMetricsRoutes()
	s.router.NotFound(s.handleNotFound)
	s.router.MethodNotAllowed(s.handleMethodNotAllowed)
}

func (s *Server) get(pattern string, handler http.HandlerFunc) {
	s.router.Get(pattern, handler)
	s.router.Head(pattern, handler)
}

func headOnlyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		writer := &headResponseWriter{ResponseWriter: w}
		next.ServeHTTP(writer, r)
		writer.finish()
	})
}

type headResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *headResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *headResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.bytes += len(body)
	return len(body), nil
}

func (w *headResponseWriter) finish() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.Header().Del("Set-Cookie")
	if w.bytes > 0 && w.Header().Get("Content-Length") == "" && w.status >= http.StatusOK && w.status != http.StatusNoContent && w.status != http.StatusNotModified {
		w.Header().Set("Content-Length", strconv.Itoa(w.bytes))
	}
	w.ResponseWriter.WriteHeader(w.status)
}

func (s *Server) configuredAPIVersionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/mcp" && r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			s.writeMCPEnvelopeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "errors.method_not_allowed")
			return
		}
		if chi.URLParam(r, "api_version") != strings.TrimPrefix(s.apiBasePath(), "/api/") {
			respondJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "NOT_FOUND", "message": i18n.T(i18n.FromContext(r.Context()), "errors.not_found", nil), "details": map[string]any{}})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleAutoDiscover(w http.ResponseWriter, r *http.Request) {
	publicURL, err := url.Parse(BuildURL(r, "/"))
	if err != nil || publicURL.Host == "" {
		respondJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "DISCOVERY_FAILED", "message": i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil), "details": map[string]any{}})
		return
	}
	origin := publicURL.Scheme + "://" + publicURL.Host
	cfg := s.configSnapshot()
	apiVersion := strings.TrimPrefix(s.apiBasePath(), "/api/")
	data := map[string]any{
		"name": projectpaths.ProjectName, "version": s.version,
		"api":  map[string]string{"current_version": apiVersion},
		"urls": s.autodiscoverOrigins(origin), "cli_versions": s.cliVersions(cfg), "cli_min_version": cfg.Server.Update.CLIMinVersion,
	}
	tor := s.torHealthSnapshot()
	if cfg.Server.Tor.Expose && tor.Enabled && tor.Status == "healthy" && tor.Hostname != "" {
		data["onion"] = tor.Hostname
	}
	i2p := s.i2pHealthSnapshot()
	if cfg.Server.I2P.Expose && i2p.Enabled && i2p.Status == "healthy" && i2p.Hostname != "" {
		data["i2p"] = i2p.Hostname
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}

func (s *Server) autodiscoverOrigins(requestOrigin string) []string {
	origins := []string{requestOrigin}
	for _, host := range strings.FieldsFunc(os.Getenv("DOMAIN"), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if origin, ok := httpsOriginForHost(host); ok {
			origins = appendUnique(origins, origin)
		}
	}
	s.corsMu.RLock()
	learned := make([]string, 0, len(s.corsLearned))
	for origin := range s.corsLearned {
		learned = append(learned, origin)
	}
	s.corsMu.RUnlock()
	sort.Strings(learned)
	for _, origin := range learned {
		origins = appendUnique(origins, origin)
	}
	return origins
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	if s.isMCPPath(r.URL.Path) && r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		s.writeMCPEnvelopeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "errors.method_not_allowed")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "NOT_FOUND", "message": i18n.T(lang, "errors.not_found", nil), "details": map[string]any{}})
		return
	}
	s.writePublicPageStatus(w, r, http.StatusNotFound, publicPage{
		Title:       i18n.T(lang, "web.error.not_found", nil),
		PageHeading: i18n.T(lang, "web.error.not_found", nil),
		Lead:        i18n.T(lang, "web.error.not_found_lead", nil),
		Paragraphs:  []string{i18n.T(lang, "web.error.not_found_action", nil)},
		Links:       []pageLink{{Label: i18n.T(lang, "web.shell.zip_search", nil), Href: "/"}},
	})
}

func (s *Server) handleMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	if s.isMCPPath(r.URL.Path) {
		w.Header().Set("Allow", http.MethodPost)
		s.writeMCPEnvelopeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "errors.method_not_allowed")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/server/tor/") {
		torControlError(w, r, http.StatusNotFound, "NOT_FOUND", i18n.T(lang, "errors.not_found", nil), nil)
		return
	}
	if allow := s.allowedMethods(r.URL.Path); allow != "" {
		w.Header().Set("Allow", allow)
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "METHOD_NOT_ALLOWED", "message": i18n.T(lang, "errors.method_not_allowed", nil), "details": map[string]any{}})
		return
	}
	s.writePublicPageStatus(w, r, http.StatusMethodNotAllowed, publicPage{
		Title:        i18n.T(lang, "errors.method_not_allowed", nil),
		PageHeading:  i18n.T(lang, "errors.method_not_allowed", nil),
		Lead:         i18n.T(lang, "web.error.method_not_allowed_lead", nil),
		SectionTitle: i18n.T(lang, "web.error.what_you_can_do", nil),
		Paragraphs:   []string{i18n.T(lang, "web.error.method_not_allowed_action", nil)},
		Links:        []pageLink{{Label: i18n.T(lang, "nav.home", nil), Href: "/"}},
	})
}

func (s *Server) allowedMethods(path string) string {
	methods := make([]string, 0, 7)
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		if s.router.Match(chi.NewRouteContext(), method, path) {
			methods = append(methods, method)
		}
	}
	return strings.Join(methods, ", ")
}

func (s *Server) isMCPPath(path string) bool {
	return path == "/mcp" || path == "/api/mcp" || path == s.apiBasePath()+"/server/mcp"
}

// corsMiddleware adds CORS headers
func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.configSnapshot().Server.CORS
		origins, disabled := s.resolvedCORSOrigins(r)
		if !disabled {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			wildcard := containsStringValue(origins, "*")
			allowed := wildcard || origin != "" && containsStringValue(origins, origin)
			if !wildcard {
				w.Header().Add("Vary", "Origin")
			}
			if wildcard {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else if allowed {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			}
			if allowed {
				w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept, X-Requested-With, Authorization, X-CSRF-Token, X-XSRF-Token, MCP-Protocol-Version, Mcp-Method, Mcp-Name")
				if !wildcard && cfg.AllowCredentials && origin != "" {
					w.Header().Set("Access-Control-Allow-Credentials", "true")
				}
				if cfg.MaxAge > 0 {
					w.Header().Set("Access-Control-Max-Age", strconv.Itoa(cfg.MaxAge))
				}
			}
		}
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) resolvedCORSOrigins(r *http.Request) ([]string, bool) {
	if isTorRequest(r) {
		address, _ := r.Context().Value(torRequestKey{}).(string)
		if address != "" {
			return []string{"http://" + address}, false
		}
	}
	cfg := s.configSnapshot().Server.CORS
	origins := make([]string, 0, len(cfg.AllowedOrigins)+4)
	if len(cfg.AllowedOrigins) == 1 && cfg.AllowedOrigins[0] == "" {
		return nil, true
	}
	origins = append(origins, cfg.AllowedOrigins...)
	for _, host := range strings.FieldsFunc(os.Getenv("DOMAIN"), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if origin, ok := httpsOriginForHost(host); ok {
			origins = appendUnique(origins, origin)
		}
	}
	if s.isTrustedPeer(r) {
		if origin, ok := httpsOriginForHost(r.Header.Get("X-Forwarded-Host")); ok {
			s.corsMu.Lock()
			_, learned := s.corsLearned[origin]
			if learned || len(s.corsLearned) < 256 {
				s.corsLearned[origin] = struct{}{}
				learned = true
			}
			s.corsMu.Unlock()
			if learned {
				origins = appendUnique(origins, origin)
			}
		}
	}
	s.corsMu.RLock()
	for origin := range s.corsLearned {
		origins = appendUnique(origins, origin)
	}
	s.corsMu.RUnlock()
	if len(origins) == 0 {
		return []string{"*"}, false
	}
	return origins, false
}

func httpsOriginForHost(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "@/\\?#*") || strings.Contains(raw, " ") {
		return "", false
	}
	raw = strings.TrimSuffix(raw, ":443")
	if strings.Contains(raw, ":") || !validFQDN(raw) {
		return "", false
	}
	return "https://" + strings.ToLower(raw), true
}

func appendUnique(values []string, value string) []string {
	if !containsStringValue(values, value) {
		return append(values, value)
	}
	return values
}

func containsStringValue(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// handleHealth returns server health status
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	response, healthy := s.buildHealthResponse()
	applyHealthBranding(&response, s.configSnapshot(), i18n.FromContext(r.Context()))
	status := http.StatusOK
	if !healthy {
		status = http.StatusServiceUnavailable
	}
	if status >= http.StatusOK && status < http.StatusMultipleChoices {
		w.Header().Set("Cache-Control", "public, max-age=60")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	addVaryHeader(w.Header(), "Accept")
	addVaryHeader(w.Header(), "User-Agent")
	addVaryHeader(w.Header(), "Accept-Language")
	if healthTextRequested(r) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_ = writeHealthText(w, response)
		return
	}
	writeHealthJSON(w, r, status, response)
}

func (s *Server) handleRootHealth(w http.ResponseWriter, r *http.Request) {
	if !s.configSnapshot().Server.Healthz.Root.Enabled {
		s.handleNotFound(w, r)
		return
	}
	s.handleHealthFrontend(w, r)
}

type healthProject struct {
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	Description string `json:"description"`
}

type healthBuild struct {
	Commit string `json:"commit"`
	Date   string `json:"date"`
}

type healthTor struct {
	Enabled  bool   `json:"enabled"`
	Running  bool   `json:"running"`
	State    string `json:"state"`
	Status   string `json:"status"`
	Hostname string `json:"hostname"`
}

type healthI2P struct {
	Enabled  bool   `json:"enabled"`
	Running  bool   `json:"running"`
	State    string `json:"state"`
	Status   string `json:"status"`
	Hostname string `json:"hostname"`
	Provider string `json:"provider"`
}

type healthFeatures struct {
	Tor      healthTor   `json:"tor"`
	I2P      healthI2P   `json:"i2p"`
	GeoIP    string      `json:"geoip"`
	Cache    healthCache `json:"cache"`
	Zipcodes bool        `json:"zipcodes"`
}

type healthCache struct {
	Fallback bool `json:"fallback"`
}

type healthChecks struct {
	Database  string              `json:"database"`
	Cache     string              `json:"cache"`
	Disk      string              `json:"disk"`
	Scheduler string              `json:"scheduler"`
	Tor       string              `json:"tor,omitempty"`
	I2P       string              `json:"i2p,omitempty"`
	Zipcodes  string              `json:"data_zipcodes"`
	Datasets  []healthCheckResult `json:"-"`
}

type healthCheckResult struct {
	Key      string
	Status   string
	Critical bool
}

type healthProbeSnapshot struct {
	Database      string
	Cache         string
	Disk          string
	Scheduler     string
	CacheFallback bool
	Stats         map[string]interface{}
	ProjectStats  []health.StatResult
	Datasets      []healthCheckResult
}

type healthStats struct {
	RequestsTotal int64               `json:"requests_total"`
	Requests24h   int64               `json:"requests_24h"`
	ActiveConns   int                 `json:"active_connections"`
	ProjectStats  []health.StatResult `json:"-"`
}

type healthResponse struct {
	Project         healthProject      `json:"project"`
	Status          string             `json:"status"`
	DegradedReasons []string           `json:"degraded_reasons,omitempty"`
	PendingRestart  bool               `json:"pending_restart,omitempty"`
	RestartReason   []string           `json:"restart_reason,omitempty"`
	Maintenance     *healthMaintenance `json:"maintenance,omitempty"`
	Version         string             `json:"version"`
	GoVersion       string             `json:"go_version"`
	Build           healthBuild        `json:"build"`
	Uptime          string             `json:"uptime"`
	Mode            string             `json:"mode"`
	DBType          string             `json:"db_type"`
	DBLocality      string             `json:"db_locality"`
	Timestamp       time.Time          `json:"timestamp"`
	UptimeDisplay   string             `json:"-"`
	Features        healthFeatures     `json:"features"`
	Checks          healthChecks       `json:"checks"`
	Stats           healthStats        `json:"stats"`
}

type healthMaintenance struct {
	Reason      string `json:"reason"`
	Message     string `json:"message"`
	Since       string `json:"since"`
	SelfHealing struct {
		Enabled     bool       `json:"enabled"`
		Exhausted   bool       `json:"exhausted"`
		Attempts    int        `json:"attempts"`
		LastAttempt *time.Time `json:"last_attempt"`
		NextAttempt *time.Time `json:"next_attempt"`
	} `json:"self_healing"`
}

func (s *Server) buildHealthResponse() (healthResponse, bool) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.shuttingDown {
		response := s.healthCached
		response.Status = "shutting_down"
		if s.healthStats != nil {
			total, requests24h, active := s.healthStats.snapshot(time.Now())
			response.Stats.RequestsTotal = int64(total)
			response.Stats.Requests24h = int64(requests24h)
			response.Stats.ActiveConns = active
		}
		response.Timestamp = time.Now().UTC().Truncate(time.Second)
		response.Uptime = compactDuration(time.Since(s.startedAt))
		response.UptimeDisplay = humanDuration(time.Since(s.startedAt))
		s.healthCachedAt = time.Now()
		s.healthCached = response
		s.healthValid = true
		return response, false
	}
	if !s.healthValid {
		response, _ := s.computeHealthResponse()
		s.healthCached = response
		s.healthValid = true
	}
	response := s.healthCached
	if s.healthStats != nil {
		total, requests24h, active := s.healthStats.snapshot(time.Now())
		response.Stats.RequestsTotal = int64(total)
		response.Stats.Requests24h = int64(requests24h)
		response.Stats.ActiveConns = active
	}
	response.Timestamp = time.Now().UTC().Truncate(time.Second)
	response.Uptime = compactDuration(time.Since(s.startedAt))
	response.UptimeDisplay = humanDuration(time.Since(s.startedAt))
	return response, response.Status == "healthy" || response.Status == "degraded" || response.Status == "restart_required"
}

// RefreshHealth runs health probes in the scheduler context. Request handlers
// only read this snapshot and the in-memory active-request counter.
func (s *Server) RefreshHealth() {
	snapshot := healthProbeSnapshot{Database: "ok", Cache: "ok", Disk: "ok", Scheduler: "ok", Stats: map[string]interface{}{}}
	probeContext, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	if err := s.db.Probe(probeContext); err != nil {
		snapshot.Database = "error"
	}
	cancel()
	statsContext, cancelStats := context.WithTimeout(context.Background(), 5*time.Second)
	stats, statsErr := s.db.GetStatsContext(statsContext)
	cancelStats()
	if statsErr == nil {
		snapshot.Stats = stats
	} else {
		snapshot.Database = "error"
	}
	if s.cacheCounters != nil {
		probeErr := s.cacheCounters.probe()
		cacheStatus, fallback := s.cacheCounters.healthState()
		snapshot.CacheFallback = fallback
		if probeErr != nil && !fallback {
			snapshot.Cache = "error"
		} else {
			snapshot.Cache = cacheStatus
		}
	}
	if probeHealthDisk(s.dataDir) != nil {
		snapshot.Disk = "error"
	}
	if s.taskScheduler == nil || !s.taskScheduler.HealthOK(time.Now()) {
		snapshot.Scheduler = "error"
	}
	for _, result := range s.healthRegistry.Results() {
		snapshot.Datasets = append(snapshot.Datasets, healthCheckResult{Key: result.Key, Status: result.Status, Critical: result.Critical})
	}
	s.healthDataMu.Lock()
	s.healthData = snapshot
	s.healthDataMu.Unlock()
	snapshot.ProjectStats = s.healthRegistry.Stats()
	s.healthDataMu.Lock()
	s.healthData = snapshot
	s.healthDataMu.Unlock()
	response, _ := s.computeHealthResponse()
	s.healthMu.Lock()
	s.healthCached = response
	s.healthCachedAt = time.Now()
	s.healthValid = true
	s.healthMu.Unlock()
}

func probeHealthDisk(dataDir string) (probeErr error) {
	file, err := os.CreateTemp(dataDir, ".healthz-probe-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() {
		if removeErr := os.Remove(name); removeErr != nil && probeErr == nil {
			probeErr = removeErr
		}
	}()
	if written, err := file.Write([]byte("healthz")); err != nil {
		_ = file.Close()
		return err
	} else if written != len("healthz") {
		_ = file.Close()
		return fmt.Errorf("health probe file write was incomplete")
	}
	if err := file.Close(); err != nil {
		return err
	}
	contents, err := os.ReadFile(name)
	if err != nil || string(contents) != "healthz" {
		return fmt.Errorf("health probe file could not be read back")
	}
	usage, err := disk.Usage(dataDir)
	if err != nil {
		return err
	}
	if usage.Free < 64*1024*1024 {
		return fmt.Errorf("insufficient free space")
	}
	return nil
}

// BeginShutdown marks health endpoints unavailable before listeners drain.
func (s *Server) BeginShutdown() {
	s.healthMu.Lock()
	s.shuttingDown = true
	if s.healthValid {
		s.healthCached.Status = "shutting_down"
		s.healthCachedAt = time.Now()
	}
	s.healthMu.Unlock()
}

// SelfHealthCheck reports an unhealthy core dependency to the built-in scheduler.
func (s *Server) SelfHealthCheck() error {
	response, healthy := s.buildHealthResponse()
	if !healthy {
		return fmt.Errorf("self-health check status is %s", response.Status)
	}
	return nil
}

func (s *Server) computeHealthResponse() (healthResponse, bool) {
	s.healthDataMu.RLock()
	probes := s.healthData
	s.healthDataMu.RUnlock()
	if probes.Database == "" {
		probes.Database = "error"
	}
	if probes.Cache == "" {
		probes.Cache = "error"
	}
	if probes.Disk == "" {
		probes.Disk = "error"
	}
	if probes.Scheduler == "" {
		probes.Scheduler = "error"
	}
	healthy := probes.Database == "ok" && probes.Disk == "ok"
	status, databaseStatus, dataStatus := "healthy", probes.Database, "error"
	if !healthy {
		status = "unhealthy"
	}
	datasets := make([]healthCheckResult, 0, len(probes.Datasets))
	for _, check := range probes.Datasets {
		if check.Key == "data_zipcodes" {
			dataStatus = check.Status
			if check.Status == "error" && check.Critical {
				healthy = false
				status = "unhealthy"
			}
			continue
		}
		datasets = append(datasets, healthCheckResult{Key: check.Key, Status: check.Status})
		if check.Status != "ok" && check.Critical {
			healthy = false
			status = "unhealthy"
		} else if check.Status != "ok" && healthy {
			status = "degraded"
		}
	}
	if dataStatus == "error" {
		healthy = false
		status = "unhealthy"
	}
	cfg := s.configSnapshot()
	branding := cfg.Server.Branding
	if branding.Title == "" {
		branding = config.DefaultConfig().Server.Branding
	}
	buildDate := s.buildDate
	if parsed, parseErr := time.Parse(time.RFC3339, buildDate); parseErr == nil {
		buildDate = parsed.UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	version := s.version
	if version == "devel" || version == "" {
		version = s.commit
		if len(version) > 7 {
			version = version[:7]
		}
		if version == "" || version == "N/A" {
			version = "devel"
		}
	}
	commit := s.commit
	if len(commit) > 7 {
		commit = commit[:7]
	}
	cacheStatus, diskStatus, schedulerStatus, cacheFallback := probes.Cache, probes.Disk, probes.Scheduler, probes.CacheFallback
	if (cacheStatus != "ok" || cacheFallback || diskStatus != "ok" || schedulerStatus != "ok") && healthy {
		status = "degraded"
	}
	if diskStatus == "error" {
		healthy = false
		status = "unhealthy"
	}
	tor := s.torHealthSnapshot()
	i2p := s.i2pHealthSnapshot()
	if tor.Enabled && tor.Status == "unavailable" && healthy {
		status = "degraded"
	}
	if i2p.Enabled && i2p.Status == "unavailable" && healthy {
		status = "degraded"
	}
	totalRequests, requests24h, activeRequests := s.healthStats.snapshot(time.Now())
	timestamp := time.Now().UTC().Truncate(time.Second)
	response := healthResponse{
		Project: healthProject{
			Name:        branding.Title,
			Tagline:     config.ResolveBrandingText(branding.Tagline, cfg.Server.I18N.DefaultLanguage, cfg.Server.I18N.DefaultLanguage),
			Description: config.ResolveBrandingText(branding.Description, cfg.Server.I18N.DefaultLanguage, cfg.Server.I18N.DefaultLanguage),
		},
		Status:        status,
		Version:       version,
		GoVersion:     runtime.Version(),
		Build:         healthBuild{Commit: commit, Date: buildDate},
		Uptime:        compactDuration(time.Since(s.startedAt)),
		UptimeDisplay: humanDuration(time.Since(s.startedAt)),
		Mode:          mode.GetAppModeString(),
		DBType:        "sqlite",
		DBLocality:    "local",
		Timestamp:     timestamp,
		Features: healthFeatures{
			Tor:      tor,
			I2P:      i2p,
			GeoIP:    "active",
			Cache:    healthCache{Fallback: cacheFallback},
			Zipcodes: dataStatus == "ok" || dataStatus == "degraded",
		},
		Checks: healthChecks{Database: databaseStatus, Cache: cacheStatus, Disk: diskStatus, Scheduler: schedulerStatus, Zipcodes: dataStatus, Datasets: datasets},
		Stats:  healthStats{RequestsTotal: int64(totalRequests), Requests24h: int64(requests24h), ActiveConns: activeRequests, ProjectStats: probes.ProjectStats},
	}
	if s.db != nil && s.db.IsRemote() {
		response.DBType = "libsql"
		response.DBLocality = "remote"
	} else if s.db == nil {
		if cfg := s.configSnapshot(); cfg != nil {
			response.DBType, response.DBLocality = databaseHealthMetadata(cfg.Server.Database.Driver, cfg.Server.Database.URL)
		}
	}
	if i2p.Enabled {
		if i2p.Status == "unavailable" {
			response.Checks.I2P = "degraded"
		} else {
			response.Checks.I2P = "ok"
		}
	}
	if tor.Enabled {
		if tor.Status == "unavailable" {
			response.Checks.Tor = "degraded"
		} else {
			response.Checks.Tor = "ok"
		}
	}
	s.configMu.RLock()
	reloadManager := s.configReload
	s.configMu.RUnlock()
	if reloadManager != nil && reloadManager.PendingRestart() {
		response.PendingRestart = true
		response.RestartReason = reloadManager.RestartSettings()
		if healthy && response.Status == "healthy" {
			response.Status = "restart_required"
		}
	}
	if response.Status == "degraded" {
		if cfg.Secrets.InvalidToken {
			response.DegradedReasons = append(response.DegradedReasons, "server_token_invalid")
		}
		if cfg.Secrets.Unavailable {
			response.DegradedReasons = append(response.DegradedReasons, "secrets_unreadable")
		}
	}
	return response, healthy
}

func applyHealthBranding(response *healthResponse, cfg *config.ServerConfig, language string) {
	response.Project.Tagline = config.ResolveBrandingText(cfg.Server.Branding.Tagline, language, cfg.Server.I18N.DefaultLanguage)
	response.Project.Description = config.ResolveBrandingText(cfg.Server.Branding.Description, language, cfg.Server.I18N.DefaultLanguage)
}

func databaseHealthMetadata(driver, databaseURL string) (string, string) {
	return DatabaseHealthMetadata(driver, databaseURL)
}

// DatabaseHealthMetadata returns only the public engine family and locality.
func DatabaseHealthMetadata(driver, databaseURL string) (string, string) {
	if config.DatabaseDriverFromURL(databaseURL) == "libsql" || config.NormalizeDatabaseDriver(driver) == "libsql" {
		return "libsql", "remote"
	}
	return "sqlite", "local"
}

func compactDuration(duration time.Duration) string {
	if duration < time.Minute {
		return fmt.Sprintf("%ds", int64(duration/time.Second))
	}
	minutes := int64(duration / time.Minute)
	days, hours := minutes/1440, minutes%1440/60
	minutes %= 60
	parts := make([]string, 0, 3)
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%dm", minutes))
	}
	return strings.Join(parts, " ")
}

func humanDuration(duration time.Duration) string {
	if duration < time.Minute {
		return "less than a minute"
	}
	minutes := int64(duration / time.Minute)
	days, hours := minutes/1440, (minutes%1440)/60
	minutes %= 60
	parts := make([]string, 0, 3)
	if days > 0 {
		unit := "days"
		if days == 1 {
			unit = "day"
		}
		parts = append(parts, fmt.Sprintf("%d %s", days, unit))
	}
	if hours > 0 {
		unit := "hours"
		if hours == 1 {
			unit = "hour"
		}
		parts = append(parts, fmt.Sprintf("%d %s", hours, unit))
	}
	if minutes > 0 {
		unit := "minutes"
		if minutes == 1 {
			unit = "minute"
		}
		parts = append(parts, fmt.Sprintf("%d %s", minutes, unit))
	}
	return strings.Join(parts, " ")
}

func writeHealthText(w io.Writer, response healthResponse) error {
	var output strings.Builder
	values := []struct {
		key   string
		value interface{}
	}{
		{"project.name", response.Project.Name},
		{"project.tagline", response.Project.Tagline},
		{"project.description", response.Project.Description},
		{"status", response.Status},
		{"version", response.Version},
		{"go_version", response.GoVersion},
		{"build.commit", response.Build.Commit},
		{"build.date", response.Build.Date},
		{"uptime", response.Uptime},
		{"mode", response.Mode},
		{"db_type", response.DBType},
		{"db_locality", response.DBLocality},
		{"timestamp", response.Timestamp.Format(time.RFC3339)},
		{"features.tor", healthFeatureText(response.Features.Tor.Status, response.Features.Tor.Hostname, "state="+response.Features.Tor.State)},
		{"features.i2p", healthFeatureText(response.Features.I2P.Status, response.Features.I2P.Hostname, "provider="+response.Features.I2P.Provider, "state="+response.Features.I2P.State)},
		{"features.geoip", response.Features.GeoIP},
		{"features.cache.fallback", enabledLabel(response.Features.Cache.Fallback)},
		{"features.zipcodes", enabledLabel(response.Features.Zipcodes)},
		{"checks.database", response.Checks.Database},
		{"checks.cache", response.Checks.Cache},
		{"checks.disk", response.Checks.Disk},
		{"checks.scheduler", response.Checks.Scheduler},
	}
	if response.Checks.Tor != "" {
		values = append(values, struct {
			key   string
			value interface{}
		}{"checks.tor", response.Checks.Tor})
	}
	if response.Checks.I2P != "" {
		values = append(values, struct {
			key   string
			value interface{}
		}{"checks.i2p", response.Checks.I2P})
	}
	values = append(values, struct {
		key   string
		value interface{}
	}{"checks.data_zipcodes", response.Checks.Zipcodes})
	for _, dataset := range response.Checks.Datasets {
		values = append(values, struct {
			key   string
			value interface{}
		}{"checks." + dataset.Key, dataset.Status})
	}
	values = append(values, []struct {
		key   string
		value interface{}
	}{
		{"stats.requests_total", response.Stats.RequestsTotal},
		{"stats.requests_24h", response.Stats.Requests24h},
		{"stats.active_connections", response.Stats.ActiveConns},
	}...)
	for _, stat := range response.Stats.ProjectStats {
		values = append(values, struct {
			key   string
			value interface{}
		}{"stats." + stat.Key, stat.Value})
	}
	for _, field := range values {
		fmt.Fprintln(&output, field.key+":", field.value)
		if field.key == "status" {
			if len(response.DegradedReasons) > 0 {
				fmt.Fprintln(&output, "degraded_reasons:", strings.Join(response.DegradedReasons, ", "))
			}
			if response.PendingRestart {
				fmt.Fprintln(&output, "pending_restart:", true)
				for _, reason := range response.RestartReason {
					fmt.Fprintln(&output, "restart_reason:", reason)
				}
			}
		}
	}
	_, err := io.WriteString(w, output.String())
	return err
}

func (s *Server) handleHealthFrontend(w http.ResponseWriter, r *http.Request) {
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "application/json") {
		s.handleHealth(w, r)
		return
	}
	if strings.Contains(accept, "text/html") {
		s.handleHealthPage(w, r)
		return
	}
	if strings.Contains(accept, "text/plain") {
		s.handleHealthFrontendText(w, r)
		return
	}
	if isOurCLIClient(r.UserAgent()) {
		s.handleHealth(w, r)
		return
	}
	if isTextBrowser(r.UserAgent()) {
		s.handleHealthPage(w, r)
		return
	}
	if isNonInteractiveClient(r.UserAgent()) {
		s.handleHealthFrontendText(w, r)
		return
	}
	s.handleHealthPage(w, r)
}

func healthTextRequested(r *http.Request) bool {
	return strings.HasSuffix(r.URL.Path, ".txt") || strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/plain") || (!strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") && isNonInteractiveClient(r.UserAgent()))
}

func (s *Server) handleHealthFrontendText(w http.ResponseWriter, r *http.Request) {
	response, healthy := s.buildHealthResponse()
	applyHealthBranding(&response, s.configSnapshot(), i18n.FromContext(r.Context()))
	if !healthy {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writeHealthFrontendText(w, r, i18n.FromContext(r.Context()), response)
}

func writeHealthFrontendText(w io.Writer, r *http.Request, lang string, response healthResponse) {
	zone := i18n.RequestTimeZone(r)
	translated := func(key string) string { return i18n.T(lang, "web.health."+key, nil) }
	checkValue := func(value string) string {
		if value == "ok" {
			return "ok"
		}
		return localizedHealthValue(lang, value)
	}
	lines := []string{
		fmt.Sprint(response.Project.Name, " - ", response.Project.Tagline), response.Project.Description,
	}
	statusRows := []healthTextRow{{Label: translated("status"), Value: localizedHealthValue(lang, response.Status)}}
	if len(response.DegradedReasons) > 0 {
		reasons := make([]string, 0, len(response.DegradedReasons))
		for _, reason := range response.DegradedReasons {
			reasons = append(reasons, healthCheckLabel(lang, reason))
		}
		statusRows = append(statusRows, healthTextRow{Label: translated("degraded_reasons"), Value: strings.Join(reasons, ", ")})
	}
	lines = append(lines, formatHealthTextRows(statusRows, "")...)
	if response.PendingRestart {
		lines = append(lines, "", translated("restart_required"))
		for _, reason := range response.RestartReason {
			lines = append(lines, "  "+reason)
		}
	}
	if response.Maintenance != nil {
		lines = append(lines, "", translated("maintenance"))
		maintenanceRows := []healthTextRow{
			{Label: translated("maintenance_reason"), Value: i18n.T(lang, "web.health.maintenance_reason_"+response.Maintenance.Reason, nil)},
			{Label: translated("maintenance_message"), Value: response.Maintenance.Message},
			{Label: translated("maintenance_since"), Value: humanTimestamp(lang, response.Maintenance.Since, zone)},
			{Label: translated("self_healing"), Value: i18n.T(lang, map[bool]string{true: "web.health.enabled", false: "web.health.disabled"}[response.Maintenance.SelfHealing.Enabled], nil)},
			{Label: translated("self_healing_exhausted"), Value: i18n.T(lang, map[bool]string{true: "web.health.enabled", false: "web.health.disabled"}[response.Maintenance.SelfHealing.Exhausted], nil)},
			{Label: translated("recovery_attempts"), Value: strconv.Itoa(response.Maintenance.SelfHealing.Attempts)},
			{Label: translated("last_attempt"), Value: healthAttemptDisplay(lang, response.Maintenance.SelfHealing.LastAttempt, zone)},
			{Label: translated("next_attempt"), Value: healthAttemptDisplay(lang, response.Maintenance.SelfHealing.NextAttempt, zone)},
		}
		lines = append(lines, formatHealthTextRows(maintenanceRows, "  ")...)
	}
	versionRows := []healthTextRow{{Label: translated("version"), Value: response.Version}}
	versionRows = append(versionRows, healthTextRow{
		Label: translated("build"), Value: response.Build.Commit + " (" + humanTimestamp(lang, response.Build.Date, zone) + ")",
	})
	versionRows = append(versionRows, healthTextRow{Label: translated("go"), Value: response.GoVersion})
	versionRows = append(versionRows, healthTextRow{Label: translated("uptime"), Value: response.UptimeDisplay})
	versionRows = append(versionRows, healthTextRow{Label: translated("mode"), Value: localizedHealthValue(lang, response.Mode)})
	versionRows = append(versionRows,
		healthTextRow{Label: translated("database_type"), Value: translated("database_" + response.DBType)},
		healthTextRow{Label: translated("database_locality"), Value: translated("database_" + response.DBLocality)},
	)
	versionRows = append(versionRows, healthTextRow{Label: translated("checked"), Value: humanTimestamp(lang, response.Timestamp.Format(time.RFC3339), zone)})
	lines = append(lines, formatHealthTextRows(versionRows, "")...)
	lines = append(lines, "", translated("features"))
	lines = append(lines, formatHealthTextRows([]healthTextRow{
		{Label: translated("tor"), Value: frontendHealthFeature(lang, response.Features.Tor.Status, response.Features.Tor.Hostname)},
		{Label: translated("i2p"), Value: frontendHealthFeature(lang, response.Features.I2P.Status, response.Features.I2P.Hostname)},
		{Label: translated("geoip"), Value: i18n.T(lang, "web.health.geoip_always_active", nil)},
		{Label: translated("cache_fallback"), Value: i18n.T(lang, map[bool]string{true: "web.health.enabled", false: "web.health.disabled"}[response.Features.Cache.Fallback], nil)},
		{Label: translated("zip_data"), Value: i18n.T(lang, map[bool]string{true: "web.health.enabled", false: "web.health.disabled"}[response.Features.Zipcodes], nil)},
	}, "  ")...)
	lines = append(lines, "", translated("checks"))
	checkRows := []healthTextRow{
		{Label: translated("database"), Value: checkValue(response.Checks.Database)},
		{Label: translated("cache"), Value: checkValue(response.Checks.Cache)},
		{Label: translated("disk"), Value: checkValue(response.Checks.Disk)},
		{Label: translated("scheduler"), Value: checkValue(response.Checks.Scheduler)},
	}
	if response.Checks.Tor != "" {
		checkRows = append(checkRows, healthTextRow{Label: translated("tor"), Value: checkValue(response.Checks.Tor)})
	}
	if response.Checks.I2P != "" {
		checkRows = append(checkRows, healthTextRow{Label: translated("i2p"), Value: checkValue(response.Checks.I2P)})
	}
	checkRows = append(checkRows, healthTextRow{Label: translated("zip_data"), Value: checkValue(response.Checks.Zipcodes)})
	for _, dataset := range response.Checks.Datasets {
		checkRows = append(checkRows, healthTextRow{Label: healthCheckLabel(lang, dataset.Key), Value: checkValue(dataset.Status)})
	}
	lines = append(lines, formatHealthTextRows(checkRows, "  ")...)
	lines = append(lines, "", translated("statistics"))
	statRows := []healthTextRow{
		{Label: translated("total_requests"), Value: commaNumber(response.Stats.RequestsTotal)},
		{Label: translated("requests_24h"), Value: commaNumber(response.Stats.Requests24h)},
		{Label: translated("active_connections"), Value: commaNumber(int64(response.Stats.ActiveConns))},
	}
	for _, stat := range response.Stats.ProjectStats {
		statRows = append(statRows, healthTextRow{Label: healthStatLabel(lang, stat.Key), Value: commaNumber(stat.Value)})
	}
	lines = append(lines, formatHealthTextRows(statRows, "  ")...)
	_, _ = io.WriteString(w, strings.Join(lines, "\n")+"\n")
}

func healthAttemptDisplay(language string, value *time.Time, zone string) string {
	if value == nil {
		return i18n.T(language, "web.health.not_available", nil)
	}
	return humanTimestamp(language, value.Format(time.RFC3339), zone)
}

type healthTextRow struct {
	Label string
	Value string
}

func formatHealthTextRows(rows []healthTextRow, indent string) []string {
	width := 0
	for _, row := range rows {
		if labelWidth := len([]rune(row.Label)); labelWidth > width {
			width = labelWidth
		}
	}
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("%s%-*s: %s", indent, width, row.Label, row.Value))
	}
	return lines
}

func frontendHealthFeature(language, status, hostname string) string {
	value := localizedHealthValue(language, status)
	if hostname != "" {
		return value + " - " + hostname
	}
	return value
}

func commaNumber(value int64) string {
	raw := strconv.FormatInt(value, 10)
	for i := len(raw) - 3; i > 0; i -= 3 {
		raw = raw[:i] + "," + raw[i:]
	}
	return raw
}

func healthFeatureText(status, hostname string, details ...string) string {
	parts := []string{status}
	if hostname != "" {
		parts = append(parts, hostname)
	}
	parts = append(parts, details...)
	return strings.Join(parts, " ")
}

func enabledLabel(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

func isOurCLIClient(userAgent string) bool {
	return strings.HasPrefix(strings.ToLower(userAgent), projectpaths.ProjectName+"-cli/")
}

func isTextBrowser(userAgent string) bool {
	userAgent = strings.ToLower(userAgent)
	for _, marker := range []string{"lynx/", "w3m/", "links ", "links/", "elinks/", "browsh/", "carbonyl/", "netsurf"} {
		if strings.Contains(userAgent, marker) {
			return true
		}
	}
	return false
}

func isHTTPTool(userAgent string) bool {
	userAgent = strings.ToLower(userAgent)
	for _, marker := range []string{
		"curl/", "wget/", "httpie/", "xh/", "hurl/", "libcurl/",
		"python-requests/", "python-urllib/", "python-httpx/", "aiohttp/", "urllib3/",
		"go-http-client/", "go-resty/", "fasthttp", "reqwest/", "ureq/", "hyper/",
		"axios/", "node-fetch/", "undici", "superagent/", "deno/", "bun/",
		"okhttp/", "apache-httpclient/", "java/", "guzzlehttp/", "libwww-perl/", "lwp-trivial/", "faraday", "dart/", "windowspowershell/",
		"postmanruntime/", "insomnia/", "bruno-runtime/", "k6/",
	} {
		if strings.Contains(userAgent, marker) {
			return true
		}
	}
	return false
}

func isNonInteractiveClient(userAgent string) bool {
	if isOurCLIClient(userAgent) || isTextBrowser(userAgent) {
		return false
	}
	return isHTTPTool(userAgent)
}

// handleManifest serves the PWA manifest
func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	stamp := s.version + "-" + s.commit
	w.Header().Set("Cache-Control", "no-cache")
	cfg := s.configSnapshot()
	language := i18n.FromContext(r.Context())
	name := strings.TrimSpace(cfg.Server.Branding.Title)
	if name == "" {
		name = config.DefaultConfig().Server.Branding.Title
	}
	base := requestBasePath(r)
	asset := func(path string) string { return assetURLForBase(base, path, stamp) }
	manifest := map[string]interface{}{
		"name":             name,
		"short_name":       "Zipcodes",
		"description":      config.ResolveBrandingText(cfg.Server.Branding.Description, language, cfg.Server.I18N.DefaultLanguage),
		"start_url":        pagePathForBase(base, "/?source=pwa"),
		"scope":            pagePathForBase(base, "/"),
		"display":          "standalone",
		"orientation":      "any",
		"background_color": "#ffffff",
		"theme_color":      "#000000",
		"categories":       []string{"utilities"},
		"icons": []map[string]string{
			{"src": asset("/static/icons/icon-72.png"), "sizes": "72x72", "type": "image/png"},
			{"src": asset("/static/icons/icon-96.png"), "sizes": "96x96", "type": "image/png"},
			{"src": asset("/static/icons/icon-128.png"), "sizes": "128x128", "type": "image/png"},
			{"src": asset("/static/icons/icon-144.png"), "sizes": "144x144", "type": "image/png"},
			{"src": asset("/static/icons/icon-152.png"), "sizes": "152x152", "type": "image/png"},
			{"src": asset("/static/icons/icon-192.png"), "sizes": "192x192", "type": "image/png"},
			{"src": asset("/static/icons/icon-384.png"), "sizes": "384x384", "type": "image/png"},
			{"src": asset("/static/icons/icon-512.png"), "sizes": "512x512", "type": "image/png"},
			{"src": asset("/static/icons/icon-maskable-192.png"), "sizes": "192x192", "type": "image/png", "purpose": "maskable"},
			{"src": asset("/static/icons/icon-maskable-512.png"), "sizes": "512x512", "type": "image/png", "purpose": "maskable"},
		},
		"shortcuts": []map[string]interface{}{
			{"name": "Preferences", "url": pagePathForBase(base, "/server/preferences?source=shortcut"), "icons": []map[string]string{{"src": asset("/static/icons/shortcut-preferences.png"), "sizes": "96x96", "type": "image/png"}}},
		},
		"screenshots": []map[string]string{
			{"src": asset("/static/screenshots/desktop.png"), "sizes": "1280x720", "type": "image/png", "form_factor": "wide"},
			{"src": asset("/static/screenshots/mobile.png"), "sizes": "750x1334", "type": "image/png", "form_factor": "narrow"},
		},
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	body = append(body, '\n')
	digest := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(digest[:]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Build", stamp)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func runtimeCSSStamp(version, commit string, settings config.WebUINotificationConfig, accent string) string {
	input := fmt.Sprintf("%s|%s|%s|%d|%d|%s", version, commit, settings.Position, settings.Duration, settings.WarningDuration, accent)
	digest := sha256.Sum256([]byte(input))
	return version + "-" + commit + "-" + hex.EncodeToString(digest[:8])
}

func (s *Server) handleRuntimeCSS(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	settings := cfg.Server.Notifications.WebUI
	blockStart, blockEnd := "auto", "var(--space-4)"
	inlineStart, inlineEnd := "auto", "var(--space-4)"
	if strings.HasPrefix(settings.Position, "top-") {
		blockStart, blockEnd = "var(--space-4)", "auto"
	}
	if strings.HasSuffix(settings.Position, "-left") {
		inlineStart, inlineEnd = "var(--space-4)", "auto"
	}
	css := fmt.Sprintf(`@layer tokens {
:root {
  --toast-duration: %ds;
  --toast-duration-warning: %ds;
  --toast-inset-block-start: %s;
  --toast-inset-block-end: %s;
  --toast-inset-inline-start: %s;
  --toast-inset-inline-end: %s;
}
`, settings.Duration, settings.WarningDuration, blockStart, blockEnd, inlineStart, inlineEnd)
	css += runtimeAccentCSS(cfg.Web.UI.Accent)
	if settings.Duration == 0 {
		css += `.toast-success .toast-progress, .toast-info .toast-progress { animation: none; }` + "\n"
	}
	if settings.WarningDuration == 0 {
		css += `.toast-warning .toast-progress { animation: none; }` + "\n"
	}
	css += "}\n"
	writeGeneratedCSS(w, r, css)
}

func (s *Server) handleSwaggerThemeCSS(w http.ResponseWriter, r *http.Request) {
	writeGeneratedCSS(w, r, swagger.ThemeCSS())
}

func (s *Server) handleGraphQLThemeCSS(w http.ResponseWriter, r *http.Request) {
	writeGeneratedCSS(w, r, graphqldocs.ThemeCSS())
}

func writeGeneratedCSS(w http.ResponseWriter, r *http.Request, css string) {
	digest := sha256.Sum256([]byte(css))
	etag := `"` + hex.EncodeToString(digest[:]) + `"`
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = io.WriteString(w, css)
}

type sitemapPage struct {
	path      string
	priority  string
	frequency string
}

func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
	pages := []sitemapPage{
		{path: "/", priority: "1.0", frequency: "daily"},
		{path: "/search", priority: "0.8", frequency: "weekly"},
		{path: "/server/about", priority: "0.8", frequency: "weekly"},
		{path: "/server/help", priority: "0.8", frequency: "weekly"},
		{path: "/server/privacy", priority: "0.8", frequency: "weekly"},
		{path: "/server/terms", priority: "0.8", frequency: "weekly"},
		{path: "/server/security", priority: "0.8", frequency: "weekly"},
		{path: "/server/security/policy", priority: "0.8", frequency: "weekly"},
		{path: "/server/security/thanks", priority: "0.8", frequency: "weekly"},
		{path: "/server/dpo", priority: "0.8", frequency: "weekly"},
		{path: "/server/docs/swagger", priority: "0.7", frequency: "weekly"},
		{path: "/server/docs/graphql", priority: "0.7", frequency: "weekly"},
	}
	cfg := s.configSnapshot()
	for _, page := range registeredPages("/server/help", cfg) {
		pages = append(pages, sitemapPage{path: page.Path, priority: "0.8", frequency: "weekly"})
	}
	publicPages := make([]sitemapPage, 0, len(pages))
	for _, page := range pages {
		if registered, ok := registeredPageDefinition(page.path, cfg); ok && registered.Parent == "/server/preferences" {
			continue
		}
		if robotsAllows(cfg.Web.Robots, page.path) {
			publicPages = append(publicPages, page)
		}
	}
	maxURLs := cfg.Server.SEO.Sitemap.MaxURLs
	if maxURLs <= 0 || maxURLs > 50000 {
		maxURLs = 50000
	}
	part := chi.URLParam(r, "part")
	if part == "" && len(publicPages) > maxURLs {
		parts := (len(publicPages) + maxURLs - 1) / maxURLs
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>`+"\n"+`<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`+"\n")
		for index := 1; index <= parts; index++ {
			_, _ = io.WriteString(w, "  <sitemap><loc>")
			_ = xml.EscapeText(w, []byte(BuildURL(r, fmt.Sprintf("/sitemap-%d.xml", index))))
			_, _ = io.WriteString(w, "</loc></sitemap>\n")
		}
		_, _ = io.WriteString(w, "</sitemapindex>\n")
		return
	}
	if part != "" {
		index, err := strconv.Atoi(part)
		if err != nil || index < 1 || len(publicPages) <= maxURLs {
			s.writeRequestError(w, r, http.StatusNotFound, "The requested page was not found.")
			return
		}
		start := (index - 1) * maxURLs
		if start >= len(publicPages) {
			s.writeRequestError(w, r, http.StatusNotFound, "The requested page was not found.")
			return
		}
		end := start + maxURLs
		if end > len(publicPages) {
			end = len(publicPages)
		}
		publicPages = publicPages[start:end]
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>`+"\n"+`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`+"\n")
	for _, page := range publicPages {
		_, _ = io.WriteString(w, "  <url><loc>")
		_ = xml.EscapeText(w, []byte(BuildURL(r, page.path)))
		_, _ = io.WriteString(w, "</loc>")
		_, _ = fmt.Fprintf(w, "<changefreq>%s</changefreq><priority>%s</priority></url>\n", page.frequency, page.priority)
	}
	_, _ = io.WriteString(w, "</urlset>\n")
}

func robotsAllows(robots config.WebRobotsConfig, path string) bool {
	for _, denied := range robots.Deny {
		denied = strings.TrimSpace(denied)
		if denied != "" && (path == denied || strings.HasSuffix(denied, "*") && strings.HasPrefix(path, strings.TrimSuffix(denied, "*"))) {
			return false
		}
	}
	if len(robots.Allow) == 0 {
		return true
	}
	for _, allowed := range robots.Allow {
		allowed = strings.TrimSpace(allowed)
		if allowed == "/" || path == allowed || strings.HasSuffix(allowed, "*") && strings.HasPrefix(path, strings.TrimSuffix(allowed, "*")) {
			return true
		}
	}
	return false
}

// handleServiceWorker serves the service worker
func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	buildID, _ := json.Marshal(s.version + "-" + s.commit)
	stamp := strings.Trim(string(buildID), `"`)
	w.Header().Set("ETag", `"`+stamp+`"`)
	if r.Header.Get("If-None-Match") == `"`+stamp+`"` {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	script := fmt.Sprintf(`const BUILD_STAMP = "%s";
const CACHE_NAME = "zipcodes-cache-%s";
const BASE_PATH = new URL(self.registration.scope).pathname.replace(/\/$/, "");
const route = (path) => BASE_PATH + path;
const APP_SHELL = [route("/static/css/common.css?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/css/components.css?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/css/public.css?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/js/app.js?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/icons/icon-192.png?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/icons/icon-512.png?v=" + encodeURIComponent(BUILD_STAMP))];
const NAV_TIMEOUT_MS = 8000;
const STRINGS_CACHE = "zipcodes-offline-strings";
const DEFAULT_STRINGS = { lang: "en", dir: "ltr", title: "Offline", heading: "You are offline", message: "This page could not be loaded and no cached copy is available. Check your connection and try again.", unavailable_title: "Unavailable", unavailable_heading: "This page could not be loaded", unavailable_message: "The site did not respond. It may be restarting; this page tries again automatically.", reload: "Reload" };
function escapeHtml(value) { return String(value).replace(/[&<>"]/g, (char) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '\"': "&quot;" }[char])); }
const VARIANT_KEY = "/__offline/current-variant";
const validVariant = (variant) => /^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/.test(variant);
const offlineKey = (variant, url) => new Request("/__offline/" + variant + url.pathname + url.search);
async function currentVariant(cache) {
  const stored = await cache.match(VARIANT_KEY);
  return stored ? stored.text() : "";
}
async function deleteOfflineCopies(cache, url) {
  const wanted = url.pathname + url.search;
  for (const key of await cache.keys()) {
    const path = new URL(key.url).pathname + new URL(key.url).search;
    if (!path.startsWith("/__offline/")) continue;
    const rest = path.slice("/__offline/".length);
    const slash = rest.indexOf("/");
    if (slash > 0 && rest.slice(slash) === wanted) await cache.delete(key);
  }
}
async function offlineFallbackResponse(requestURL) {
  let strings = DEFAULT_STRINGS;
  try {
    const cached = await (await caches.open(STRINGS_CACHE)).match("/offline-strings.json");
    if (cached) strings = Object.assign({}, DEFAULT_STRINGS, await cached.json());
  } catch (_) {}
  const targetURL = requestURL ? new URL(requestURL, self.location.origin) : new URL(route("/"), self.location.origin);
  const target = targetURL.pathname + targetURL.search;
  const offline = self.navigator.onLine === false;
  const title = offline ? strings.title : strings.unavailable_title;
  const heading = offline ? strings.heading : strings.unavailable_heading;
  const message = offline ? strings.message : strings.unavailable_message;
  const html = "<!doctype html><html lang=\"" + escapeHtml(strings.lang) + "\" dir=\"" + escapeHtml(strings.dir) + "\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"><meta name=\"color-scheme\" content=\"dark light\"><meta http-equiv=\"refresh\" content=\"10\"><title>" + escapeHtml(title) + "</title></head><body><main><h1>" + escapeHtml(heading) + "</h1><p>" + escapeHtml(message) + "</p><p><a href=\"" + escapeHtml(target) + "\">" + escapeHtml(strings.reload || strings.title) + "</a></p></main></body></html>";
  return new Response(html, { status: 503, statusText: "Service Unavailable", headers: { "Content-Type": "text/html; charset=utf-8" } });
}

async function fetchNavigation(request) {
  const deadline = Date.now() + NAV_TIMEOUT_MS;
  for (let attempt = 0; attempt < 2; attempt++) {
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw new Error("navigation timeout");
    const controller = new AbortController();
    let timeoutID;
    try {
      const network = fetch(request, { signal: controller.signal });
      const timeout = new Promise((_, reject) => {
        timeoutID = setTimeout(() => {
          controller.abort();
          reject(new Error("navigation timeout"));
        }, remaining);
      });
      return await Promise.race([network, timeout]);
    } catch (error) {
      if (attempt === 1) throw error;
    } finally {
      if (timeoutID) clearTimeout(timeoutID);
    }
  }
  throw new Error("navigation timeout");
}

self.addEventListener("install", (event) => {
  event.waitUntil(caches.open(CACHE_NAME).then(async (cache) => {
    for (const path of APP_SHELL) {
      try {
        const response = await fetch(path, { cache: "reload" });
        if (response.ok && !response.redirected) await cache.put(path, response);
      } catch (_) {}
    }
  }));
});

self.addEventListener("activate", (event) => {
  event.waitUntil((async () => {
    const keys = await caches.keys();
    await Promise.all(keys.filter((key) => key.startsWith("zipcodes-cache-") && key !== CACHE_NAME).map((key) => caches.delete(key)));
    await self.clients.claim();
  })());
});

self.addEventListener("fetch", (event) => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.method !== "GET" || url.origin !== self.location.origin || url.pathname.startsWith(route("/api/"))) return;
  if (request.mode === "navigate") {
    event.respondWith((async () => {
      try {
        const response = await fetchNavigation(request);
        try {
          const cache = await caches.open(CACHE_NAME);
          const variant = response.headers.get("X-Offline-Variant") || "";
          if (response.ok && !response.redirected && response.headers.get("X-Offline-Cache") === "public" && validVariant(variant)) {
            await cache.put(offlineKey(variant, url), response.clone());
          }
          else await deleteOfflineCopies(cache, url);
        } catch (_) {}
        return response;
      } catch (_) {
        const cache = await caches.open(CACHE_NAME);
        const variant = await currentVariant(cache);
        const cached = validVariant(variant) ? await cache.match(offlineKey(variant, url)) : null;
        return cached || await offlineFallbackResponse(request.url);
      }
    })().catch(() => offlineFallbackResponse(request.url)));
    return;
  }
  if (!url.pathname.startsWith(route("/static/"))) return;
  if (/\/static\/css\/(runtime|swagger-theme|graphql-theme)\.css$/.test(url.pathname)) {
    event.respondWith(fetch(request).then((response) => {
      if (response.ok && !response.redirected) caches.open(CACHE_NAME).then((cache) => cache.put(request, response.clone())).catch(() => {});
      return response;
    }).catch(async () => (await caches.match(request)) || new Response("", { status: 504, statusText: "Gateway Timeout" })));
    return;
  }
  event.respondWith(caches.match(request).then((cached) => cached || fetch(request).then((response) => {
    if (response.ok && !response.redirected) caches.open(CACHE_NAME).then((cache) => cache.put(request, response.clone())).catch(() => {});
    return response;
  })).catch(() => new Response("", { status: 504, statusText: "Gateway Timeout" })));
});

self.addEventListener("message", (event) => {
  if (event.data === "SKIP_WAITING" || event.data?.type === "SKIP_WAITING") self.skipWaiting();
  if (event.data?.type === "OFFLINE_VARIANT" && validVariant(event.data.variant || "")) {
    event.waitUntil(caches.open(CACHE_NAME).then((cache) => cache.put(VARIANT_KEY, new Response(event.data.variant))));
  }
});
	`, stamp, stamp)
	w.Header().Set("X-Build", s.version+"-"+s.commit)
	if _, err := io.WriteString(w, script); err != nil {
		return
	}
}

// handleRobotsTxt serves robots.txt
func (s *Server) handleRobotsTxt(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if _, err := fmt.Fprintln(w, "User-agent: *"); err != nil {
		return
	}
	for _, path := range cfg.Web.Robots.Allow {
		if _, err := fmt.Fprintf(w, "Allow: %s\n", path); err != nil {
			return
		}
	}
	for _, path := range cfg.Web.Robots.Deny {
		if _, err := fmt.Fprintf(w, "Disallow: %s\n", path); err != nil {
			return
		}
	}
	_, _ = fmt.Fprintf(w, "Sitemap: %s\n", BuildURL(r, "/sitemap.xml"))
}

// handleSecurityTxt serves security.txt
func (s *Server) handleSecurityTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	cfg := s.configSnapshot()
	if isTorRequest(r) {
		if s.contactWorkflow != nil {
			securityID := strings.Repeat("0", 16)
			if r.Method != http.MethodHead {
				securityID = s.contactWorkflow.SecurityID(time.Now())
			}
			if _, err := fmt.Fprintf(w, "Contact: %s\n", BuildURL(r, "/server/contact?security_id="+securityID)); err != nil {
				return
			}
		}
		if email := strings.TrimSpace(cfg.Server.Tor.ContactEmail); email != "" {
			if _, err := fmt.Fprintf(w, "Contact: mailto:%s\n", email); err != nil {
				return
			}
		}
		if _, err := fmt.Fprintf(w, "Expires: %s\n", time.Now().UTC().AddDate(1, 0, 0).Format(time.RFC3339)); err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "Policy: %s\n", BuildURL(r, "/server/security/policy"))
		return
	}
	reportURL := strings.TrimSpace(cfg.Web.Security.ReportURL)
	if reportURL == "" {
		reportURL = "https://github.com/apimgr/zipcodes/security/advisories/new"
	}
	if _, err := fmt.Fprintf(w, "Contact: %s\n", reportURL); err != nil {
		return
	}
	if s.configSnapshot().Server.Pages.Contact.Enabled && s.contactWorkflow != nil {
		securityID := s.contactWorkflow.SecurityID(time.Now())
		if _, err := fmt.Fprintf(w, "Contact: %s\n", BuildURL(r, "/server/contact?security_id="+securityID)); err != nil {
			return
		}
	}
	securityEmail := strings.TrimSpace(s.configSnapshot().Server.Contact.Security.Email)
	if securityEmail == "" {
		securityEmail = strings.TrimSpace(s.configSnapshot().Server.Contact.Admin.Email)
	}
	if securityEmail != "" {
		if _, err := fmt.Fprintf(w, "Contact: mailto:%s\n", securityEmail); err != nil {
			return
		}
	}
	if cfg.Web.Security.PublishPGPKey {
		if _, err := os.Stat(filepath.Join(s.configDir, "security", "pgp.pub.asc")); err == nil {
			if _, err := fmt.Fprintf(w, "Encryption: %s\n", BuildURL(r, "/.well-known/pgp-key.asc")); err != nil {
				return
			}
		}
	}
	if _, err := fmt.Fprintf(w, "Expires: %s\n", time.Now().UTC().AddDate(1, 0, 0).Format(time.RFC3339)); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "Policy: %s\n", BuildURL(r, "/server/security/policy")); err != nil {
		return
	}
	if !isOverlayHost(r) {
		if languages := securityTxtPreferredLanguages(cfg.Server.I18N); languages != "" {
			if _, err := fmt.Fprintf(w, "Preferred-Languages: %s\n", languages); err != nil {
				return
			}
		}
	}
	if _, err := fmt.Fprintf(w, "Canonical: %s\n", BuildURL(r, "/.well-known/security.txt")); err != nil {
		return
	}
}

func securityTxtPreferredLanguages(i18nConfig config.InternationalizationConfig) string {
	if len(i18nConfig.AvailableLanguages) <= 1 {
		return ""
	}
	languages := make([]string, 0, len(i18nConfig.AvailableLanguages))
	defaultLanguage := strings.TrimSpace(i18nConfig.DefaultLanguage)
	if defaultLanguage != "" {
		languages = append(languages, defaultLanguage)
	}
	for _, language := range i18nConfig.AvailableLanguages {
		language = strings.TrimSpace(language)
		if language == "" || language == defaultLanguage {
			continue
		}
		languages = append(languages, language)
	}
	return strings.Join(languages, ",")
}

func (s *Server) handlePGPKey(w http.ResponseWriter, r *http.Request) {
	if !s.configSnapshot().Web.Security.PublishPGPKey {
		http.NotFound(w, r)
		return
	}
	key, err := os.ReadFile(filepath.Join(s.configDir, "security", "pgp.pub.asc"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/pgp-keys")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(key)
}

func (s *Server) handleLLMsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	cfg := s.configSnapshot()
	projectName := cfg.Server.Branding.Title
	if projectName == "" {
		projectName = "Zipcodes API"
	}
	language := i18n.FromContext(r.Context())
	description := config.ResolveBrandingText(cfg.Server.Branding.Description, language, cfg.Server.I18N.DefaultLanguage)
	if description == "" {
		description = "US ZIP code lookup service with a server-rendered web interface and public read-only APIs."
	}
	_, _ = fmt.Fprintf(w, "# %s\n\n> %s\n\n## API\nBase URL: %s\nAuthentication: Public ZIP lookup is anonymous; MCP requires a Bearer token.\nMCP: %s (Streamable HTTP; Bearer token required)\n\n## Endpoints\n- GET %s - Health check (no auth)\n- GET %s - Server information (no auth)\n", projectName, description, BuildURL(r, s.apiBasePath()), BuildURL(r, "/mcp"), BuildURL(r, "/server/healthz"), BuildURL(r, "/server/about"))
	var endpoints []string
	for _, definition := range s.apiRoutes.Routes() {
		if !definition.Listed || definition.Internal || definition.DebugOnly || definition.Auth == "operator" || definition.Auth == "service" {
			continue
		}
		const versionPrefix = "/api/{api_version}"
		if !strings.HasPrefix(definition.Path, versionPrefix) {
			continue
		}
		path := s.apiBasePath() + strings.TrimPrefix(definition.Path, versionPrefix)
		endpoints = append(endpoints, "- "+definition.Method+" "+BuildURL(r, path)+" - "+definition.Summary)
	}
	sort.Strings(endpoints)
	for _, endpoint := range endpoints {
		_, _ = fmt.Fprintln(w, endpoint)
	}
	_, _ = fmt.Fprintf(w, "\n## Documentation\n- %s\n- %s\n\n## Capabilities\n- Search and retrieve public US ZIP code records.\n- Search by geographic radius and retrieve dataset statistics.\n- Optional GeoIP lookup returns IP-only data when its databases are unavailable.\n", BuildURL(r, "/server/docs/swagger"), BuildURL(r, "/server/docs/graphql"))
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	s.serveBrandingImage(w, r, s.configSnapshot().Server.Branding.Favicon, "favicon.ico")
}

func respondJSON(w http.ResponseWriter, status int, data interface{}) {
	if status >= http.StatusBadRequest {
		w.Header().Set("Cache-Control", "no-store")
	}
	if response, ok := data.(map[string]any); ok && status >= http.StatusBadRequest {
		if failed, ok := response["ok"].(bool); ok && !failed {
			details, ok := response["details"].(map[string]any)
			if !ok {
				details = make(map[string]any)
				if existing, exists := response["details"].(map[string]string); exists {
					for key, value := range existing {
						details[key] = value
					}
				}
			}
			if requestID := strings.TrimSpace(w.Header().Get("X-Request-ID")); validRequestUUID(requestID) {
				details["request_id"] = requestID
				response["details"] = details
			}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(data)
}

func respondError(w http.ResponseWriter, status int, message string) {
	if status >= http.StatusBadRequest {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	respondJSON(w, status, map[string]interface{}{
		"ok":      false,
		"error":   "REQUEST_FAILED",
		"message": message,
		"details": map[string]interface{}{},
	})
}
