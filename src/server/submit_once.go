package server

import (
	"bytes"
	"crypto/sha256"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

const formSubmissionRetention = 5 * time.Second

func isHTMLFormRequest(r *http.Request) bool {
	mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]))
	return mediaType == "application/x-www-form-urlencoded" || mediaType == "multipart/form-data"
}

type formSubmissionKey struct {
	identity string
	method   string
	path     string
	query    string
	media    string
	bodyHash [32]byte
}

type formSubmissionOutcome struct {
	done     chan struct{}
	response *formSubmissionResponse
}

type formSubmissionResponse struct {
	header http.Header
	body   []byte
	status int
}

func (s *Server) formSubmissionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !isHTMLFormRequest(r) || strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/server/docs/graphql" {
			next.ServeHTTP(w, r)
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
			next.ServeHTTP(w, r)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))

		key := formSubmissionKey{
			identity: s.formSubmissionIdentity(r),
			method:   r.Method,
			path:     r.URL.EscapedPath(),
			query:    r.URL.RawQuery,
			media:    r.Header.Get("Content-Type"),
			bodyHash: sha256.Sum256(body),
		}
		s.formSubmissionMu.Lock()
		if existing := s.formSubmissions[key]; existing != nil {
			s.formSubmissionMu.Unlock()
			select {
			case <-existing.done:
				writeFormSubmissionResponse(w, existing.response)
			case <-r.Context().Done():
			}
			return
		}
		entry := &formSubmissionOutcome{done: make(chan struct{})}
		s.formSubmissions[key] = entry
		s.formSubmissionMu.Unlock()

		response := &formSubmissionResponseWriter{header: make(http.Header)}
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					log.Printf("request panic recovered\n%s", debug.Stack())
					response.header = make(http.Header)
					response.committedHeader = nil
					response.body.Reset()
					response.status = 0
					s.renderFallbackError(response, r, http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(response, r)
		}()
		if response.status == 0 {
			response.status = http.StatusOK
		}
		outcome := &formSubmissionResponse{
			header: response.responseHeader(),
			body:   append([]byte(nil), response.body.Bytes()...),
			status: response.status,
		}
		s.formSubmissionMu.Lock()
		entry.response = outcome
		close(entry.done)
		s.formSubmissionMu.Unlock()
		time.AfterFunc(s.formSubmissionTTL, func() {
			s.formSubmissionMu.Lock()
			if s.formSubmissions[key] == entry {
				delete(s.formSubmissions, key)
			}
			s.formSubmissionMu.Unlock()
		})
		writeFormSubmissionResponse(w, outcome)
	})
}

func (s *Server) formSubmissionIdentity(r *http.Request) string {
	if cookie, err := r.Cookie("csrf_token"); err == nil && cookie.Value != "" {
		return "session:" + cookie.Value
	}
	if cookie, err := r.Cookie(ownerTokenCookie); err == nil && cookie.Value != "" {
		return "owner:" + cookie.Value
	}
	if address := s.clientIPFromHeaders(r); address != "" {
		return "address:" + address
	}
	return "address:" + r.RemoteAddr
}

func writeFormSubmissionResponse(w http.ResponseWriter, response *formSubmissionResponse) {
	for key, values := range response.header {
		w.Header()[key] = append([]string(nil), values...)
	}
	w.WriteHeader(response.status)
	if len(response.body) != 0 {
		_, _ = w.Write(response.body)
	}
}

type formSubmissionResponseWriter struct {
	header          http.Header
	committedHeader http.Header
	body            bytes.Buffer
	status          int
}

func (w *formSubmissionResponseWriter) Header() http.Header { return w.header }

func (w *formSubmissionResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.committedHeader = w.header.Clone()
	}
}

func (w *formSubmissionResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
		w.committedHeader = w.header.Clone()
	}
	return w.body.Write(body)
}

func (w *formSubmissionResponseWriter) responseHeader() http.Header {
	if w.committedHeader != nil {
		return w.committedHeader.Clone()
	}
	return w.header.Clone()
}
