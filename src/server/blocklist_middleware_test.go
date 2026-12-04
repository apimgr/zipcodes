package server

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestBlocklistTargetsExtractsMultipartFieldsAndRestoresBody(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for name, value := range map[string]string{
		"email":        "person@blocked.example",
		"redirect_url": "https://blocked.example/path",
		"message":      "ordinary text",
	} {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	wantBody := append([]byte(nil), body.Bytes()...)
	request := httptest.NewRequest("POST", "/server/contact", bytes.NewReader(wantBody))
	request.Header.Set("Content-Type", writer.FormDataContentType())
	targets := requestBlocklistTargets(request)
	joined := strings.Join(targets, "\n")
	if !strings.Contains(joined, "person@blocked.example") || !strings.Contains(joined, "https://blocked.example/path") {
		t.Fatalf("multipart targets = %q, want submitted email and URL", joined)
	}
	if strings.Contains(joined, "ordinary text") {
		t.Fatalf("non-target multipart field was included: %q", joined)
	}
	gotBody, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBody, wantBody) {
		t.Fatal("multipart body was not restored for the handler")
	}
}
