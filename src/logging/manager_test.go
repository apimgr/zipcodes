package logging

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestConfigureConsoleKeepsLogsAvailableWithoutFiles(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	manager := ConfigureConsole(Config{Level: "info"})
	log.Print("console fallback is active")
	log.Print("Scheduler: WARN task activity is file-only")
	if err := Audit(AuditEvent{Event: "test.audit", Category: "security", ActorType: "system", Success: true}); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("audit without an authoritative file = %v, want ErrAuditUnavailable", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "console fallback is active") {
		t.Fatalf("console fallback output = %q", output.String())
	}
	if strings.Contains(output.String(), "Scheduler:") {
		t.Fatalf("scheduler activity reached fallback console: %q", output.String())
	}
}

func TestProtocolRecordsUseConfiguredRotatingStream(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Defaults: FileConfig{Rotate: "never", Keep: "none"}, Files: map[string]FileConfig{
		"protocol.tor.daemon": {Filename: "tor-current.log", Format: "text", Enabled: true, Rotate: "never", Keep: "none"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	Record("protocol.tor.daemon", []byte("Tor notice: bootstrap complete"))
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(directory, "tor-current.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(contents); got != "Tor notice: bootstrap complete\n" {
		t.Fatalf("protocol log contents = %q", got)
	}
}

func TestSchedulerActivityIsKeptOffConsole(t *testing.T) {
	var output bytes.Buffer
	manager := &Manager{console: &output, files: make(map[string]*fileWriter), level: "debug"}
	for _, message := range []string{
		"DEBUG Scheduler: task completed",
		"ERROR Scheduler: task retries exhausted",
		"Scheduler: WARN task activity is suppressed",
	} {
		if _, err := manager.Write([]byte(message)); err != nil {
			t.Fatal(err)
		}
	}
	if output.Len() != 0 {
		t.Fatalf("scheduler activity reached console: %q", output.String())
	}
	if _, err := manager.Write([]byte("WARN disk space low")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "WARN disk space low") {
		t.Fatalf("warning was not shown on console: %q", output.String())
	}
}

func TestSchedulerActivityIsFileOnlyWithPersistentLogs(t *testing.T) {
	var console bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&console)
	t.Cleanup(func() { log.SetOutput(previous) })
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Level: "debug", Files: map[string]FileConfig{
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	log.Print("Scheduler: WARN task activity is suppressed")
	log.Print("WARN ordinary application warning")
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(console.String(), "task activity is suppressed") || !strings.Contains(console.String(), "ordinary application warning") {
		t.Fatalf("console output = %q; expected only the ordinary warning", console.String())
	}
	contents, err := os.ReadFile(filepath.Join(directory, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "task activity is suppressed") || !strings.Contains(string(contents), "ordinary application warning") {
		t.Fatalf("server log = %q; expected scheduler and ordinary messages", contents)
	}
}

func TestRotateDueContextHonorsCancellation(t *testing.T) {
	manager := &Manager{files: make(map[string]*fileWriter), console: &bytes.Buffer{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := manager.RotateDueContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("RotateDueContext() = %v, want context.Canceled", err)
	}
}

func TestSafeAuditDetailsRetainsTokenPrefixButRedactsTokenValues(t *testing.T) {
	details := SafeAuditDetails(map[string]any{
		"token_prefix": "own_linked_", "token": "must-not-appear", "api_key": "key-must-not-appear",
		"nested": map[string]any{"Encryption_Key": "nested-key-must-not-appear", "safe": "retained"},
		"typed":  map[string]string{"signing_key": "typed-key-must-not-appear", "safe": "retained"},
	})
	if details["token_prefix"] != "own_linked_" {
		t.Fatalf("safe token prefix = %#v, want retained prefix", details["token_prefix"])
	}
	for _, key := range []string{"token", "api_key"} {
		if _, exists := details[key]; exists {
			t.Fatalf("sensitive %q field survived audit sanitization", key)
		}
	}
	nested, ok := details["nested"].(map[string]any)
	if !ok || nested["safe"] != "retained" {
		t.Fatalf("safe nested field was not retained: %#v", details["nested"])
	}
	if _, exists := nested["Encryption_Key"]; exists {
		t.Fatal("mixed-case nested key field survived audit sanitization")
	}
	typed, ok := details["typed"].(map[string]any)
	if !ok || typed["safe"] != "retained" {
		t.Fatalf("safe typed-map field was not retained: %#v", details["typed"])
	}
	if _, exists := typed["signing_key"]; exists {
		t.Fatal("typed nested key field survived audit sanitization")
	}
}

func TestSanitizeAuditUserAgentUsesUTF8SafeByteLimit(t *testing.T) {
	input := strings.Repeat("a", 254) + "é" + "z\n"
	got := sanitizeAuditUserAgent(input)
	if len(got) != 256 || !strings.HasSuffix(got, "é") {
		t.Fatalf("sanitized user agent length/suffix = %d/%q, want 256 bytes ending in é", len(got), got[len(got)-min(len(got), 8):])
	}
	if !utf8.ValidString(got) {
		t.Fatalf("sanitized user agent is not valid UTF-8: %q", got)
	}
}

func TestAuditRequestIdentityIsOmittedForSystemEvents(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true, IncludeUserAgent: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteAudit(AuditEvent{Event: "server.started", Category: "server", ActorType: "system", ActorIP: "192.0.2.55", UserAgent: "must-not-be-written", Success: true}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(directory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Actor map[string]string `json:"actor"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(contents), &entry); err != nil {
		t.Fatalf("decode system audit event: %v", err)
	}
	if entry.Actor["type"] != "system" || entry.Actor["ip"] != "" || entry.Actor["user_agent"] != "" || strings.Contains(string(contents), "192.0.2.55") || strings.Contains(string(contents), "must-not-be-written") {
		t.Fatalf("system audit event contains request identity: %s", contents)
	}
}

func TestFail2banSecurityLogFormatsAuthenticationAndRateLimitEvents(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit":    {Filename: "audit.log", Format: "json", Enabled: true},
		"security": {Filename: "security.log", Format: "fail2ban", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	events := []AuditEvent{
		{Event: "rate_limit_hit", Category: "security", ActorType: "anonymous", ActorIP: "203.0.113.11", Details: map[string]any{"class": "auth_failures"}, Success: false},
		{Event: "security.rate_limit_exceeded", Category: "security", ActorType: "anonymous", ActorIP: "203.0.113.12", Details: map[string]any{"limit": "write"}, Success: false},
	}
	for _, event := range events {
		if err := manager.WriteAudit(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(directory, "security.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[security] Failed authentication attempt from 203.0.113.11",
		"[security] Rate limit exceeded from 203.0.113.12",
	} {
		if !strings.Contains(string(contents), want) {
			t.Errorf("Fail2ban security log omitted %q: %s", want, contents)
		}
	}
	if strings.Contains(string(contents), `"event"`) {
		t.Fatalf("Fail2ban security log retained opaque audit JSON: %s", contents)
	}
}

func TestSecuritySyslogFormatUsesRFC5424PriorityAndFields(t *testing.T) {
	line := strings.TrimSuffix(string(formatSecurity("syslog", `{"event":"security.login_failed","severity":"error","actor":{"ip":"192.0.2.4"}}`)), "\n")
	fields := strings.SplitN(line, " ", 8)
	if len(fields) != 8 {
		t.Fatalf("RFC 5424 field count = %d, line = %q", len(fields), line)
	}
	if fields[0] != "<11>1" {
		t.Fatalf("PRI/version = %q, want <11>1 for user facility and error severity", fields[0])
	}
	if fields[1] == "" || fields[2] == "" || fields[3] != "zipcodes" || fields[4] == "" || fields[5] != "SECURITY" || fields[6] != "-" {
		t.Fatalf("RFC 5424 header fields are incomplete: %q", line)
	}
	if !strings.Contains(fields[7], `192.0.2.4`) {
		t.Fatalf("RFC 5424 MSG omitted event: %q", fields[7])
	}
	if strings.Contains(line, "\r") || strings.Contains(line, "\n") {
		t.Fatalf("syslog format contains a control line break: %q", line)
	}
}

func TestVerifyAuditFileReportsIntactAndBrokenChains(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteAudit(AuditEvent{Event: "compliance.report_generated", Category: "compliance", Success: true}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "audit.log")
	if entries, brokenLine, err := VerifyAuditFile(path); err != nil || entries != 1 || brokenLine != 0 {
		t.Fatalf("VerifyAuditFile() intact = %d, %d, %v", entries, brokenLine, err)
	}
	if err := os.WriteFile(path, []byte("not-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if entries, brokenLine, err := VerifyAuditFile(path); err != nil || entries != 1 || brokenLine != 1 {
		t.Fatalf("VerifyAuditFile() broken = %d, %d, %v", entries, brokenLine, err)
	}
}

func TestVerifyAuditFileReportsMalformedAnchorEvenWithZeroHash(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "audit.log")
	entry, err := json.Marshal(map[string]string{"prev": strings.Repeat("0", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(entry, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "audit.anchor"), []byte("malformed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if entries, brokenLine, err := VerifyAuditFile(path); err != nil || entries != 1 || brokenLine != 1 {
		t.Fatalf("VerifyAuditFile() malformed anchor = %d, %d, %v; want 1, 1, nil", entries, brokenLine, err)
	}
}

func TestConfigureSecuresExistingAuditAnchor(t *testing.T) {
	directory := t.TempDir()
	anchorPath := filepath.Join(directory, "audit.anchor")
	if err := os.WriteFile(anchorPath, []byte(strings.Repeat("0", 64)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(anchorPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("audit anchor mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestConfigureRejectsNonRegularAuditAnchor(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target")
	if err := os.WriteFile(target, []byte(strings.Repeat("0", 64)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(directory, "audit.anchor")); err != nil {
		t.Fatal(err)
	}
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err == nil {
		_ = manager.Close()
		t.Fatal("Configure accepted a symlinked audit anchor")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("symlink target mode = %04o, want unchanged 0644", info.Mode().Perm())
	}
}

func TestWriteAuditWithOperationIDIsIdempotent(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	event := AuditEvent{Event: "compliance.data_deletion_completed", Category: "compliance", TargetType: "owner", TargetID: "owner-id", Details: map[string]any{"operation_id": "operation-123"}, Success: true}
	firstID, err := manager.WriteAuditWithID(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	secondID, err := manager.WriteAuditWithID(event)
	if err != nil {
		t.Fatal(err)
	}
	if firstID == "" || secondID != firstID {
		t.Fatalf("audit IDs = %q, %q; want one stable ID", firstID, secondID)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(directory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(contents), "compliance.data_deletion_completed") != 1 {
		t.Fatalf("idempotent audit event appears more than once: %s", contents)
	}
}

func TestAuditOperationLookupIgnoresUnrelatedPrefixFiles(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close audit manager: %v", err)
		}
	}()
	decoy := `{"id":"01JHZQ8M3K5N7P9R2T4V6W8X0Y","details":{"operation_id":"operation-1"}}` + "\n"
	if err := os.WriteFile(filepath.Join(directory, "audit.log.tmp"), []byte(decoy), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := manager.WriteAuditRequiredWithID(AuditEvent{
		Event: "test.operation", Category: "server", ActorType: "system", Success: true,
		Details: map[string]any{"operation_id": "operation-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == "01JHZQ8M3K5N7P9R2T4V6W8X0Y" {
		t.Fatal("audit operation lookup accepted an unrelated prefix file")
	}
	contents, err := os.ReadFile(filepath.Join(directory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), `"event":"test.operation"`) {
		t.Fatalf("authoritative audit log lacks the required operation: %s", contents)
	}
}

func TestWriteAuditWithOperationIDSupportsGlobCharactersInFilename(t *testing.T) {
	directory := t.TempDir()
	config := Config{Files: map[string]FileConfig{
		"audit": {Filename: "events[archive].jsonl", Format: "json", Enabled: true},
	}}
	manager, err := Configure(directory, config)
	if err != nil {
		t.Fatal(err)
	}
	event := AuditEvent{
		Event: "test.operation", Category: "server", ActorType: "system", Success: true,
		Details: map[string]any{"operation_id": "operation-2"},
	}
	firstID, err := manager.WriteAuditRequiredWithID(event)
	if err != nil {
		t.Fatal(err)
	}
	secondID, err := manager.WriteAuditRequiredWithID(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if firstID != secondID {
		t.Fatalf("operation IDs = %q and %q, want an idempotent append", firstID, secondID)
	}
}

func TestWriteRequiredAuditBypassesOptionalCategoryFilter(t *testing.T) {
	manager, err := Configure(t.TempDir(), Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true, Events: map[string]bool{"security": false}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	event := AuditEvent{Event: "token.revoked", Category: "security", Details: map[string]any{"operation_id": "required-event"}, Success: true}
	if _, err := manager.WriteAuditWithID(event); !errors.Is(err, ErrAuditFiltered) {
		t.Fatalf("optional audit event error = %v, want ErrAuditFiltered", err)
	}
	if _, err := manager.WriteAuditRequiredWithID(event); err != nil {
		t.Fatalf("required audit event error = %v", err)
	}
}

func TestConfigureWritesSanitizedServerAndErrorLogs(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"server": {Filename: "server.log", Format: "text", Enabled: true},
		"error":  {Filename: "error.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	log.Printf("ERROR request failed\x1b[31m")
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string]string{
		"server.log": "ERROR request failed",
		"error.log":  `"level":"ERROR"`,
	} {
		contents, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(contents), expected) {
			t.Errorf("%s missing %q: %s", name, expected, contents)
		}
		if strings.ContainsRune(string(contents), '\x1b') {
			t.Errorf("%s contains an ANSI escape", name)
		}
	}
}

func TestReopenUsesCurrentPathForNonAuditLogs(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	log.Print("before external rotation")
	path := filepath.Join(directory, "server.log")
	rotated := path + ".rotated"
	if err := os.Rename(path, rotated); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.Reopen(); err != nil {
		t.Fatalf("Reopen() returned %v", err)
	}
	log.Print("after external rotation")
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	oldContents, err := os.ReadFile(rotated)
	if err != nil {
		t.Fatal(err)
	}
	newContents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(oldContents), "before external rotation") || strings.Contains(string(oldContents), "after external rotation") {
		t.Fatalf("rotated log contents = %q", oldContents)
	}
	if strings.Contains(string(newContents), "before external rotation") || !strings.Contains(string(newContents), "after external rotation") {
		t.Fatalf("reopened log contents = %q", newContents)
	}
}

func TestReopenRejectsAuditLogReplacementWithoutBreakingChain(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Rotate: "daily", Keep: "none", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.WriteAudit(AuditEvent{Event: "server.started", Category: "server", Success: true}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "audit.log")
	rotated := path + ".external"
	if err := os.Rename(path, rotated); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.Reopen(); err == nil {
		t.Fatal("Reopen() accepted an audit file that does not contain the current chain head")
	}
	if err := manager.WriteAudit(AuditEvent{Event: "server.stopped", Category: "server", Success: true}); err != nil {
		t.Fatalf("append after rejected reopen: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	currentContents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	oldContents, err := os.ReadFile(rotated)
	if err != nil {
		t.Fatal(err)
	}
	if len(currentContents) != 0 {
		t.Fatalf("rejected reopen wrote to replacement audit file: %q", currentContents)
	}
	if !strings.Contains(string(oldContents), "server.stopped") || !strings.Contains(string(oldContents), "security.audit_chain_broken") {
		t.Fatalf("original audit descriptor did not preserve/report the chain: %q", oldContents)
	}
	lines := strings.Split(strings.TrimSpace(string(oldContents)), "\n")
	if len(lines) != 3 {
		t.Fatalf("audit entries after rejected reopen = %d, want original, chain warning, and stop: %q", len(lines), oldContents)
	}
	var entries []struct {
		Event string `json:"event"`
		Prev  string `json:"prev"`
	}
	for _, line := range lines {
		var entry struct {
			Event string `json:"event"`
			Prev  string `json:"prev"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode audit entry: %v", err)
		}
		entries = append(entries, entry)
	}
	firstHash := sha256.Sum256([]byte(lines[0]))
	if entries[1].Event != "security.audit_chain_broken" || entries[1].Prev != hex.EncodeToString(firstHash[:]) {
		t.Fatalf("chain warning did not extend the trusted audit head: %#v", entries[1])
	}
	warningHash := sha256.Sum256([]byte(lines[1]))
	if entries[2].Prev != hex.EncodeToString(warningHash[:]) {
		t.Fatalf("post-warning audit event did not extend the chain: %#v", entries[2])
	}
}

func TestAuditLogChainsAcrossRotation(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Rotate: "daily", Keep: "none", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteAudit(AuditEvent{Event: "server.started", Category: "server", Success: true}); err != nil {
		t.Fatal(err)
	}
	writer := manager.files["audit"]
	writer.mu.Lock()
	writer.opened = writer.opened.AddDate(0, 0, -1)
	writer.mu.Unlock()
	if err := manager.WriteAudit(AuditEvent{Event: "server.stopped", Category: "server", Success: true}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	anchor, err := os.ReadFile(filepath.Join(directory, "audit.anchor"))
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(directory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(contents))), &entry); err != nil {
		t.Fatal(err)
	}
	if entry["prev"] != strings.TrimSpace(string(anchor)) {
		t.Fatalf("next entry prev = %v; anchor = %s", entry["prev"], anchor)
	}
	line := strings.TrimSpace(string(contents))
	digest := sha256.Sum256([]byte(line))
	if manager.auditPrev != hex.EncodeToString(digest[:]) {
		t.Fatal("audit head does not hash the final entry")
	}
}

func TestAuditLogChainsAcrossRotationUseConfiguredFilename(t *testing.T) {
	directory := t.TempDir()
	config := Config{Files: map[string]FileConfig{
		"audit": {Filename: "events.jsonl", Format: "json", Rotate: "daily", Keep: "none", Enabled: true},
	}}
	manager, err := Configure(directory, config)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteAudit(AuditEvent{Event: "server.started", Category: "server", Success: true}); err != nil {
		t.Fatal(err)
	}
	writer := manager.files["audit"]
	writer.mu.Lock()
	writer.opened = writer.opened.AddDate(0, 0, -1)
	writer.mu.Unlock()
	if err := manager.WriteAudit(AuditEvent{Event: "server.stopped", Category: "server", Success: true}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}

	anchorPath := filepath.Join(directory, "events.anchor")
	anchor, err := os.ReadFile(anchorPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(anchorPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("custom audit anchor permissions = %04o, want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(directory, "audit.anchor")); !os.IsNotExist(err) {
		t.Fatalf("default audit anchor exists for custom filename: %v", err)
	}
	currentPath := filepath.Join(directory, "events.jsonl")
	contents, err := os.ReadFile(currentPath)
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Prev string `json:"prev"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(contents))), &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Prev != strings.TrimSpace(string(anchor)) {
		t.Fatalf("next entry prev = %s; configured anchor = %s", entry.Prev, anchor)
	}
	count, brokenLine, err := VerifyAuditFile(currentPath)
	if err != nil || count != 1 || brokenLine != 0 {
		t.Fatalf("VerifyAuditFile(custom filename) = (%d, %d, %v), want (1, 0, nil)", count, brokenLine, err)
	}

	reopened, err := Configure(directory, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened manager: %v", err)
		}
	})
	if reopened.auditBrokenReason != "" {
		t.Fatalf("custom audit chain failed verification after reopen: %s", reopened.auditBrokenReason)
	}
}

func TestAuditLogDetectsTamperedTailAndRedactsDetails(t *testing.T) {
	directory := t.TempDir()
	manager, err := Configure(directory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Rotate: "daily", Keep: "none", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteAudit(AuditEvent{Event: "config.updated", Category: "config", ActorType: "operator", ActorID: "owner_123", Source: "cli", Success: true, Details: map[string]any{"changed_keys": []string{"server.port"}, "api_token": "never-write-this"}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "audit.log")
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	contents = []byte(strings.Replace(string(contents), "config.updated", "config.tampered", 1))
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteAudit(AuditEvent{Event: "server.started", Category: "server", Success: true}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), "never-write-this") {
		t.Fatal("sensitive audit detail was written")
	}
	if !strings.Contains(string(contents), "security.audit_chain_broken") {
		t.Fatalf("tampered tail was not reported: %s", contents)
	}
	info, err := os.Stat(filepath.Join(directory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("audit log mode = %v", info.Mode().Perm())
	}
}

func TestConfigureUsesModeSpecificAuditPermissions(t *testing.T) {
	userDirectory := t.TempDir()
	userManager, err := Configure(userDirectory, Config{Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := userManager.Close(); err != nil {
		t.Fatal(err)
	}
	userDirInfo, err := os.Stat(userDirectory)
	if err != nil {
		t.Fatal(err)
	}
	userLogInfo, err := os.Stat(filepath.Join(userDirectory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if userDirInfo.Mode().Perm() != 0o700 || userLogInfo.Mode().Perm() != 0o600 {
		t.Fatalf("user audit permissions directory=%04o file=%04o", userDirInfo.Mode().Perm(), userLogInfo.Mode().Perm())
	}

	systemDirectory := t.TempDir()
	systemManager, err := Configure(systemDirectory, Config{SystemMode: true, Files: map[string]FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := systemManager.Close(); err != nil {
		t.Fatal(err)
	}
	systemDirInfo, err := os.Stat(systemDirectory)
	if err != nil {
		t.Fatal(err)
	}
	systemLogInfo, err := os.Stat(filepath.Join(systemDirectory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if systemDirInfo.Mode().Perm() != 0o755 || systemLogInfo.Mode().Perm() != 0o600 {
		t.Fatalf("system audit permissions directory=%04o file=%04o", systemDirInfo.Mode().Perm(), systemLogInfo.Mode().Perm())
	}
}

func TestLogControlFilterRemovesTabs(t *testing.T) {
	if got := controls.ReplaceAllString("before\tbetween", ""); got != "beforebetween" {
		t.Fatalf("control filter retained or changed tab content: %q", got)
	}
	if controls.MatchString("line\nseparator") {
		t.Fatal("control filter includes the newline record separator")
	}
}

func TestCompressedAuditArchiveRetainsPrivateMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log.2026-12-02")
	if err := os.WriteFile(path, []byte("audit record\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := compressFileContext(context.Background(), path, 0o600, -1); err != nil {
		t.Fatal(err)
	}
	archive := path + ".gz"
	info, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("compressed audit mode = %04o, want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("uncompressed rotated audit file still exists: %v", err)
	}
}

func TestAuditRetentionNeverDeletesChainAnchor(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{
		"audit.anchor",
		"audit.log.2026-12-02",
		"audit.log.2026-12-02.1.gz",
		"audit.log.tmp",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("entry"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyRetentionContext(context.Background(), directory, "audit.log", "none"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"audit.anchor", "audit.log.tmp"} {
		if _, err := os.Stat(filepath.Join(directory, name)); err != nil {
			t.Errorf("retention removed non-archive %s: %v", name, err)
		}
	}
	for _, name := range []string{"audit.log.2026-12-02", "audit.log.2026-12-02.1.gz"} {
		if _, err := os.Stat(filepath.Join(directory, name)); !os.IsNotExist(err) {
			t.Errorf("retention kept rotated archive %s: err=%v", name, err)
		}
	}
}

func TestRotationPolicyParsers(t *testing.T) {
	if !rotateBySize("weekly,2MB", 2<<20) {
		t.Fatal("size threshold was not recognized")
	}
	if !rotateByTime("weekly,50MB", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("weekly boundary was not recognized")
	}
	if rotateByTime("never", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("never policy triggered")
	}
}

func TestAuditIdentifiersAreRawULIDs(t *testing.T) {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	seen := make(map[string]bool)
	for range 100 {
		id, err := auditID()
		if err != nil {
			t.Fatal(err)
		}
		if len(id) != 26 || id[0] > '7' {
			t.Fatalf("audit identifier %q is not a raw ULID", id)
		}
		for _, char := range id {
			if !strings.ContainsRune(alphabet, char) {
				t.Fatalf("audit identifier %q contains invalid character %q", id, char)
			}
		}
		if seen[id] {
			t.Fatalf("duplicate audit identifier %q", id)
		}
		seen[id] = true
	}
}

func TestRotatedLogNamesUseUTCDateAndDoNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	now := time.Date(2026, time.November, 27, 23, 59, 0, 0, time.FixedZone("west", -5*60*60))
	first, err := nextRotatedPath(path, now)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(first) != "audit.log.2026-11-28" {
		t.Fatalf("first rotation name = %q", filepath.Base(first))
	}
	if err := os.WriteFile(first, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := nextRotatedPath(path, now)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(second) != "audit.log.2026-11-28.1" {
		t.Fatalf("second rotation name = %q", filepath.Base(second))
	}
}
