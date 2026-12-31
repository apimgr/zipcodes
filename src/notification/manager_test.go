package notification

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/logging"
)

type testTransport struct {
	checkErr error
	sendErr  error
	sentTo   string
	sentBody []byte
}

func (transport *testTransport) Check(context.Context, SMTPConfig) error { return transport.checkErr }

func (transport *testTransport) Send(_ context.Context, _ SMTPConfig, _ string, recipient string, body []byte) error {
	transport.sentTo = recipient
	transport.sentBody = append([]byte(nil), body...)
	return transport.sendErr
}

type testLogger struct{ warnings, infos int }

func (logger *testLogger) Warn(string, ...any) { logger.warnings++ }
func (logger *testLogger) Info(string, ...any) { logger.infos++ }

func TestSMTPDeliveryWritesOnlyProtocolOutcome(t *testing.T) {
	directory := t.TempDir()
	logManager, err := logging.Configure(directory, logging.Config{Files: map[string]logging.FileConfig{
		"protocol.email.delivery": {Filename: "mail.log", Format: "text", Enabled: true, Rotate: "never", Keep: "none"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logManager.Close() })

	templateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(templateDir, "notice.tmpl"), []byte("Subject: private subject\n---\nprivate body"), 0o600); err != nil {
		t.Fatal(err)
	}
	transport := &testTransport{}
	manager := New(Config{SMTP: SMTPConfig{Host: "relay.example.test", Port: 25}, Sender: Sender{Email: "sender@example.test"}, TemplateDir: templateDir, FQDN: "api.example.test"}, nil)
	manager.transport = transport
	if status := manager.Reload(context.Background(), manager.cfg); !status.Enabled {
		t.Fatalf("SMTP status = %#v", status)
	}
	if err := manager.Notify(context.Background(), "notice", "recipient@example.test", nil); err != nil {
		t.Fatal(err)
	}
	transport.sendErr = errors.New("relay rejected private subject")
	if err := manager.Notify(context.Background(), "notice", "recipient@example.test", nil); err == nil {
		t.Fatal("failed SMTP delivery returned no error")
	}
	contents, err := os.ReadFile(filepath.Join(directory, "mail.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SMTP delivery succeeded", "SMTP delivery failed"} {
		if !strings.Contains(string(contents), want) {
			t.Errorf("SMTP log = %q; missing %q", contents, want)
		}
	}
	for _, secret := range []string{"recipient@example.test", "private subject", "private body", "relay rejected private subject"} {
		if strings.Contains(string(contents), secret) {
			t.Errorf("SMTP log exposed message or recipient data %q: %q", secret, contents)
		}
	}
}

func TestManagerReloadNotifyAndSMTPDefaults(t *testing.T) {
	logger := &testLogger{}
	transport := &testTransport{}
	manager := New(Config{}, logger)
	manager.transport = transport
	if got := manager.Status(); got.Enabled || got.Configured {
		t.Fatalf("initial status = %#v", got)
	}

	status := manager.Reload(context.Background(), Config{SMTP: SMTPConfig{Host: "127.0.0.1", Port: 70000, TLS: "invalid"}, Sender: Sender{Email: "sender@example.test"}, FQDN: "api.example.test"})
	if !status.Enabled || !status.Configured || status.Port != 587 || status.Host != "127.0.0.1" || transport.checkErr != nil {
		t.Fatalf("reloaded SMTP status = %#v", status)
	}
	if logger.warnings != 2 || logger.infos != 1 {
		t.Fatalf("configuration log counts = warnings %d, info %d", logger.warnings, logger.infos)
	}
	manager.warnOnce("smtp-port", "duplicate", "key")
	if logger.warnings != 2 {
		t.Fatalf("duplicate warning count = %d", logger.warnings)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notice.tmpl"), []byte("Subject: {app_name} notice\n---\n{app_name} at {app_url}; {event}"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	manager.cfg.TemplateDir = dir
	manager.cfg.AppName = "Zipcodes"
	manager.cfg.AppURL = "https://zip.example.test"
	manager.mu.Unlock()
	if err := manager.Notify(context.Background(), "notice", "reader@example.test", map[string]string{"event": "ready"}); err != nil {
		t.Fatal(err)
	}
	if transport.sentTo != "reader@example.test" || !strings.Contains(string(transport.sentBody), "Zipcodes at https://zip.example.test; ready") {
		t.Fatalf("notification delivery = recipient %q body %q", transport.sentTo, transport.sentBody)
	}
	if err := manager.Notify(context.Background(), "notice", "bad\r\nBcc:x", nil); err == nil {
		t.Fatal("header injection was accepted")
	}
	if err := manager.Notify(context.Background(), "notice", "not-an-email", nil); err == nil {
		t.Fatal("invalid recipient was accepted")
	}

	transport.checkErr = errors.New("relay offline")
	status = manager.Reload(context.Background(), Config{SMTP: SMTPConfig{Host: "smtp.example.test", Port: 25}, Sender: Sender{Email: "sender@example.test"}, FQDN: "api.example.test"})
	if status.Enabled || !status.Configured || status.Reason == "" {
		t.Fatalf("failed relay status = %#v", status)
	}
	if err := manager.Notify(context.Background(), "notice", "reader@example.test", nil); err == nil {
		t.Fatal("notification was sent while SMTP was unavailable")
	}
	status = manager.Reload(context.Background(), Config{Candidates: []Candidate{{Host: "127.0.0.1", Ports: []int{1}}}, Sender: Sender{Email: "sender@example.test"}, FQDN: "api.example.test"})
	if status.Enabled || status.Configured || status.Reason == "" {
		t.Fatalf("unconfigured relay status = %#v", status)
	}

	if got := NormalizeSMTP(SMTPConfig{Port: 0, TLS: "bad"}, logger); got.Port != 587 || got.TLS != TLSAuto {
		t.Fatalf("normalized SMTP config = %#v", got)
	}
	if got := SMTPDetectionCandidates("mail.example.test", "198.51.100.5"); len(got) < 4 || got[0].Host != "127.0.0.1" || len(got[0].Ports) != 3 {
		t.Fatalf("SMTP candidates = %#v", got)
	}
	if len(DefaultSMTPCandidates()) == 0 {
		t.Fatal("default SMTP candidates are empty")
	}
}

func TestSMTPTransportSendUsesConfiguredEnvelope(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	type smtpResult struct {
		commands []string
		message  string
		err      error
	}
	result := make(chan smtpResult, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			result <- smtpResult{err: acceptErr}
			return
		}
		defer func() { _ = connection.Close() }()
		reader := bufio.NewReader(connection)
		commands := make([]string, 0, 6)
		write := func(response string) error { _, writeErr := fmt.Fprint(connection, response+"\r\n"); return writeErr }
		if err := write("220 relay.example.test ESMTP"); err != nil {
			result <- smtpResult{err: err}
			return
		}
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil {
				result <- smtpResult{err: readErr}
				return
			}
			command := strings.TrimSpace(line)
			commands = append(commands, command)
			switch {
			case strings.HasPrefix(command, "EHLO "):
				_ = write("250 relay.example.test")
			case strings.HasPrefix(command, "MAIL FROM:"), strings.HasPrefix(command, "RCPT TO:"):
				_ = write("250 accepted")
			case command == "DATA":
				_ = write("354 send message")
				var message strings.Builder
				for {
					part, bodyErr := reader.ReadString('\n')
					if bodyErr != nil {
						result <- smtpResult{err: bodyErr}
						return
					}
					if strings.TrimSpace(part) == "." {
						break
					}
					message.WriteString(part)
				}
				_ = write("250 queued")
				if quit, quitErr := reader.ReadString('\n'); quitErr == nil {
					commands = append(commands, strings.TrimSpace(quit))
					_ = write("221 bye")
					result <- smtpResult{commands: commands, message: message.String()}
					return
				}
			case command == "QUIT":
				_ = write("221 bye")
				result <- smtpResult{commands: commands}
				return
			default:
				_ = write("500 unsupported")
			}
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	config := SMTPConfig{Host: "127.0.0.1", Port: port, TLS: TLSNone}
	message := []byte("Subject: example\r\n\r\nbody\r\n")
	if err := (SMTPTransport{}).Send(context.Background(), config, "sender@example.test", "recipient@example.test", message); err != nil {
		t.Fatal(err)
	}
	got := <-result
	if got.err != nil {
		t.Fatal(got.err)
	}
	if !strings.Contains(strings.Join(got.commands, "\n"), "MAIL FROM:<sender@example.test>") || !strings.Contains(strings.Join(got.commands, "\n"), "RCPT TO:<recipient@example.test>") || !strings.Contains(got.message, "Subject: example") {
		t.Fatalf("SMTP envelope/message = %#v", got)
	}
}
