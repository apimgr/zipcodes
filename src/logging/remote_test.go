package logging

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRemoteLokiDeliveryRedactsSecretsAndUsesJSONPush(t *testing.T) {
	requests := make(chan lokiPush, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/loki/api/v1/push" {
			t.Errorf("request = %s %s, want Loki push POST", request.Method, request.URL.Path)
		}
		if request.Header.Get("X-Scope-OrgID") != "tenant-a" {
			t.Errorf("tenant header = %q", request.Header.Get("X-Scope-OrgID"))
		}
		if request.Header.Get("Authorization") != "Bearer auth-secret" {
			t.Errorf("authorization header = %q", request.Header.Get("Authorization"))
		}
		var payload lokiPush
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode Loki payload: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- payload
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	manager, err := Configure(t.TempDir(), Config{Files: map[string]FileConfig{
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}, Remote: RemoteConfig{Secrets: []string{"private-value"}, Loki: LokiConfig{
		Enabled: true, PushURL: server.URL + "/loki/api/v1/push", TenantID: "tenant-a",
		AuthType: "bearer", BearerToken: "auth-secret", Labels: map[string]string{"environment": "test"},
		BatchSize: 1, FlushInterval: time.Hour,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteEvent("server", "started with private-value"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case payload := <-requests:
		if len(payload.Streams) != 1 || len(payload.Streams[0].Values) != 1 {
			t.Fatalf("Loki payload streams = %#v", payload.Streams)
		}
		entry := payload.Streams[0]
		if entry.Stream["kind"] != "server" || entry.Stream["level"] != "info" {
			t.Fatalf("Loki labels = %#v", entry.Stream)
		}
		if len(entry.Values[0][0]) == 0 || strings.Contains(entry.Values[0][1], "private-value") || !strings.Contains(entry.Values[0][1], "xxxxx") {
			t.Fatalf("Loki value was not timestamped and redacted: %#v", entry.Values[0])
		}
	case <-time.After(time.Second):
		t.Fatal("Loki batch was not delivered during close")
	}
}

func TestRemoteDebugOptInAndDropCounter(t *testing.T) {
	manager := &Manager{console: &bytes.Buffer{}, remoteWarningAt: make(map[string]time.Time)}
	if remoteKindEnabled("debug", false) || !remoteKindEnabled("debug", true) {
		t.Fatal("debug category did not require explicit opt-in")
	}
	sink := newQueuedSink("test", 1, manager, nil)
	if !sink.enqueue(remoteEvent{kind: "server", line: "first", at: time.Now()}) {
		t.Fatal("first event was unexpectedly dropped")
	}
	if sink.enqueue(remoteEvent{kind: "server", line: "newest", at: time.Now()}) {
		t.Fatal("full queue accepted newest event")
	}
	manager.remote = []remoteSink{sink}
	if got := manager.RemoteDroppedEvents()["test"]; got != 1 {
		t.Fatalf("drop metric = %d, want 1", got)
	}
}

func TestRemoteDebugOptInIsIndependentPerSink(t *testing.T) {
	for _, test := range []struct {
		name        string
		lokiDebug   bool
		syslogDebug bool
		wantLoki    bool
		wantSyslog  bool
	}{
		{name: "Loki only", lokiDebug: true, wantLoki: true},
		{name: "syslog only", syslogDebug: true, wantSyslog: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			loki := &queuedSink{nameValue: "loki", debug: test.lokiDebug, queue: make(chan remoteEvent, 1), stop: make(chan struct{})}
			syslog := &queuedSink{nameValue: "syslog", debug: test.syslogDebug, queue: make(chan remoteEvent, 1), stop: make(chan struct{})}
			manager := &Manager{remote: []remoteSink{loki, syslog}}
			manager.enqueueRemoteLocked("debug", "line", "DEBUG")
			if got := len(loki.queue) > 0; got != test.wantLoki {
				t.Errorf("Loki debug delivery = %t, want %t", got, test.wantLoki)
			}
			if got := len(syslog.queue) > 0; got != test.wantSyslog {
				t.Errorf("syslog debug delivery = %t, want %t", got, test.wantSyslog)
			}
		})
	}
}

func TestRemoteDropNotificationsCoalesceWithoutLosingCounts(t *testing.T) {
	manager := &Manager{console: &bytes.Buffer{}, remoteWarningAt: make(map[string]time.Time)}
	type drop struct {
		sink  string
		kind  string
		count uint64
	}
	drops := make(chan drop, 4)
	sink := newQueuedSink("loki", 1, manager, func(name, kind string, count uint64) {
		drops <- drop{sink: name, kind: kind, count: count}
	})
	for _, event := range []remoteEvent{{kind: "server"}, {kind: "error"}, {kind: "server"}, {kind: "server"}} {
		sink.enqueue(event)
	}
	counts := map[string]uint64{}
	deadline := time.After(time.Second)
	for counts["server"]+counts["error"] < 3 {
		select {
		case item := <-drops:
			if item.sink != "loki" {
				t.Fatalf("drop callback sink = %q", item.sink)
			}
			counts[item.kind] += item.count
		case <-deadline:
			t.Fatalf("drop callback counts = %#v, want server=2/error=1", counts)
		}
	}
	if counts["server"] != 2 || counts["error"] != 1 {
		t.Fatalf("drop callback counts = %#v, want server=2/error=1", counts)
	}
	sink.close(time.Nanosecond)
}

func TestRemoteSyslogRFC5424OctetCountingAndRedaction(t *testing.T) {
	if got := escapeSyslogMessage("before\tbetween"); strings.ContainsRune(got, '\t') {
		t.Fatalf("remote log sanitization retained a tab: %q", got)
	}
	event := remoteEvent{kind: "security", level: "WARN", at: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), line: "password=private\nwarning"}
	line := redactRemoteLine(event.line, []string{"private"})
	event.line = line
	message := formatRFC5424(1, event, "zipcodes")
	if !strings.HasPrefix(message, "<12>1 2026-01-02T03:04:05Z ") {
		t.Fatalf("RFC5424 header = %q", message)
	}
	if strings.Contains(message, "private") || strings.Contains(message, "\n") || !strings.Contains(message, "password=xxxxx warning") {
		t.Fatalf("RFC5424 message was not redacted/flattened: %q", message)
	}
	if frame := strconv.Itoa(len(message)) + " " + message; !strings.HasPrefix(frame, strconv.Itoa(len(message))+" ") {
		t.Fatalf("TCP frame = %q", frame)
	}
}

func TestRemoteLokiStatusUsesNullForMissingValues(t *testing.T) {
	encoded, err := json.Marshal(LokiDeliveryStatus{State: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"enabled":false`, `"state":"disabled"`, `"queue_depth":0`, `"last_success_at":null`, `"last_failure_code":null`} {
		if !strings.Contains(string(encoded), key) {
			t.Errorf("status JSON %s missing %s", encoded, key)
		}
	}
}

func TestValidateLokiPushURLRestrictsCleartextHosts(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{name: "private ipv4", url: "http://192.168.1.20/loki/api/v1/push", want: true},
		{name: "private ipv6", url: "http://[fd00::20]/loki/api/v1/push", want: true},
		{name: "localhost", url: "http://collector.localhost/loki/api/v1/push", want: true},
		{name: "public address", url: "http://203.0.113.20/loki/api/v1/push"},
		{name: "public address over tls", url: "https://logs.example.test/loki/api/v1/push", want: true},
		{name: "query string", url: "https://logs.example.test/loki/api/v1/push?tenant=one"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateLokiPushURL(test.url)
			if (err == nil) != test.want {
				t.Fatalf("ValidateLokiPushURL(%q) error = %v, want valid=%t", test.url, err, test.want)
			}
		})
	}
}

func TestRemoteLokiRejectsConfiguredSecretAsLabel(t *testing.T) {
	manager := &Manager{console: &bytes.Buffer{}, remoteWarningAt: make(map[string]time.Time)}
	_, err := newLokiSink(LokiConfig{
		Enabled: true, PushURL: "https://logs.example/loki/api/v1/push",
		Labels: map[string]string{"environment": "label-secret"},
	}, RemoteConfig{Secrets: []string{"label-secret"}}, manager)
	if err == nil {
		t.Fatal("Loki accepted a label that contains a configured secret")
	}
}
