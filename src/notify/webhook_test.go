package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRequestBodyAdapters(t *testing.T) {
	event := Event{Role: "abuse", Event: "contact.submitted", Subject: "A subject", Body: "A body", Severity: "critical"}
	tests := []struct {
		name        string
		endpoint    string
		contentType string
		contains    []string
	}{
		{"discord", "https://example.test/hook", "application/json", []string{`"content":"A subject\n\nA body"`, `"username":""`}},
		{"slack", "https://example.test/hook", "application/json", []string{`"text":"A subject\n\nA body"`}},
		{"mattermost", "https://example.test/hook", "application/json", []string{`"text":"A subject\n\nA body"`}},
		{"pushover", "https://example.test/1/messages.json?user=u&token=t", "application/x-www-form-urlencoded", []string{"priority=1", "title=A+subject", "message=A+body"}},
		{"gotify", "https://example.test?token=t", "application/json", []string{`"priority":8`, `"title":"A subject"`}},
		{"generic", "https://example.test/hook", "application/json", []string{`"role":"abuse"`, `"event":"contact.submitted"`}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			endpoint, _ := url.Parse(test.endpoint)
			body, contentType, err := requestBody(test.name, endpoint, event)
			if err != nil {
				t.Fatal(err)
			}
			if contentType != test.contentType {
				t.Fatalf("content type = %q, want %q", contentType, test.contentType)
			}
			for _, value := range test.contains {
				if !strings.Contains(string(body), value) {
					t.Errorf("body %q does not contain %q", body, value)
				}
			}
		})
	}
}

func TestTelegramRequiresChatIDAndAddsText(t *testing.T) {
	endpoint, _ := url.Parse("https://api.telegram.org/bot/token/sendMessage")
	if _, _, err := requestBody("telegram", endpoint, Event{}); err == nil {
		t.Fatal("expected missing chat_id to fail")
	}
	endpoint, _ = url.Parse("https://api.telegram.org/bot/token/sendMessage?chat_id=123")
	body, contentType, err := requestBody("telegram", endpoint, Event{Subject: "Subject", Body: "Body"})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != 0 || contentType != "application/x-www-form-urlencoded" || endpoint.Query().Get("text") != "Subject\n\nBody" {
		t.Fatalf("telegram request = body %q, content type %q, query %q", body, contentType, endpoint.RawQuery)
	}
}

func TestSenderSignsExactBodyAndSetsHeaders(t *testing.T) {
	secret := []byte("test signing secret")
	event := Event{Role: "abuse", Event: "contact.submitted", Subject: "Subject", Body: "Body", Severity: "warning", Timestamp: "2026-11-24T12:00:00Z", ProjectName: "Zipcodes", ProjectVersion: "1.0", AppURL: "https://zipcodes.example", RequestID: "550e8400-e29b-41d4-a716-446655440000"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		mac := hmac.New(sha256.New, secret)
		_, _ = mac.Write(body)
		if got, want := r.Header.Get("X-Webhook-Signature"), "sha256="+hex.EncodeToString(mac.Sum(nil)); got != want {
			t.Errorf("signature = %q, want %q", got, want)
		}
		if got := r.Header.Get("X-Webhook-Timestamp"); got != "1795521600" {
			t.Errorf("timestamp = %q", got)
		}
		if got := r.Header.Get("X-Webhook-Event"); got != event.Event {
			t.Errorf("event header = %q", got)
		}
		if got := r.Header.Get("X-Request-ID"); got != event.RequestID {
			t.Errorf("request ID header = %q, want %q", got, event.RequestID)
		}
		if got := r.Header.Get("User-Agent"); !strings.Contains(got, "Zipcodes/1.0") {
			t.Errorf("user agent = %q", got)
		}
		id := r.Header.Get("X-Webhook-ID")
		if len(id) != 36 || id[14] != '7' || (id[19] != '8' && id[19] != '9' && id[19] != 'a' && id[19] != 'b') {
			t.Errorf("invalid UUIDv7 id %q", id)
		}
		var payload Event
		if err := json.Unmarshal(body, &payload); err != nil || payload.Event != event.Event {
			t.Errorf("generic payload = %#v, err=%v", payload, err)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	client := server.Client()
	if err := (Sender{Client: client}).Send(context.Background(), Webhook{Name: "generic", URL: server.URL, Secret: secret}, event); err != nil {
		t.Fatal(err)
	}
}

func TestSenderRejectsMissingSecretsAndNonHTTPS(t *testing.T) {
	credentialedURL := (&url.URL{
		Scheme: "https",
		User:   url.UserPassword("user", "pass"),
		Host:   "example.test",
	}).String()
	tests := []struct {
		name    string
		webhook Webhook
	}{
		{"missing secret", Webhook{Name: "generic", URL: "https://example.test", Secret: nil}},
		{"http url", Webhook{Name: "generic", URL: "http://example.test", Secret: []byte("key")}},
		{"url credentials", Webhook{Name: "generic", URL: credentialedURL, Secret: []byte("key")}},
		{"unknown transport", Webhook{Name: "unknown", URL: "https://example.test", Secret: []byte("key")}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := (Sender{}).Send(context.Background(), test.webhook, Event{}); err == nil {
				t.Fatal("expected request validation failure")
			}
		})
	}
}

func TestEnqueueRetriesWithTheSameDeliveryID(t *testing.T) {
	var mu sync.Mutex
	var ids []string
	var attempts int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		ids = append(ids, r.Header.Get("X-Webhook-ID"))
		if attempts < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := server.Client()
	if err := (Sender{Client: client}).enqueue(Webhook{Name: "generic", URL: server.URL, Secret: []byte("test secret")}, Event{Event: "test", ProjectName: "Zipcodes", ProjectVersion: "test"}, []time.Duration{time.Millisecond, time.Millisecond}, func() { t.Error("failure callback called after successful retry") }); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		mu.Lock()
		done := attempts >= 3
		mu.Unlock()
		if done {
			break
		}
		select {
		case <-deadline:
			t.Fatal("webhook retry did not complete")
		case <-time.After(5 * time.Millisecond):
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ids) != 3 || ids[0] == "" || ids[0] != ids[1] || ids[1] != ids[2] {
		t.Fatalf("delivery IDs across retries = %#v", ids)
	}
}
