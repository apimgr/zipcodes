package logging

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type FileConfig struct {
	Filename         string
	Format           string
	Rotate           string
	Keep             string
	Enabled          bool
	Compress         bool
	Custom           string
	Events           map[string]bool
	IncludeUserAgent bool
	Group            string
}

type Config struct {
	Level      string
	Defaults   FileConfig
	Files      map[string]FileConfig
	SystemMode bool
	Remote     RemoteConfig
}

type fileWriter struct {
	mu           sync.Mutex
	file         *os.File
	path         string
	format       string
	rotate       string
	keep         string
	compress     bool
	custom       string
	opened       time.Time
	bytes        int64
	mode         os.FileMode
	groupID      int
	lastHash     string
	anchor       string
	brokenReason string
	brokenLine   int
}

type Manager struct {
	mu                    sync.Mutex
	previous              *Manager
	files                 map[string]*fileWriter
	console               io.Writer
	level                 string
	done                  chan struct{}
	auditPrev             string
	auditBrokenReason     string
	auditBrokenLine       int
	auditBrokenReported   bool
	auditEvents           map[string]bool
	includeAuditUserAgent bool
	auditUnavailable      bool
	closed                bool
	remote                []remoteSink
	remoteLokiStatusValue *LokiDeliveryStatus
	remoteSecrets         []string
	remoteShutdownTimeout time.Duration
	remoteWarningMu       sync.Mutex
	remoteWarningAt       map[string]time.Time
	remoteWarnings        chan string
	remoteWarningsStop    chan struct{}
	remoteWarningsDone    chan struct{}
}

var (
	controls            = regexp.MustCompile(`[\x00-\x09\x0b\x0c\x0e-\x1f\x7f]`)
	levelPattern        = regexp.MustCompile(`(?i)(?:^|[\s\[])(DEBUG|INFO|WARN(?:ING)?|ERROR|FATAL)(?:[\]\s:]|$)`)
	protocolKindPattern = regexp.MustCompile(`^protocol\.[a-z0-9_-]+\.[a-z0-9_-]+$`)
	unsafeFilename      = regexp.MustCompile(`[\\/\x00-\x1f\x7f]`)
	defaultManagerMu    sync.RWMutex
	defaultManager      *Manager
	fallbackConsoleMu   sync.Mutex
	ErrAuditFiltered    = errors.New("audit event filtered by configuration")
	ErrAuditUnavailable = errors.New("authoritative audit log is unavailable")
)

func Configure(directory string, cfg Config) (*Manager, error) {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}
	directoryMode := os.FileMode(0o700)
	auditGroupID := -1
	if groupName := strings.TrimSpace(cfg.Files["audit"].Group); groupName != "" {
		if !cfg.SystemMode {
			log.Printf("WARN server.logs.audit.group is ignored outside system mode")
		} else if group, err := user.LookupGroup(groupName); err != nil {
			log.Printf("WARN server.logs.audit.group %q does not exist; using no audit group", groupName)
		} else if gid, err := strconv.Atoi(group.Gid); err != nil {
			log.Printf("WARN server.logs.audit.group %q has an invalid group ID; using no audit group", groupName)
		} else {
			auditGroupID = gid
		}
	}
	if cfg.SystemMode && auditGroupID >= 0 {
		directoryMode = 0o2750
		if err := os.Chown(directory, -1, auditGroupID); err != nil {
			return nil, fmt.Errorf("set audit log directory group: %w", err)
		}
	} else if cfg.SystemMode {
		directoryMode = 0o755
	}
	if err := os.Chmod(directory, directoryMode); err != nil {
		return nil, fmt.Errorf("secure log directory: %w", err)
	}
	level := strings.ToLower(cfg.Level)
	if level == "" {
		level = "info"
	}
	console := log.Writer()
	if current, ok := console.(*Manager); ok {
		console = current.console
	}
	m := &Manager{files: make(map[string]*fileWriter), console: console, level: level, done: make(chan struct{}), remoteSecrets: append([]string(nil), cfg.Remote.Secrets...), remoteShutdownTimeout: boundedShutdownTimeout(cfg.Remote.ShutdownTimeout), remoteWarningAt: make(map[string]time.Time)}
	m.startRemoteWarningWorker()
	kinds := []string{"access", "server", "error", "audit", "security", "debug"}
	protocolKinds := make([]string, 0)
	for kind := range cfg.Files {
		if strings.HasPrefix(kind, "protocol.") {
			protocolKinds = append(protocolKinds, kind)
		}
	}
	sort.Strings(protocolKinds)
	kinds = append(kinds, protocolKinds...)
	for _, kind := range kinds {
		fileCfg, ok := cfg.Files[kind]
		if !ok || !fileCfg.Enabled {
			continue
		}
		if fileCfg.Filename == "" {
			fileCfg.Filename = kind + ".log"
		}
		if filepath.Base(fileCfg.Filename) != fileCfg.Filename || fileCfg.Filename == "." || fileCfg.Filename == ".." || unsafeFilename.MatchString(fileCfg.Filename) {
			_ = m.Close()
			return nil, fmt.Errorf("log filename for %s must be a basename", kind)
		}
		if strings.HasPrefix(kind, "protocol.") && !protocolKindPattern.MatchString(kind) {
			_ = m.Close()
			return nil, fmt.Errorf("invalid protocol log kind %q", kind)
		}
		if fileCfg.Format == "" {
			fileCfg.Format = cfg.Defaults.Format
		}
		if fileCfg.Rotate == "" {
			fileCfg.Rotate = cfg.Defaults.Rotate
		}
		if fileCfg.Keep == "" {
			fileCfg.Keep = cfg.Defaults.Keep
		}
		if fileCfg.Custom == "" {
			fileCfg.Custom = cfg.Defaults.Custom
		}
		if fileCfg.Rotate == "" {
			fileCfg.Rotate = "weekly,50MB"
		}
		if fileCfg.Keep == "" {
			fileCfg.Keep = "none"
		}
		path := filepath.Join(directory, fileCfg.Filename)
		mode, groupID := os.FileMode(0o640), -1
		if kind == "audit" {
			groupID = auditGroupID
			if !cfg.SystemMode || auditGroupID < 0 {
				mode = 0o600
			}
		}
		f, err := openFile(path, mode, groupID)
		if err != nil {
			_ = m.Close()
			return nil, fmt.Errorf("open %s log: %w", kind, err)
		}
		info, _ := f.Stat()
		m.files[kind] = &fileWriter{file: f, path: path, format: fileCfg.Format, rotate: fileCfg.Rotate, keep: fileCfg.Keep, compress: fileCfg.Compress, custom: fileCfg.Custom, opened: time.Now().UTC(), bytes: info.Size(), mode: mode, groupID: groupID}
		if kind == "audit" {
			m.auditEvents = fileCfg.Events
			m.includeAuditUserAgent = fileCfg.IncludeUserAgent
			m.files[kind].anchor = auditAnchorPath(directory, fileCfg.Filename)
			if err := secureAuditAnchor(m.files[kind].anchor); err != nil {
				_ = m.Close()
				return nil, fmt.Errorf("secure audit anchor: %w", err)
			}
			m.auditPrev, m.auditBrokenReason, m.auditBrokenLine = verifyAuditFile(path, m.files[kind].anchor)
			m.files[kind].lastHash = m.auditPrev
		}
	}
	m.configureRemote(cfg.Remote)
	log.SetOutput(m)
	defaultManagerMu.Lock()
	m.previous = defaultManager
	defaultManager = m
	defaultManagerMu.Unlock()
	if m.auditBrokenReason != "" {
		m.mu.Lock()
		m.auditBrokenReported = true
		if writer := m.files["audit"]; writer != nil {
			_, auditErr := m.appendAuditLocked(writer, AuditEvent{Event: "security.audit_chain_broken", Category: "security", Severity: "critical", ActorType: "system", Details: map[string]any{"file": filepath.Base(writer.path), "line": m.auditBrokenLine, "reason": m.auditBrokenReason}, Success: false})
			m.mu.Unlock()
			if auditErr != nil {
				_ = m.Close()
				return nil, fmt.Errorf("record audit chain verification failure: %w", auditErr)
			}
		} else {
			m.mu.Unlock()
		}
	}
	go m.rotationLoop()
	return m, nil
}

// ConfigureConsole installs a manager that keeps process logs on the existing
// console writer when the configured log directory cannot be used.
func ConfigureConsole(cfg Config) *Manager {
	console := log.Writer()
	if current, ok := console.(*Manager); ok {
		console = current.console
	}
	level := strings.ToLower(cfg.Level)
	if level == "" {
		level = "info"
	}
	manager := &Manager{files: make(map[string]*fileWriter), console: console, level: level, done: make(chan struct{}), auditUnavailable: true, remoteSecrets: append([]string(nil), cfg.Remote.Secrets...), remoteShutdownTimeout: boundedShutdownTimeout(cfg.Remote.ShutdownTimeout), remoteWarningAt: make(map[string]time.Time)}
	manager.startRemoteWarningWorker()
	manager.configureRemote(cfg.Remote)
	defaultManagerMu.Lock()
	manager.previous = defaultManager
	defaultManager = manager
	defaultManagerMu.Unlock()
	log.SetOutput(manager)
	return manager
}

func Event(kind, format string, args ...any) {
	defaultManagerMu.RLock()
	manager := defaultManager
	defaultManagerMu.RUnlock()
	if manager != nil {
		_ = manager.WriteEvent(kind, format, args...)
	}
}

func Record(kind string, line []byte) {
	defaultManagerMu.RLock()
	manager := defaultManager
	defaultManagerMu.RUnlock()
	if manager != nil {
		_ = manager.WriteRecord(kind, line)
	}
}

func openFile(path string, mode os.FileMode, groupID int) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, mode)
	if err != nil {
		return nil, err
	}
	if groupID >= 0 {
		if err := file.Chown(-1, groupID); err != nil {
			_ = file.Close()
			return nil, err
		}
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func (m *Manager) Write(data []byte) (int, error) {
	consoleData := append([]byte(nil), data...)
	if len(consoleData) == 0 || consoleData[len(consoleData)-1] != '\n' {
		consoleData = append(consoleData, '\n')
	}
	clean := []byte(asciiText(controls.ReplaceAllString(flattenLine(string(data)), "")) + "\n")
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return len(data), nil
	}
	if !strings.Contains(string(clean), "Scheduler:") {
		_, _ = m.console.Write(consoleData)
	}
	level := messageLevel(string(clean))
	if !belowLevel(level, m.level) {
		if server := m.files["server"]; server != nil {
			if err := server.write(formatMessage(server.format, level, string(clean))); err != nil {
				return 0, err
			}
		}
	}
	if level == "ERROR" || level == "FATAL" {
		if errors := m.files["error"]; errors != nil {
			if err := errors.write(formatMessage(errors.format, level, string(clean))); err != nil {
				return 0, err
			}
		}
	}
	if debug := m.files["debug"]; debug != nil && level == "DEBUG" {
		if err := debug.write(formatMessage(debug.format, level, string(clean))); err != nil {
			return 0, err
		}
	}
	isSecurity := strings.Contains(strings.ToLower(string(clean)), "security.") || strings.Contains(strings.ToLower(string(clean)), "security_event")
	if isSecurity {
		if security := m.files["security"]; security != nil {
			if err := security.write(formatSecurity(security.format, string(clean))); err != nil {
				return 0, err
			}
		}
	}
	kind := "server"
	switch level {
	case "ERROR", "FATAL":
		kind = "error"
	case "DEBUG":
		kind = "debug"
	}
	if isSecurity {
		kind = "security"
	}
	m.enqueueRemoteLocked(kind, strings.TrimSuffix(string(clean), "\n"), level)
	return len(data), nil
}

// WriteConsole writes interactive output through the active logger's output
// lock without recording it in any log file. Before logging is configured, it
// serializes direct writes to stdout with other fallback console writes.
func WriteConsole(data []byte) (int, error) {
	defaultManagerMu.RLock()
	manager := defaultManager
	if manager != nil {
		manager.mu.Lock()
		defaultManagerMu.RUnlock()
		defer manager.mu.Unlock()
		if manager.closed {
			return writeFallbackConsole(data)
		}
		return os.Stdout.Write(data)
	}
	defaultManagerMu.RUnlock()
	return writeFallbackConsole(data)
}

func writeFallbackConsole(data []byte) (int, error) {
	fallbackConsoleMu.Lock()
	defer fallbackConsoleMu.Unlock()
	return os.Stdout.Write(data)
}

func (m *Manager) WriteEvent(kind, format string, args ...any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	writer := m.files[kind]
	message := fmt.Sprintf(format, args...)
	var err error
	if writer != nil {
		err = writer.write(formatMessage(writer.format, messageLevel(message), message))
	}
	if err == nil {
		m.enqueueRemoteLocked(kind, message, messageLevel(message))
	}
	return err
}

func (m *Manager) WriteRecord(kind string, line []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	writer := m.files[kind]
	clean := []byte(asciiText(controls.ReplaceAllString(flattenLine(string(line)), "")) + "\n")
	var err error
	if writer != nil {
		err = writer.write(clean)
	}
	if err == nil {
		m.enqueueRemoteLocked(kind, strings.TrimSuffix(string(clean), "\n"), messageLevel(string(clean)))
	}
	return err
}

func (m *Manager) RotateDue() error {
	return m.RotateDueContext(context.Background())
}

func (m *Manager) RotateDueContext(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := lockMutexContext(ctx, &m.mu); err != nil {
		return err
	}
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	var first error
	brokenReason, brokenFile, brokenLine := "", "", 0
	now := time.Now().UTC()
	for _, file := range m.files {
		if err := lockMutexContext(ctx, &file.mu); err != nil {
			first = err
			break
		}
		if err := ctx.Err(); err != nil {
			file.mu.Unlock()
			first = err
			break
		}
		if rotateByTime(file.rotate, file.opened, now) || rotateBySize(file.rotate, file.bytes) {
			if err := file.rotateFileContext(ctx); err != nil && first == nil {
				first = err
			}
		}
		if file.anchor != "" && file.brokenReason != "" {
			brokenReason, brokenLine = file.brokenReason, file.brokenLine
			brokenFile = filepath.Base(file.path)
			file.brokenReason, file.brokenLine = "", 0
		}
		file.mu.Unlock()
	}
	m.mu.Unlock()
	if brokenReason != "" && ctx.Err() == nil {
		if err := m.WriteAudit(AuditEvent{Event: "security.audit_chain_broken", Category: "security", Severity: "critical", ActorType: "system", Details: map[string]any{"file": brokenFile, "line": brokenLine, "reason": brokenReason}, Success: false}); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func lockMutexContext(ctx context.Context, mutex *sync.Mutex) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if mutex.TryLock() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

type AuditEvent struct {
	Event      string
	Category   string
	Severity   string
	ActorType  string
	ActorID    string
	ActorIP    string
	TargetType string
	TargetID   string
	Details    map[string]any
	Source     string
	UserAgent  string
	Success    bool
}

func Audit(event AuditEvent) error {
	_, err := AuditWithID(event)
	if errors.Is(err, ErrAuditFiltered) {
		return nil
	}
	return err
}

// AuditWithID appends an audit entry and returns its ULID identifier.
func AuditWithID(event AuditEvent) (string, error) {
	defaultManagerMu.RLock()
	manager := defaultManager
	defaultManagerMu.RUnlock()
	if manager == nil {
		return "", ErrAuditUnavailable
	}
	return manager.WriteAuditWithID(event)
}

// AuditRequiredWithID appends a mandatory event even when optional audit
// category filtering is configured off.
func AuditRequiredWithID(event AuditEvent) (string, error) {
	defaultManagerMu.RLock()
	manager := defaultManager
	defaultManagerMu.RUnlock()
	if manager == nil {
		return "", ErrAuditUnavailable
	}
	return manager.WriteAuditRequiredWithID(event)
}

func (m *Manager) WriteAudit(event AuditEvent) error {
	_, err := m.WriteAuditWithID(event)
	if errors.Is(err, ErrAuditFiltered) {
		return nil
	}
	return err
}

// WriteAuditWithID appends an audit entry and returns its ULID identifier.
func (m *Manager) WriteAuditWithID(event AuditEvent) (string, error) {
	return m.writeAuditWithID(event, false)
}

// WriteAuditRequiredWithID bypasses optional category filtering for a
// contractually required audit event.
func (m *Manager) WriteAuditRequiredWithID(event AuditEvent) (string, error) {
	return m.writeAuditWithID(event, true)
}

func (m *Manager) writeAuditWithID(event AuditEvent, required bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	writer := m.files["audit"]
	if writer == nil {
		if m.auditUnavailable {
			return "", ErrAuditUnavailable
		}
		return "", ErrAuditFiltered
	}
	if !required && !m.auditEventEnabled(event.Category) {
		return "", ErrAuditFiltered
	}
	if operationID, ok := event.Details["operation_id"].(string); ok && operationID != "" {
		if existingID, found, err := findAuditOperation(writer.path, operationID); err != nil {
			return "", err
		} else if found {
			return existingID, nil
		}
	}
	actualHead, brokenReason, brokenLine := verifyAuditFile(writer.path, writer.anchor)
	if writer.brokenReason != "" {
		brokenReason, brokenLine = writer.brokenReason, writer.brokenLine
		writer.brokenReason, writer.brokenLine = "", 0
	}
	if brokenReason == "" && actualHead != m.auditPrev {
		brokenReason = "anchor_mismatch"
		brokenLine = auditLineCount(writer.path)
	}
	if brokenReason != "" {
		if !m.auditBrokenReported {
			m.auditBrokenReported = true
			if _, err := m.appendAuditLocked(writer, AuditEvent{Event: "security.audit_chain_broken", Category: "security", Severity: "critical", ActorType: "system", Details: map[string]any{"file": filepath.Base(writer.path), "line": brokenLine, "reason": brokenReason}, Success: false}); err != nil {
				return "", err
			}
		}
	}
	id, err := m.appendAuditLocked(writer, event)
	if err != nil {
		return "", err
	}
	if writer.brokenReason != "" {
		reason, line := writer.brokenReason, writer.brokenLine
		writer.brokenReason, writer.brokenLine = "", 0
		if !m.auditBrokenReported {
			m.auditBrokenReported = true
			if _, err := m.appendAuditLocked(writer, AuditEvent{Event: "security.audit_chain_broken", Category: "security", Severity: "critical", ActorType: "system", Details: map[string]any{"file": filepath.Base(writer.path), "line": line, "reason": reason}, Success: false}); err != nil {
				return "", err
			}
		}
	}
	return id, nil
}

func findAuditOperation(path, operationID string) (string, bool, error) {
	directory := filepath.Dir(path)
	entries, err := os.ReadDir(directory)
	if err != nil {
		return "", false, err
	}
	basename := filepath.Base(path)
	for _, entry := range entries {
		if entry.Name() != basename && !isRotatedLogName(entry.Name(), basename) {
			continue
		}
		name := filepath.Join(directory, entry.Name())
		info, err := os.Lstat(name)
		if err != nil {
			return "", false, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		file, err := os.Open(name)
		if err != nil {
			return "", false, err
		}
		var reader io.Reader = file
		var compressed *gzip.Reader
		if strings.HasSuffix(name, ".gz") {
			compressed, err = gzip.NewReader(file)
			if err != nil {
				_ = file.Close()
				return "", false, err
			}
			reader = compressed
		}
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			var entry struct {
				ID      string         `json:"id"`
				Details map[string]any `json:"details"`
			}
			if json.Unmarshal(scanner.Bytes(), &entry) != nil {
				continue
			}
			if value, ok := entry.Details["operation_id"].(string); ok && value == operationID {
				if compressed != nil {
					_ = compressed.Close()
				}
				if err := file.Close(); err != nil {
					return "", false, err
				}
				return entry.ID, true, nil
			}
		}
		scanErr := scanner.Err()
		if compressed != nil {
			scanErr = errors.Join(scanErr, compressed.Close())
		}
		closeErr := file.Close()
		if err := errors.Join(scanErr, closeErr); err != nil {
			return "", false, err
		}
	}
	return "", false, nil
}

func (m *Manager) appendAuditLocked(writer *fileWriter, event AuditEvent) (string, error) {
	if event.ActorType == "" {
		event.ActorType = "system"
	}
	if event.Severity == "" {
		event.Severity = "info"
		if !event.Success {
			event.Severity = "warn"
		}
	}
	actor := map[string]string{"type": event.ActorType}
	if event.ActorID != "" && event.ActorType != "system" && event.ActorType != "anonymous" {
		actor["id"] = event.ActorID
	}
	if event.ActorIP != "" && event.ActorType != "system" {
		actor["ip"] = event.ActorIP
	}
	if m.includeAuditUserAgent && event.UserAgent != "" && event.ActorType != "system" {
		actor["user_agent"] = sanitizeAuditUserAgent(event.UserAgent)
	}
	id, err := auditID()
	if err != nil {
		return "", err
	}
	if event.Details == nil {
		event.Details = make(map[string]any)
	}
	event.Details["audit_id"] = id
	entry := map[string]any{
		"id": id, "time": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"event": event.Event, "category": event.Category, "severity": event.Severity,
		"actor": actor, "result": "success", "prev": m.auditPrev,
	}
	if !event.Success {
		entry["result"] = "failure"
	}
	if event.TargetType != "" || event.TargetID != "" {
		entry["target"] = map[string]string{"type": event.TargetType, "id": event.TargetID}
	}
	if details := safeDetails(event.Details); len(details) > 0 {
		entry["details"] = details
	}
	if event.Source != "" {
		entry["source"] = event.Source
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return "", err
	}
	line = []byte(asciiText(string(line)))
	if err := writer.write(append(line, '\n')); err != nil {
		return "", err
	}
	if err := writer.file.Sync(); err != nil {
		return "", err
	}
	digest := sha256.Sum256(line)
	m.auditPrev = hex.EncodeToString(digest[:])
	writer.lastHash = m.auditPrev
	isSecurityEvent := event.Category == "security" || strings.HasPrefix(event.Event, "security.") || strings.HasPrefix(event.Event, "auth.")
	if isSecurityEvent {
		if security := m.files["security"]; security != nil {
			if err := security.write(formatSecurity(security.format, string(line))); err != nil {
				m.remoteLocalWarning("security log mirror failed after authoritative audit append")
			}
		}
	}
	m.enqueueRemoteLocked("audit", string(line), strings.ToUpper(event.Severity))
	if isSecurityEvent {
		m.enqueueRemoteLocked("security", string(line), strings.ToUpper(event.Severity))
	}
	return id, nil
}

func sanitizeAuditUserAgent(value string) string {
	value = strings.ToValidUTF8(controls.ReplaceAllString(value, ""), "")
	if len(value) > 256 {
		value = value[:256]
		for !utf8.ValidString(value) {
			value = value[:len(value)-1]
		}
	}
	return value
}

func (m *Manager) auditEventEnabled(category string) bool {
	if len(m.auditEvents) == 0 {
		return true
	}
	switch category {
	case "config", "configuration":
		return m.auditEvents["configuration"]
	case "security", "authentication", "auth":
		return m.auditEvents["security"]
	case "backup":
		return m.auditEvents["backup"]
	case "server", "scheduler", "update", "ssl", "geoip":
		return m.auditEvents["server"]
	default:
		return true
	}
}

func safeDetails(details map[string]any) map[string]any {
	clean := make(map[string]any, len(details))
	for key, value := range details {
		if safeKey(key) {
			clean[key] = safeAuditValue(value)
		}
	}
	return clean
}

// SafeAuditDetails returns a copy of audit details with sensitive fields removed recursively.
func SafeAuditDetails(details map[string]any) map[string]any {
	return safeDetails(details)
}

func safeAuditValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return safeDetails(typed)
	case map[string]string:
		clean := make(map[string]any, len(typed))
		for key, item := range typed {
			if safeKey(key) {
				clean[key] = item
			}
		}
		return clean
	case []any:
		clean := make([]any, len(typed))
		for index, item := range typed {
			clean[index] = safeAuditValue(item)
		}
		return clean
	case []map[string]any:
		clean := make([]any, len(typed))
		for index, item := range typed {
			clean[index] = safeDetails(item)
		}
		return clean
	case []map[string]string:
		clean := make([]any, len(typed))
		for index, item := range typed {
			clean[index] = safeAuditValue(item)
		}
		return clean
	default:
		return value
	}
}

func safeKey(key string) bool {
	lower := strings.ToLower(key)
	if lower == "token_prefix" {
		return true
	}
	for _, blocked := range []string{"token", "password", "secret", "key", "private", "email", "body", "credential"} {
		if strings.Contains(lower, blocked) {
			return false
		}
	}
	return true
}

func auditID() (string, error) {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	var entropy [10]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", fmt.Errorf("generate audit ULID entropy: %w", err)
	}
	value := new(big.Int).SetUint64(uint64(time.Now().UnixMilli()))
	value.Lsh(value, 80)
	value.Or(value, new(big.Int).SetBytes(entropy[:]))
	base := big.NewInt(32)
	mod := new(big.Int)
	encoded := make([]byte, 26)
	for i := len(encoded) - 1; i >= 0; i-- {
		value.DivMod(value, base, mod)
		encoded[i] = alphabet[mod.Int64()]
	}
	return string(encoded), nil
}

func verifyAuditFile(path, anchorPath string) (string, string, int) {
	anchor := strings.Repeat("0", 64)
	anchorInfo, anchorStatErr := os.Lstat(anchorPath)
	hasAnchor := anchorStatErr == nil
	anchorMalformed := anchorStatErr != nil && !errors.Is(anchorStatErr, os.ErrNotExist)
	if hasAnchor {
		if !anchorInfo.Mode().IsRegular() {
			anchorMalformed = true
		} else if data, err := os.ReadFile(anchorPath); err != nil {
			anchorMalformed = true
		} else {
			anchorText := strings.TrimSpace(string(data))
			decoded, decodeErr := hex.DecodeString(anchorText)
			if len(anchorText) != 64 || decodeErr != nil || strings.ToLower(anchorText) != anchorText {
				anchorMalformed = true
			} else {
				anchor = hex.EncodeToString(decoded)
			}
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		if anchorMalformed {
			return anchor, "anchor_mismatch", 0
		}
		return anchor, "", 0
	}
	previous := anchor
	brokenReported := anchorMalformed
	brokenReason := ""
	brokenLine := 0
	if anchorMalformed {
		brokenReason = "anchor_mismatch"
		brokenLine = 1
	}
	first := true
	for index, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		lineNumber := index + 1
		var entry struct {
			Prev string `json:"prev"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Prev != previous {
			if !brokenReported {
				reason := "anchor_mismatch"
				if first && !hasAnchor && entry.Prev != strings.Repeat("0", 64) {
					reason = "anchor_missing"
				}
				brokenReported = true
				brokenReason = reason
				brokenLine = lineNumber
			}
			digest := sha256.Sum256([]byte(line))
			previous = hex.EncodeToString(digest[:])
			first = false
			continue
		}
		digest := sha256.Sum256([]byte(line))
		previous = hex.EncodeToString(digest[:])
		first = false
	}
	return previous, brokenReason, brokenLine
}

// VerifyAuditFile reports the number of entries and the first broken chain line.
func VerifyAuditFile(path string) (int, int, error) {
	if path == "" || filepath.Base(path) == "." || filepath.Base(path) == ".." {
		return 0, 0, errors.New("audit path must name a log file")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, 0, errors.New("audit path is not a regular file")
	}
	_, reason, line := verifyAuditFile(path, auditAnchorPath(filepath.Dir(path), filepath.Base(path)))
	if reason != "" {
		return auditLineCount(path), line, nil
	}
	return auditLineCount(path), 0, nil
}

func auditAnchorPath(directory, filename string) string {
	filename = filepath.Base(filename)
	stem := strings.TrimSuffix(filename, filepath.Ext(filename))
	if stem == "" {
		stem = filename
	}
	return filepath.Join(directory, stem+".anchor")
}

func secureAuditAnchor(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("audit anchor is not a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		return os.Chmod(path, 0o600)
	}
	return nil
}

func auditLineCount(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "\n")
}

func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	close(m.done)
	var first error
	for _, writer := range m.files {
		if err := writer.file.Close(); err != nil && first == nil {
			first = err
		}
	}
	m.mu.Unlock()
	shutdownDeadline := time.Now().Add(m.remoteShutdownTimeout)
	for _, sink := range m.remote {
		remaining := time.Until(shutdownDeadline)
		if remaining <= 0 {
			remaining = 0
		}
		sink.close(remaining)
	}
	if m.remoteWarningsStop != nil {
		close(m.remoteWarningsStop)
		remaining := time.Until(shutdownDeadline)
		if remaining > 0 {
			select {
			case <-m.remoteWarningsDone:
			case <-time.After(remaining):
			}
		}
	}
	defaultManagerMu.Lock()
	if defaultManager == m {
		previousManager := m.previous
		if previousManager != nil {
			previousManager.mu.Lock()
			closed := previousManager.closed
			nextManager := previousManager.previous
			previousManager.mu.Unlock()
			for closed && previousManager != nil {
				previousManager = nextManager
				if previousManager == nil {
					break
				}
				previousManager.mu.Lock()
				closed = previousManager.closed
				nextManager = previousManager.previous
				previousManager.mu.Unlock()
			}
		}
		defaultManager = previousManager
	}
	previous := defaultManager
	defaultManagerMu.Unlock()
	if current, ok := log.Writer().(*Manager); ok && current == m {
		if previous != nil {
			log.SetOutput(previous)
		} else {
			log.SetOutput(m.console)
		}
	}
	return first
}

// Reopen closes and replaces each active log descriptor with the file at its configured path.
// The active audit file must still verify to the manager's in-memory head; external
// replacement or truncation of authoritative audit data is rejected.
func (m *Manager) Reopen() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("log manager is closed")
	}
	type replacement struct {
		file  *os.File
		bytes int64
	}
	opened := make(map[string]replacement, len(m.files))
	closeOpened := func() {
		for _, item := range opened {
			_ = item.file.Close()
		}
	}
	for kind, writer := range m.files {
		if kind == "audit" {
			if _, err := os.Lstat(writer.path); err != nil {
				closeOpened()
				return fmt.Errorf("reopen authoritative audit log: %w", err)
			}
		}
		file, err := openFile(writer.path, writer.mode, writer.groupID)
		if err != nil {
			closeOpened()
			return fmt.Errorf("reopen %s log: %w", kind, err)
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			closeOpened()
			return fmt.Errorf("inspect reopened %s log: %w", kind, err)
		}
		opened[kind] = replacement{file: file, bytes: info.Size()}
		if kind == "audit" {
			head, reason, line := verifyAuditFile(writer.path, writer.anchor)
			if reason != "" || head != m.auditPrev {
				closeOpened()
				if reason == "" {
					reason = "audit_head_changed"
				}
				return fmt.Errorf("reopen authoritative audit log: integrity check failed (%s, line %d)", reason, line)
			}
		}
	}
	var first error
	for kind, writer := range m.files {
		item := opened[kind]
		writer.mu.Lock()
		previous := writer.file
		writer.file = item.file
		writer.opened = time.Now().UTC()
		writer.bytes = item.bytes
		writer.mu.Unlock()
		if err := previous.Close(); err != nil && first == nil {
			first = fmt.Errorf("close previous %s log after reopen: %w", kind, err)
		}
	}
	return first
}

func (f *fileWriter) write(line []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rotateByTime(f.rotate, f.opened, time.Now().UTC()) || rotateBySize(f.rotate, f.bytes+int64(len(line))) {
		if err := f.rotateFile(); err != nil {
			return err
		}
	}
	n, err := f.file.Write(line)
	f.bytes += int64(n)
	return err
}

func (m *Manager) rotationLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-m.done:
			return
		case now := <-ticker.C:
			m.mu.Lock()
			brokenReason, brokenFile, brokenLine := "", "", 0
			var rotationErr error
			for _, file := range m.files {
				file.mu.Lock()
				if rotateByTime(file.rotate, file.opened, now.UTC()) {
					if err := file.rotateFile(); err != nil && rotationErr == nil {
						rotationErr = err
					}
				}
				if file.anchor != "" && file.brokenReason != "" {
					brokenReason, brokenLine = file.brokenReason, file.brokenLine
					brokenFile = filepath.Base(file.path)
					file.brokenReason, file.brokenLine = "", 0
				}
				file.mu.Unlock()
			}
			m.mu.Unlock()
			if rotationErr != nil {
				_ = m.WriteEvent("server", "ERROR scheduled log rotation failed: %v", rotationErr)
				_ = m.WriteEvent("error", "ERROR scheduled log rotation failed: %v", rotationErr)
			}
			if brokenReason != "" {
				_ = m.WriteAudit(AuditEvent{Event: "security.audit_chain_broken", Category: "security", Severity: "critical", ActorType: "system", Details: map[string]any{"file": brokenFile, "line": brokenLine, "reason": brokenReason}, Success: false})
			}
		}
	}
}

func (f *fileWriter) rotateFile() error {
	return f.rotateFileContext(context.Background())
}

func (f *fileWriter) rotateFileContext(ctx context.Context) (rotateErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	previous := f.file
	defer func() {
		if rotateErr != nil && f.file == previous {
			if reopened, err := openFile(f.path, f.mode, f.groupID); err == nil {
				info, _ := reopened.Stat()
				f.file, f.opened = reopened, time.Now().UTC()
				if info != nil {
					f.bytes = info.Size()
				}
			}
		}
	}()
	if _, err := f.file.Write([]byte{}); err != nil {
		return err
	}
	if err := f.file.Sync(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.file.Close(); err != nil {
		return err
	}
	if f.anchor != "" {
		actualHead, reason, line := verifyAuditFile(f.path, f.anchor)
		if reason != "" || actualHead != f.lastHash {
			f.brokenReason = reason
			if f.brokenReason == "" {
				f.brokenReason = "anchor_mismatch"
			}
			f.brokenLine = line
			if f.brokenLine == 0 {
				f.brokenLine = auditLineCount(f.path)
			}
		}
		if err := writePrivateFile(f.anchor, []byte(f.lastHash+"\n")); err != nil {
			return err
		}
	}
	rotated, err := nextRotatedPath(f.path, time.Now().UTC())
	if err != nil {
		return err
	}
	if err := os.Rename(f.path, rotated); err != nil && !os.IsNotExist(err) {
		return err
	}
	if f.compress && f.keep != "none" {
		if err := compressFileContext(ctx, rotated, f.mode, f.groupID); err != nil {
			return err
		}
	}
	if err := applyRetentionContext(ctx, filepath.Dir(f.path), filepath.Base(f.path), f.keep); err != nil {
		return err
	}
	next, err := openFile(f.path, f.mode, f.groupID)
	if err != nil {
		return err
	}
	f.file, f.opened, f.bytes = next, time.Now().UTC(), 0
	return nil
}

func nextRotatedPath(path string, now time.Time) (string, error) {
	date := now.UTC().Format("2006-01-02")
	for sequence := 0; ; sequence++ {
		name := path + "." + date
		if sequence > 0 {
			name += "." + strconv.Itoa(sequence)
		}
		if _, err := os.Lstat(name); os.IsNotExist(err) {
			return name, nil
		} else if err != nil {
			return "", err
		}
	}
}

func writePrivateFile(path string, data []byte) error {
	temp := path + ".tmp"
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(temp)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(temp)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(temp)
		return err
	}
	if err := os.Chmod(temp, 0o600); err != nil {
		_ = os.Remove(temp)
		return err
	}
	return os.Rename(temp, path)
}

func formatMessage(format, level, message string) []byte {
	message = asciiText(controls.ReplaceAllString(flattenLine(message), ""))
	if format == "json" {
		b, _ := json.Marshal(map[string]string{"time": time.Now().UTC().Format(time.RFC3339Nano), "level": level, "msg": message})
		return append([]byte(asciiText(string(b))), '\n')
	}
	if format == "" || format == "text" {
		return []byte(fmt.Sprintf("%s [%s] %s\n", time.Now().Format(time.RFC3339), level, message))
	}
	return []byte(asciiText(message) + "\n")
}

func formatSecurity(format, message string) []byte {
	message = asciiText(controls.ReplaceAllString(flattenLine(message), ""))
	timeText := time.Now().Format(time.RFC3339)
	if format == "fail2ban" {
		if fail2banMessage, ok := fail2banAuditMessage(message); ok {
			return []byte(fmt.Sprintf("%s [security] %s\n", timeText, fail2banMessage))
		}
	}
	if format == "json" {
		line, _ := json.Marshal(map[string]string{"time": time.Now().UTC().Format(time.RFC3339Nano), "event": message})
		return append([]byte(asciiText(string(line))), '\n')
	}
	switch format {
	case "syslog":
		level := messageLevel(message)
		var event struct {
			Severity string `json:"severity"`
		}
		if json.Unmarshal([]byte(message), &event) == nil && event.Severity != "" {
			level = strings.ToUpper(event.Severity)
		}
		line := formatRFC5424(1, remoteEvent{kind: "security", line: message, level: level, at: time.Now().UTC()}, "zipcodes")
		return []byte(line + "\n")
	case "cef":
		return []byte(fmt.Sprintf("CEF:0|Zipcodes|Zipcodes|1|security|Security Event|5|msg=%s\n", escapeCEF(asciiText(message))))
	case "text":
		return []byte(fmt.Sprintf("%s [security] %s\n", timeText, asciiText(message)))
	default:
		return []byte(fmt.Sprintf("%s [security] %s\n", timeText, asciiText(message)))
	}
}

func fail2banAuditMessage(message string) (string, bool) {
	var entry struct {
		Event string `json:"event"`
		Actor struct {
			IP string `json:"ip"`
		} `json:"actor"`
		Details struct {
			Class string `json:"class"`
		} `json:"details"`
	}
	if err := json.Unmarshal([]byte(message), &entry); err != nil || net.ParseIP(entry.Actor.IP) == nil {
		return "", false
	}
	switch {
	case entry.Event == "security.rate_limit_exceeded":
		return "Rate limit exceeded from " + entry.Actor.IP, true
	case entry.Event == "rate_limit_hit" && entry.Details.Class == "auth_failures":
		return "Failed authentication attempt from " + entry.Actor.IP, true
	default:
		return "", false
	}
}

func flattenLine(value string) string {
	value = strings.TrimRight(value, "\r\n")
	value = strings.ReplaceAll(value, "\r", " ")
	return strings.ReplaceAll(value, "\n", " ")
}

func escapeCEF(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "=", "\\=")
	return strings.ReplaceAll(value, "|", "\\|")
}

func asciiText(value string) string {
	return strings.Map(func(r rune) rune {
		if r > 0x7e {
			return '?'
		}
		return r
	}, value)
}

func belowLevel(messageLevel, configured string) bool {
	weight := map[string]int{"debug": 0, "info": 1, "warn": 2, "error": 3}
	current, ok := weight[strings.ToLower(messageLevel)]
	if !ok {
		current = 1
	}
	threshold, ok := weight[strings.ToLower(configured)]
	if !ok {
		threshold = 1
	}
	return current < threshold
}

func messageLevel(message string) string {
	if match := levelPattern.FindStringSubmatch(message); len(match) > 1 {
		level := strings.ToUpper(match[1])
		if level == "WARNING" {
			return "WARN"
		}
		return level
	}
	lower := strings.ToLower(message)
	if strings.Contains(lower, "panic") || strings.Contains(lower, "failed") || strings.Contains(lower, "error:") {
		return "ERROR"
	}
	if strings.Contains(lower, "warning") {
		return "WARN"
	}
	return "INFO"
}

func rotateBySize(policy string, size int64) bool {
	for _, item := range strings.Split(policy, ",") {
		item = strings.TrimSpace(strings.ToUpper(item))
		multiplier := int64(1)
		if strings.HasSuffix(item, "GB") {
			multiplier, item = 1<<30, strings.TrimSuffix(item, "GB")
		} else if strings.HasSuffix(item, "MB") {
			multiplier, item = 1<<20, strings.TrimSuffix(item, "MB")
		}
		if n, err := strconv.ParseInt(item, 10, 64); err == nil && n > 0 && size >= n*multiplier {
			return true
		}
	}
	return false
}

func rotateByTime(policy string, opened, now time.Time) bool {
	for _, item := range strings.Split(policy, ",") {
		switch strings.TrimSpace(strings.ToLower(item)) {
		case "daily":
			if opened.YearDay() != now.YearDay() || opened.Year() != now.Year() {
				return true
			}
		case "weekly":
			openedYear, openedWeek := opened.ISOWeek()
			nowYear, nowWeek := now.ISOWeek()
			if openedYear != nowYear || openedWeek != nowWeek {
				return true
			}
		case "monthly":
			if opened.Month() != now.Month() || opened.Year() != now.Year() {
				return true
			}
		case "yearly":
			if opened.Year() != now.Year() {
				return true
			}
		}
	}
	return false
}

func compressFileContext(ctx context.Context, path string, mode os.FileMode, groupID int) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(path+".gz", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if groupID >= 0 {
		if err := out.Chown(-1, groupID); err != nil {
			_ = out.Close()
			_ = os.Remove(path + ".gz")
			return err
		}
	}
	if err := out.Chmod(mode); err != nil {
		_ = out.Close()
		_ = os.Remove(path + ".gz")
		return err
	}
	zw := gzip.NewWriter(out)
	_, copyErr := io.Copy(zw, contextReader{ctx: ctx, reader: in})
	if copyErr == nil {
		copyErr = ctx.Err()
	}
	if copyErr != nil {
		_ = zw.Close()
		_ = out.Close()
		_ = os.Remove(path + ".gz")
		return copyErr
	}
	closeErr := zw.Close()
	outErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if outErr != nil {
		return outErr
	}
	return os.Remove(path)
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}

func applyRetentionContext(ctx context.Context, directory, basename, policy string) error {
	policy = strings.ToLower(strings.TrimSpace(policy))
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	type candidate struct {
		path string
		mod  time.Time
	}
	var candidates []candidate
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if isRotatedLogName(name, basename) {
			info, statErr := entry.Info()
			if statErr == nil {
				candidates = append(candidates, candidate{filepath.Join(directory, name), info.ModTime()})
			}
		}
	}
	if policy == "none" {
		for _, candidate := range candidates {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := os.Remove(candidate.path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	}
	cutoff := time.Time{}
	count := -1
	if n, parseErr := strconv.Atoi(policy); parseErr == nil {
		count = n
	} else if schedule, value, ok := strings.Cut(policy, ":"); ok {
		n, parseErr := strconv.Atoi(value)
		if parseErr == nil && n >= 0 {
			switch schedule {
			case "weekly":
				cutoff = time.Now().AddDate(0, 0, -7*n)
			case "monthly":
				cutoff = time.Now().AddDate(0, -n, 0)
			}
		}
	} else if len(policy) > 1 {
		n, parseErr := strconv.Atoi(policy[:len(policy)-1])
		if parseErr == nil {
			switch policy[len(policy)-1] {
			case 'd':
				cutoff = time.Now().AddDate(0, 0, -n)
			case 'w':
				cutoff = time.Now().AddDate(0, 0, -7*n)
			case 'm':
				cutoff = time.Now().AddDate(0, -n, 0)
			}
		}
	}
	if policy == "forever" {
		return nil
	}
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !cutoff.IsZero() && candidate.mod.Before(cutoff) {
			if err := os.Remove(candidate.path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	if count >= 0 {
		for len(candidates) > count {
			oldest := 0
			for i := range candidates {
				if candidates[i].mod.Before(candidates[oldest].mod) {
					oldest = i
				}
			}
			if err := os.Remove(candidates[oldest].path); err != nil && !os.IsNotExist(err) {
				return err
			}
			candidates = append(candidates[:oldest], candidates[oldest+1:]...)
		}
	}
	return nil
}

func isRotatedLogName(name, basename string) bool {
	if !strings.HasPrefix(name, basename+".") {
		return false
	}
	suffix := strings.TrimPrefix(name, basename+".")
	suffix = strings.TrimSuffix(suffix, ".gz")
	parts := strings.Split(suffix, ".")
	if len(parts) < 1 || len(parts) > 2 {
		return false
	}
	date, err := time.Parse("2006-01-02", parts[0])
	if err != nil || date.Format("2006-01-02") != parts[0] {
		return false
	}
	if len(parts) == 1 {
		return true
	}
	sequence, err := strconv.Atoi(parts[1])
	return err == nil && sequence > 0 && strconv.Itoa(sequence) == parts[1]
}

var _ io.Writer = (*Manager)(nil)
