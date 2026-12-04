package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Webhook contains one configured transport and its independent signing key.
type Webhook struct {
	Name   string
	URL    string
	Secret []byte
}

// Event is the canonical payload shared by generic and service-specific adapters.
type Event struct {
	Role           string `json:"role"`
	Name           string `json:"name,omitempty"`
	Event          string `json:"event"`
	Subject        string `json:"subject"`
	Body           string `json:"body"`
	Severity       string `json:"severity"`
	Timestamp      string `json:"timestamp"`
	ProjectName    string `json:"project_name"`
	ProjectVersion string `json:"project_version"`
	AppURL         string `json:"app_url"`
	TrackingID     string `json:"tracking_id,omitempty"`
	DeliveryID     string `json:"-"`
	RequestID      string `json:"-"`
}

// Sender delivers one signed webhook request. Redirects are rejected so a
// destination cannot forward the secret-bearing request to another host.
type Sender struct {
	Client *http.Client
}

// Send serializes the adapter-specific body, signs those exact bytes and sends
// one bounded HTTPS request. Callers persist and schedule retries separately.
func (sender Sender) Send(ctx context.Context, webhook Webhook, event Event) error {
	endpoint, body, contentType, event, err := prepare(webhook, event)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create webhook request: %w", err)
	}
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("X-Webhook-Signature", "sha256="+sign(webhook.Secret, body))
	request.Header.Set("X-Webhook-Timestamp", strconv.FormatInt(parseUnix(event.Timestamp), 10))
	request.Header.Set("X-Webhook-ID", event.DeliveryID)
	request.Header.Set("X-Webhook-Event", event.Event)
	if event.RequestID != "" {
		request.Header.Set("X-Request-ID", event.RequestID)
	}
	request.Header.Set("User-Agent", event.ProjectName+"/"+event.ProjectVersion+" (+"+event.AppURL+")")
	client := sender.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	clientCopy := *client
	clientCopy.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	response, err := clientCopy.Do(request)
	if err != nil {
		return fmt.Errorf("send webhook: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", response.StatusCode)
	}
	return nil
}

func prepare(webhook Webhook, event Event) (*url.URL, []byte, string, Event, error) {
	if len(webhook.Secret) == 0 {
		return nil, nil, "", event, errors.New("webhook signing secret is missing")
	}
	endpoint, err := url.Parse(strings.TrimSpace(webhook.URL))
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil {
		return nil, nil, "", event, errors.New("webhook URL must be an absolute HTTPS URL without user information")
	}
	if event.Timestamp == "" {
		event.Timestamp = time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	if event.DeliveryID == "" {
		event.DeliveryID, err = newUUIDv7(time.Now())
		if err != nil {
			return nil, nil, "", event, fmt.Errorf("create webhook ID: %w", err)
		}
	}
	body, contentType, err := requestBody(webhook.Name, endpoint, event)
	if err != nil {
		return nil, nil, "", event, err
	}
	return endpoint, body, contentType, event, nil
}

// Enqueue sends in the background and retries failures with the documented
// schedule. The timestamp, payload and UUID remain stable across attempts.
func (sender Sender) Enqueue(webhook Webhook, event Event, onFailure func()) error {
	return sender.enqueue(webhook, event, []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}, onFailure)
}

func (sender Sender) enqueue(webhook Webhook, event Event, delays []time.Duration, onFailure func()) error {
	_, _, _, event, err := prepare(webhook, event)
	if err != nil {
		return err
	}
	go func() {
		if sender.Send(context.Background(), webhook, event) == nil {
			return
		}
		for _, delay := range delays {
			time.Sleep(delay)
			if sender.Send(context.Background(), webhook, event) == nil {
				return
			}
		}
		if onFailure != nil {
			onFailure()
		}
	}()
	return nil
}

func requestBody(name string, endpoint *url.URL, event Event) ([]byte, string, error) {
	switch strings.ToLower(name) {
	case "telegram":
		query := endpoint.Query()
		if query.Get("chat_id") == "" {
			return nil, "", errors.New("telegram webhook URL requires chat_id")
		}
		query.Set("text", event.Subject+"\n\n"+event.Body)
		endpoint.RawQuery = query.Encode()
		endpoint.Fragment = ""
		return []byte{}, "application/x-www-form-urlencoded", nil
	case "discord":
		body, err := json.Marshal(map[string]string{"content": event.Subject + "\n\n" + event.Body, "username": event.ProjectName})
		return body, "application/json", err
	case "slack", "mattermost":
		body, err := json.Marshal(map[string]string{"text": event.Subject + "\n\n" + event.Body})
		return body, "application/json", err
	case "pushover":
		query := endpoint.Query()
		if query.Get("user") == "" || query.Get("token") == "" {
			return nil, "", errors.New("pushover webhook URL requires user and token query parameters")
		}
		values := url.Values{"user": {query.Get("user")}, "token": {query.Get("token")}, "title": {event.Subject}, "message": {event.Body}, "priority": {pushoverPriority(event.Severity)}}
		endpoint.RawQuery = ""
		endpoint.Fragment = ""
		return []byte(values.Encode()), "application/x-www-form-urlencoded", nil
	case "gotify":
		query := endpoint.Query()
		token := query.Get("token")
		if token == "" {
			return nil, "", errors.New("gotify webhook URL requires a token query parameter")
		}
		endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/message"
		query.Set("token", token)
		endpoint.RawQuery = query.Encode()
		endpoint.Fragment = ""
		body, err := json.Marshal(map[string]any{"title": event.Subject, "message": event.Body, "priority": gotifyPriority(event.Severity)})
		return body, "application/json", err
	case "generic":
		endpoint.Fragment = ""
		body, err := json.Marshal(event)
		return body, "application/json", err
	default:
		return nil, "", fmt.Errorf("unsupported webhook transport %q", name)
	}
}

func sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func parseUnix(timestamp string) int64 {
	parsed, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		return time.Now().Unix()
	}
	return parsed.UTC().Unix()
}

func pushoverPriority(severity string) string {
	if severity == "critical" {
		return "1"
	}
	return "0"
}

func gotifyPriority(severity string) int {
	switch severity {
	case "critical":
		return 8
	case "warning":
		return 5
	default:
		return 2
	}
}

func newUUIDv7(now time.Time) (string, error) {
	var value [16]byte
	ms := uint64(now.UnixMilli())
	value[0] = byte(ms >> 40)
	value[1] = byte(ms >> 32)
	value[2] = byte(ms >> 24)
	value[3] = byte(ms >> 16)
	value[4] = byte(ms >> 8)
	value[5] = byte(ms)
	if _, err := rand.Read(value[6:]); err != nil {
		return "", err
	}
	value[6] = value[6]&0x0f | 0x70
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}
