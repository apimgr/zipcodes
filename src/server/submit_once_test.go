package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFormSubmissionMiddlewareReplaysDuplicateForFiveSeconds(t *testing.T) {
	server, _ := newTestServer(t)
	var actions atomic.Int32
	handler := server.formSubmissionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actions.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.Redirect(w, r, "/server/preferences?saved="+url.QueryEscape(r.Form.Get("theme")), http.StatusSeeOther)
	}))
	request := func(path, body, session string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "csrf_token", Value: session})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	body := url.Values{"theme": {"light"}}.Encode()
	first := request("/server/preferences", body, "session-one")
	duplicate := request("/server/preferences", body, "session-one")
	if first.Code != http.StatusSeeOther || duplicate.Code != first.Code || duplicate.Header().Get("Location") != first.Header().Get("Location") || duplicate.Body.String() != first.Body.String() {
		t.Fatalf("duplicate response = %d %q %q; first = %d %q %q", duplicate.Code, duplicate.Header().Get("Location"), duplicate.Body.String(), first.Code, first.Header().Get("Location"), first.Body.String())
	}
	if got := actions.Load(); got != 1 {
		t.Fatalf("identical duplicate ran action %d times, want once", got)
	}
	request("/server/preferences", url.Values{"theme": {"dark"}}.Encode(), "session-one")
	request("/server/consent", body, "session-one")
	request("/server/preferences", body, "session-two")
	if got := actions.Load(); got != 4 {
		t.Fatalf("different body, path, or session ran action count %d, want 4", got)
	}
}

func TestFormSubmissionDuplicateWaitsForSameInFlightResponse(t *testing.T) {
	server, _ := newTestServer(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var actions atomic.Int32
	handler := server.formSubmissionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if actions.Add(1) == 1 {
			close(started)
			<-release
		}
		http.Redirect(w, r, "/server/preferences?saved=1", http.StatusSeeOther)
	}))
	makeRequest := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/server/preferences", bytes.NewBufferString("theme=light"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "csrf_token", Value: "session-one"})
		return r
	}
	type result struct{ response *httptest.ResponseRecorder }
	firstDone := make(chan result, 1)
	secondDone := make(chan result, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, makeRequest())
		firstDone <- result{response}
	}()
	<-started
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, makeRequest())
		secondDone <- result{response}
	}()
	time.Sleep(20 * time.Millisecond)
	if got := actions.Load(); got != 1 {
		t.Fatalf("in-flight duplicate ran action %d times, want once", got)
	}
	close(release)
	first := (<-firstDone).response
	second := (<-secondDone).response
	if first.Code != http.StatusSeeOther || second.Code != first.Code || second.Header().Get("Location") != first.Header().Get("Location") || second.Body.String() != first.Body.String() {
		t.Fatalf("in-flight response = %d %q; duplicate = %d %q", first.Code, first.Header().Get("Location"), second.Code, second.Header().Get("Location"))
	}
}

func TestFormSubmissionKeyExpiresAfterFiveSeconds(t *testing.T) {
	server, _ := newTestServer(t)
	server.formSubmissionTTL = 20 * time.Millisecond
	var actions atomic.Int32
	handler := server.formSubmissionMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		actions.Add(1)
	}))
	request := func() {
		r := httptest.NewRequest(http.MethodPost, "/server/preferences", bytes.NewBufferString("theme=light"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "csrf_token", Value: "session-one"})
		handler.ServeHTTP(httptest.NewRecorder(), r)
	}
	request()
	request()
	if got := actions.Load(); got != 1 {
		t.Fatalf("duplicate inside retention window ran action %d times, want once", got)
	}
	time.Sleep(40 * time.Millisecond)
	request()
	if got := actions.Load(); got != 2 {
		t.Fatalf("later deliberate submission ran action %d times total, want 2", got)
	}
}

func TestFormSubmissionIdentityUsesOwnerCookieAndClientAddress(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", nil)
	request.RemoteAddr = "192.0.2.10:4000"
	if got := server.formSubmissionIdentity(request); got != "address:192.0.2.10" {
		t.Fatalf("anonymous identity = %q", got)
	}
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: "owner-one"})
	if got := server.formSubmissionIdentity(request); got != "owner:owner-one" {
		t.Fatalf("owner identity = %q", got)
	}
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: "session-one"})
	if got := server.formSubmissionIdentity(request); got != "session:session-one" {
		t.Fatalf("session identity = %q", got)
	}
}

func TestFormSubmissionKeyIncludesQueryAndContentType(t *testing.T) {
	server, _ := newTestServer(t)
	var actions atomic.Int32
	handler := server.formSubmissionMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		actions.Add(1)
	}))
	request := func(target, contentType string) {
		r := httptest.NewRequest(http.MethodPost, target, bytes.NewBufferString("redirect=%2F"))
		r.Header.Set("Content-Type", contentType)
		r.AddCookie(&http.Cookie{Name: "csrf_token", Value: "session-one"})
		handler.ServeHTTP(httptest.NewRecorder(), r)
	}
	request("/server/preferences?redirect=%2Fone", "application/x-www-form-urlencoded")
	request("/server/preferences?redirect=%2Ftwo", "application/x-www-form-urlencoded")
	request("/server/preferences?redirect=%2Ftwo", "multipart/form-data; boundary=abc")
	if got := actions.Load(); got != 3 {
		t.Fatalf("requests with different query/media type ran action %d times, want 3", got)
	}
}

func TestFormSubmissionPanicDiscardsPartialResponse(t *testing.T) {
	server, _ := newTestServer(t)
	handler := server.formSubmissionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Partial", "must-not-leak")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("partial response"))
		panic("handler failure")
	}))
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("theme=light"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: "session-one"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d, want 500", response.Code)
	}
	if response.Header().Get("X-Partial") != "" || strings.Contains(response.Body.String(), "partial response") {
		t.Fatalf("partial response leaked after panic: headers=%v body=%q", response.Header(), response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "500") {
		t.Fatalf("panic response lacks fallback error page: %q", response.Body.String())
	}
}

func TestFormSubmissionResponsePreservesCommittedHeaders(t *testing.T) {
	server, _ := newTestServer(t)
	handler := server.formSubmissionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Before-Commit", "kept")
		w.WriteHeader(http.StatusAccepted)
		w.Header().Set("X-After-Commit", "dropped")
		_, _ = w.Write([]byte("response"))
	}))
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("theme=light"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: "session-one"})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || response.Header().Get("X-Before-Commit") != "kept" || response.Header().Get("X-After-Commit") != "" {
		t.Fatalf("response = %d headers=%v, want committed headers only", response.Code, response.Header())
	}
}
