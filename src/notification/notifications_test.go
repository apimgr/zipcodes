package notification

import (
	"bufio"
	"context"
	"mime"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

func TestBuildMessageStandardsAndInjection(t *testing.T) {
	msg, err := BuildMessage(Sender{Name: "München API", Email: "sender@example.test"}, "one@example.test", "Résumé status", "Plain text body", "api.example.test", time.Date(2026, 11, 23, 12, 0, 0, 0, time.FixedZone("EST", -5*3600)))
	if err != nil {
		t.Fatal(err)
	}
	s := string(msg)
	for _, want := range []string{"From: =?UTF-8?", "Subject: =?UTF-8?", "Date: Mon, 23 Nov 2026 12:00:00 -0500", "Message-ID: <", "MIME-Version: 1.0", "Auto-Submitted: auto-generated", "multipart/alternative", "Content-Type: text/plain; charset=UTF-8", "Content-Type: text/html; charset=UTF-8", "Plain text body"} {
		if !strings.Contains(s, want) {
			t.Errorf("message missing %q", want)
		}
	}
	if _, err := BuildMessage(Sender{Name: "Bad\r\nBcc: x", Email: "sender@example.test"}, "one@example.test", "hello", "body", "example.test", time.Now()); err == nil {
		t.Fatal("CR/LF display-name injection was accepted")
	}
	if _, err := BuildMessage(Sender{Email: "sender@example.test"}, "one@example.test", "Bad\nSubject", "body", "example.test", time.Now()); err == nil {
		t.Fatal("CR/LF subject injection was accepted")
	}
	if _, err := BuildMessage(Sender{Email: "sender@example.test"}, "bad\r\nBcc:x", "subject", "body", "example.test", time.Now()); err == nil {
		t.Fatal("CR/LF recipient injection was accepted")
	}
}

func TestBuildMessageBoundsEncodedWordsAndHeaderLines(t *testing.T) {
	name := strings.Repeat("界", 300)
	subject := strings.Repeat("Résumé 状態 ", 100)
	message, err := BuildMessage(Sender{Name: name, Email: "sender@example.test"}, "one@example.test", subject, "body", "api.example.test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(strings.NewReader(string(message)))
	if err != nil {
		t.Fatalf("parse generated message: %v", err)
	}
	decoder := new(mime.WordDecoder)
	decodedSubject, err := decoder.DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil {
		t.Fatalf("decode subject: %v", err)
	}
	if decodedSubject != subject {
		t.Fatalf("decoded subject length/value mismatch: got %d bytes, want %d", len(decodedSubject), len(subject))
	}
	decodedName, err := decoder.DecodeHeader(parsed.Header.Get("From"))
	if err != nil {
		t.Fatalf("decode From header: %v", err)
	}
	if !strings.Contains(decodedName, name) {
		t.Fatal("decoded From header lost the display name")
	}
	encodedWord := regexp.MustCompile(`=\?UTF-8\?[qQbB]\?[^?]*\?=`)
	for _, word := range encodedWord.FindAll(message, -1) {
		if len(word) > 75 {
			t.Errorf("RFC 2047 encoded-word is %d octets, maximum is 75", len(word))
		}
	}
	for _, line := range strings.Split(string(message), "\r\n") {
		if strings.Contains(line, ":") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if len(line) > 998 {
				t.Errorf("message header line is %d octets, maximum is 998", len(line))
			}
		}
	}
}

func TestBuildMessageRejectsUnfoldableOversizedHeader(t *testing.T) {
	tooLongAddress := strings.Repeat("a", 1000) + "@example.test"
	if _, err := BuildMessage(Sender{Email: "sender@example.test"}, tooLongAddress, "subject", "body", "example.test", time.Now()); err == nil {
		t.Fatal("oversized unbreakable To header was accepted")
	}
}

func TestBuildMessageRequiresResolvedFQDN(t *testing.T) {
	if _, err := BuildMessage(Sender{Email: "sender@example.test"}, "one@example.test", "subject", "body", "", time.Now()); err == nil {
		t.Fatal("message without a resolved FQDN was accepted")
	}
}

func TestAttachmentMessageRejectsOversizedFilenameHeader(t *testing.T) {
	message, err := BuildMessage(Sender{Email: "sender@example.test"}, "reader@example.test", "subject", "body", "example.test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addMIMEAttachment(message, strings.Repeat("a", 1000)+".txt", []byte("attachment")); err == nil {
		t.Fatal("attachment message accepted a filename header longer than 998 octets")
	}
}

func TestRenderEmbeddedAndRejectUnknownVariable(t *testing.T) {
	values := map[string]string{"app_name": "Zipcodes", "fqdn": "api.example.test", "timestamp": "now", "app_url": "https://api.example.test", "hostname": "host", "version": "1", "mode": "production"}
	subject, body, err := Render("", "startup", values)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subject, "Zipcodes") || !strings.Contains(body, "api.example.test") {
		t.Fatalf("rendered values missing: %q %q", subject, body)
	}
	if _, _, err := Render("", "missing_variable_test", map[string]string{}); err == nil {
		t.Fatal("unknown embedded template unexpectedly loaded")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "startup.tmpl"), []byte("Subject: {unknown}\n---\nbody"), 0o600); err != nil {
		t.Fatal(err)
	}
	subject, _, err = Render(dir, "startup", values)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subject, "Zipcodes") {
		t.Fatalf("invalid override did not fall back to embedded default: %q", subject)
	}
}

func TestRenderMissingKnownVariablesAsNA(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "notice.tmpl"), []byte("Subject: Notice\n---\nReason: {reason}"), 0o600); err != nil {
		t.Fatal(err)
	}
	subject, body, err := Render(directory, "notice", nil)
	if err != nil {
		t.Fatal(err)
	}
	if subject != "Notice" || body != "Reason: n/a" || strings.Contains(subject+body, "{reason}") {
		t.Fatalf("rendered missing known variable = %q / %q", subject, body)
	}
}

func TestNotifyWithSubjectPrefixAppliesPrefixToDeliveredMessage(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "test.tmpl"), []byte("Subject: Test status\n---\nA test notification."), 0o600); err != nil {
		t.Fatal(err)
	}
	transport := &testTransport{}
	manager := New(Config{
		SMTP:        SMTPConfig{Host: "relay.example.test", Port: 25},
		Sender:      Sender{Name: "Zipcodes", Email: "sender@example.test"},
		TemplateDir: directory,
		FQDN:        "api.example.test",
	}, nil)
	manager.transport = transport
	if status := manager.Reload(context.Background(), manager.cfg); !status.Enabled {
		t.Fatalf("SMTP status = %#v", status)
	}
	if err := manager.NotifyWithSubjectPrefix(context.Background(), "test", "operator@example.test", "[TEST]", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(transport.sentBody), "Subject: [TEST] Test status\r\n") {
		t.Fatalf("delivered test subject was not prefixed: %q", transport.sentBody)
	}
}

func TestSecurityReportTemplatesUseRequestedLocaleAndFallback(t *testing.T) {
	manager := New(Config{AppName: "Zipcodes", DefaultLanguage: "en"}, nil)
	subject, body, err := manager.RenderTemplate("security_report_ack", map[string]string{
		"tracking_id": "track-123", "status_url": "https://example.test/status", "language": "fr-CA",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subject, "Rapport de sécurité reçu") || !strings.Contains(subject, "Zipcodes") || !strings.Contains(body, "Identifiant de suivi : track-123") {
		t.Fatalf("French acknowledgment template = %q / %q", subject, body)
	}
	subject, body, err = manager.RenderTemplate("security_report_status", map[string]string{
		"tracking_id": "track-456", "status": "triaged", "language": "unsupported",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subject, "Security Report Status") || !strings.Contains(body, "Status: triaged") {
		t.Fatalf("default-language status template = %q / %q", subject, body)
	}
}

func TestSSLTemplateUsesCertificateDomainAndApplicationFQDN(t *testing.T) {
	manager := New(Config{AppName: "Zipcodes", DefaultLanguage: "en", FQDN: "api.example.test"}, nil)
	subject, body, err := manager.RenderTemplate("ssl_renewal_failed", map[string]string{
		"certificate_domain": "www.example.test",
		"error":              "DNS validation failed",
		"expires_in":         "7",
		"expiry_date":        "2026-12-08T00:00:00Z",
		"next_retry":         "2026-12-02T03:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subject, "SSL Renewal Failed") || !strings.Contains(body, "From: Zipcodes (api.example.test)") || !strings.Contains(body, "Renewal for www.example.test failed") {
		t.Fatalf("SSL renewal failure does not distinguish application FQDN and certificate domain: %q / %q", subject, body)
	}
	_, body, err = manager.RenderTemplate("ssl_expiring", map[string]string{
		"certificate_domain": "www.example.test",
		"expires_in":         "7",
		"expiry_date":        "2026-12-08T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "From: Zipcodes (api.example.test)") || !strings.Contains(body, "Certificate for www.example.test expires") {
		t.Fatalf("SSL expiration does not distinguish application FQDN and certificate domain: %q", body)
	}
}

func TestUpdateFailedTemplateRendersFailureStage(t *testing.T) {
	manager := New(Config{AppName: "Zipcodes", DefaultLanguage: "en", FQDN: "api.example.test", AppURL: "https://api.example.test"}, nil)
	_, body, err := manager.RenderTemplate("update_failed", map[string]string{
		"previous_version": "1.2.3",
		"version":          "1.2.4",
		"stage":            "replace",
		"reason":           "permission denied",
	})
	if err != nil {
		t.Fatalf("render update failure notification: %v", err)
	}
	if !strings.Contains(body, "Failure stage: Replacement") || strings.Contains(body, "{stage}") {
		t.Fatalf("update failure stage was not rendered: %q", body)
	}
}

func TestOperatorEmailTemplateOverrideRemainsVerbatim(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "security_report_ack.tmpl"), []byte("Subject: Custom notice\n---\nOperator-authored text for {app_name}.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := New(Config{AppName: "Zipcodes", TemplateDir: directory, DefaultLanguage: "fr"}, nil)
	subject, body, err := manager.RenderTemplate("security_report_ack", map[string]string{"language": "fr"})
	if err != nil {
		t.Fatal(err)
	}
	if subject != "Custom notice" || body != "Operator-authored text for Zipcodes." {
		t.Fatalf("operator override was translated or altered: %q / %q", subject, body)
	}
}

func TestOperatorTemplateDeliveryLocalizesEnumeratedValues(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "notice.tmpl"), []byte("Subject: Operator-authored notice\n---\nLiteral text: {cause}; {status}; {channel}; {stage}.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	transport := &testTransport{}
	manager := New(Config{
		SMTP:            SMTPConfig{Host: "relay.example.test", Port: 25},
		Sender:          Sender{Name: "Zipcodes", Email: "sender@example.test"},
		TemplateDir:     directory,
		AppName:         "Zipcodes",
		FQDN:            "api.example.test",
		DefaultLanguage: "de",
	}, nil)
	manager.transport = transport
	if status := manager.Reload(context.Background(), manager.cfg); !status.Enabled {
		t.Fatalf("SMTP status = %#v", status)
	}
	if err := manager.Notify(context.Background(), "notice", "operator@example.test", map[string]string{
		"cause": "self_healing", "status": "healthy", "channel": "stable", "stage": "replace",
	}); err != nil {
		t.Fatal(err)
	}
	body := string(transport.sentBody)
	for _, expected := range []string{
		"Literal text:",
		i18n.T("de", "email_values.cause.self_healing", nil),
		i18n.T("de", "email_values.status.healthy", nil),
		i18n.T("de", "email_values.channel.stable", nil),
		i18n.T("de", "email_values.stage.replace", nil),
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("delivered override email is missing %q: %q", expected, body)
		}
	}
	for _, untranslated := range []string{"self_healing", "healthy", "stable", "replace"} {
		if strings.Contains(body, untranslated) {
			t.Errorf("delivered override email kept untranslated enum %q: %q", untranslated, body)
		}
	}
}

func TestPreviewTemplatesReportsEveryOverrideErrorAndUsesEmbeddedFallback(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "startup.tmpl"), []byte("Subject: {unknown_a} {unknown_b}\n---\n{app_name}"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := make(map[string]string, len(variables))
	for name := range variables {
		values[name] = "Sample value"
	}
	values["app_name"] = "Zipcodes"
	values["app_url"] = "https://api.example.test"
	values["fqdn"] = "api.example.test"
	values["hostname"] = "api.example.test"
	previews := PreviewTemplates(directory, values)
	var startup *TemplatePreview
	for index := range previews {
		if previews[index].Name == "startup" {
			startup = &previews[index]
			break
		}
	}
	if startup == nil {
		t.Fatal("embedded startup template was not previewed")
	}
	if len(startup.Errors) != 2 || startup.Errors[0] != "unknown variable: {unknown_a}" || startup.Errors[1] != "unknown variable: {unknown_b}" {
		t.Fatalf("startup template errors = %#v", startup.Errors)
	}
	if !strings.Contains(startup.Subject, "Zipcodes") || strings.Contains(startup.Subject, "unknown") {
		t.Fatalf("invalid override did not preview embedded fallback: %q", startup.Subject)
	}
}

func TestPreviewTemplatesReportsMissingVariablesAndWarnings(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "security_notice.tmpl"), []byte("Subject: "+strings.Repeat("S", 79)+"\n---\nAlert for {app_name}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "custom.tmpl"), []byte("Subject: Notice\n---\n{fqdn}"), 0o600); err != nil {
		t.Fatal(err)
	}
	previews := PreviewTemplates(directory, map[string]string{"app_name": "Zipcodes"})
	var custom *TemplatePreview
	var security *TemplatePreview
	for index := range previews {
		if previews[index].Name == "custom" {
			custom = &previews[index]
		}
		if previews[index].Name == "security_notice" {
			security = &previews[index]
		}
	}
	if custom == nil || len(custom.Errors) != 1 || custom.Errors[0] != "missing variable: {fqdn}" {
		t.Fatalf("custom template validation = %#v", custom)
	}
	if security == nil || len(security.Warnings) != 2 {
		t.Fatalf("security template warnings = %#v", security)
	}
}

func TestPreviewTemplatesRendersAllEmbeddedDefaults(t *testing.T) {
	values := make(map[string]string, len(variables))
	for name := range variables {
		values[name] = "Sample value"
	}
	values["app_name"] = "Zipcodes"
	values["app_url"] = "https://api.example.test"
	values["fqdn"] = "api.example.test"
	for _, language := range []string{"en", "es", "fr", "de", "it", "ar"} {
		values["language"] = language
		previews := PreviewTemplatesForLanguage("", values, language)
		if len(previews) == 0 {
			t.Fatalf("no embedded notification templates were previewed for %s", language)
		}
		for _, preview := range previews {
			if len(preview.Errors) != 0 {
				t.Errorf("embedded template %q failed preview validation for %s: %#v", preview.Name, language, preview.Errors)
			}
			if preview.Subject == "" || preview.Body == "" {
				t.Errorf("embedded template %q has empty preview output for %s", preview.Name, language)
			}
			if strings.Contains(preview.Subject, "{email_subject}") || strings.Contains(preview.Body, "{email_body}") || strings.Contains(preview.Subject, "email_templates.") || strings.Contains(preview.Body, "email_templates.") {
				t.Errorf("embedded template %q has unresolved localized content for %s", preview.Name, language)
			}
			if !strings.Contains(preview.Body, "Zipcodes") || !strings.Contains(preview.Body, "api.example.test") {
				t.Errorf("embedded template %q omits application identity for %s: %q", preview.Name, language, preview.Body)
			}
		}
	}
}

func TestMaintenanceNotificationTemplatesRender(t *testing.T) {
	t.Setenv("TZ", "UTC")
	shared := map[string]string{"app_name": "Zipcodes", "app_url": "https://api.example.test", "fqdn": "api.example.test", "timestamp": "2026-11-28T12:00:00Z", "reason": "self_healing", "cause": "self_healing", "recovered_at": "2026-11-28T12:00:45Z", "status": "normal"}
	entered := make(map[string]string, len(shared))
	for key, value := range shared {
		entered[key] = value
	}
	entered["reason"] = "database_connection"
	entered["since"] = "2026-11-28T11:00:00Z"
	_, enteredBody, err := Render("", "maintenance_entered", entered)
	if err != nil {
		t.Fatalf("render maintenance entry notification: %v", err)
	}
	if !strings.Contains(enteredBody, "database_connection") || !strings.Contains(enteredBody, "https://api.example.test/server/healthz") {
		t.Fatalf("maintenance entry notification body = %q", enteredBody)
	}
	recoveredDatabase := make(map[string]string, len(shared)+3)
	for key, value := range shared {
		recoveredDatabase[key] = value
	}
	recoveredDatabase["since"] = "2026-11-28T11:00:00Z"
	recoveredDatabase["duration"] = "1h"
	recoveredDatabase["replayed"] = "12"
	recoveredDatabase["conflicts"] = "2"
	_, recoveredDatabaseBody, err := Render("", "database_recovered", recoveredDatabase)
	if err != nil {
		t.Fatalf("render database recovery notification: %v", err)
	}
	for _, value := range []string{"1h", "12", "2", "https://api.example.test"} {
		if !strings.Contains(recoveredDatabaseBody, value) {
			t.Fatalf("database recovery notification body omits %q: %q", value, recoveredDatabaseBody)
		}
	}
	recovered := make(map[string]string, len(shared)+1)
	for key, value := range shared {
		recovered[key] = value
	}
	recovered["duration"] = "45s"
	_, body, err := Render("", "maintenance_recovered", recovered)
	if err != nil {
		t.Fatalf("render recovered notification: %v", err)
	}
	if !strings.Contains(body, "45s") || !strings.Contains(body, "Automatic recovery") || !strings.Contains(body, "November 28, 2026 at 12:00:45 UTC") || !strings.Contains(body, "Normal") {
		t.Fatalf("recovered notification body = %q", body)
	}
	exhausted := make(map[string]string, len(shared)+2)
	for key, value := range shared {
		exhausted[key] = value
	}
	exhausted["attempts"] = "5"
	exhausted["since"] = "2026-11-28T11:00:00Z"
	_, body, err = Render("", "maintenance_exhausted", exhausted)
	if err != nil {
		t.Fatalf("render exhausted notification: %v", err)
	}
	if !strings.Contains(body, "5") || !strings.Contains(body, "OPERATOR ACTION") {
		t.Fatalf("exhausted notification body = %q", body)
	}
}

func TestSelfHealingExhaustedTemplateNameUsesEmbeddedDefaultAndOverride(t *testing.T) {
	values := map[string]string{
		"app_name":  "Zipcodes",
		"app_url":   "https://api.example.test",
		"fqdn":      "api.example.test",
		"timestamp": "2026-11-28T12:00:00Z",
		"reason":    "database_connection",
		"attempts":  "5",
		"since":     "2026-11-28T11:00:00Z",
	}
	subject, body, err := Render("", "self_healing_exhausted", values)
	if err != nil {
		t.Fatalf("render required self-healing template: %v", err)
	}
	if !strings.Contains(subject, "Operator Action Needed") || !strings.Contains(body, "5") || !strings.Contains(body, "database_connection") {
		t.Fatalf("self-healing template output = %q / %q", subject, body)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "self_healing_exhausted.tmpl"), []byte("Subject: Custom {app_name}\n---\nCustom notice for {attempts} attempts."), 0o600); err != nil {
		t.Fatal(err)
	}
	subject, body, err = Render(dir, "self_healing_exhausted", values)
	if err != nil {
		t.Fatalf("render self-healing override: %v", err)
	}
	if subject != "Custom Zipcodes" || body != "Custom notice for 5 attempts." {
		t.Fatalf("self-healing override output = %q / %q", subject, body)
	}

	previews := PreviewTemplatesForLanguage("", values, "en")
	found := false
	for _, preview := range previews {
		if preview.Name == "self_healing_exhausted" && len(preview.Errors) == 0 && preview.Subject != "" && preview.Body != "" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("required self-healing template was missing from previews")
	}
}

func TestPrivateLiteralClassification(t *testing.T) {
	for _, host := range []string{"10.1.2.3", "172.17.0.1", "192.168.1.1", "100.64.2.3", "127.0.0.1", "169.254.1.2", "::1", "fc00::1", "fe80::1"} {
		if !privateIP(host) {
			t.Errorf("%s should skip TLS certificate verification", host)
		}
	}
	for _, host := range []string{"8.8.8.8", "api.example.test"} {
		if privateIP(host) {
			t.Errorf("%s must retain TLS certificate verification", host)
		}
	}
}

func TestDefaultSMTPCandidatesIncludesResolvedFQDN(t *testing.T) {
	const fqdn = "resolved.notifications.example.test"
	candidates := defaultSMTPCandidates(fqdn)
	if len(candidates) < 3 || candidates[0].Host != "127.0.0.1" || candidates[1].Host != "172.17.0.1" {
		t.Fatalf("initial SMTP candidate priorities = %#v", candidates)
	}
	found := false
	for _, candidate := range candidates {
		if candidate.Host == fqdn {
			found = true
			if len(candidate.Ports) != 3 || candidate.Ports[0] != 25 || candidate.Ports[1] != 465 || candidate.Ports[2] != 587 {
				t.Fatalf("resolved FQDN ports = %#v", candidate.Ports)
			}
		}
	}
	if !found {
		t.Fatalf("SMTP detection candidates omit resolved FQDN %q: %#v", fqdn, candidates)
	}
}

func TestAutoTLSStartsWithSMTPOnNon465Port(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	firstLine := make(chan string, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("220 relay.example.test ESMTP\r\n"))
		r := bufio.NewReader(conn)
		line, readErr := r.ReadString('\n')
		if readErr != nil {
			return
		}
		firstLine <- strings.TrimSpace(line)
		_, _ = conn.Write([]byte("250 relay.example.test\r\n"))
		_, _ = r.ReadString('\n')
		_, _ = conn.Write([]byte("221 bye\r\n"))
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	if err := (SMTPTransport{}).Check(context.Background(), SMTPConfig{Host: "127.0.0.1", Port: port, TLS: TLSAuto}); err != nil {
		t.Fatal(err)
	}
	if got := <-firstLine; !strings.HasPrefix(got, "EHLO ") {
		t.Fatalf("first SMTP bytes were not EHLO: %q", got)
	}
}
