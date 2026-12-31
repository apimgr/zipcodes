package server

import (
	"context"
	"log"
	"net/http"
)

type privacySignalContextKey struct{}

type privacySignalState struct {
	GPC bool
	DNT bool
}

func (state privacySignalState) OptOut() bool {
	return state.GPC || state.DNT
}

func privacySignalsForRequest(r *http.Request) privacySignalState {
	if r == nil {
		return privacySignalState{}
	}
	if state, ok := r.Context().Value(privacySignalContextKey{}).(privacySignalState); ok {
		return state
	}
	return privacySignalState{GPC: r.Header.Get("Sec-GPC") == "1"}
}

func withoutRequestCookie(r *http.Request, name string) *http.Request {
	if r == nil || name == "" {
		return r
	}
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	clone.Header.Del("Cookie")
	for _, cookie := range r.Cookies() {
		if cookie.Name != name {
			clone.AddCookie(cookie)
		}
	}
	return clone
}

func (s *Server) privacySignalMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.configSnapshot()
		state := privacySignalState{}
		if cfg != nil {
			state.GPC = cfg.Web.Headers.HonorSecGPC && r.Header.Get("Sec-GPC") == "1"
			state.DNT = cfg.Web.Headers.HonorDNT && r.Header.Get("DNT") == "1"
		}
		ctx := context.WithValue(r.Context(), privacySignalContextKey{}, state)
		r = r.WithContext(ctx)
		if s.db != nil {
			for _, item := range []struct {
				signal   string
				received bool
			}{{"gpc", state.GPC}, {"dnt", state.DNT}} {
				if !item.received {
					continue
				}
				if err := s.db.RecordAuditEventFromSource("compliance", "compliance.gpc_honored", auditRequestSource(r), requestIP(r.RemoteAddr), "privacy_signal", item.signal, map[string]any{"signal": item.signal}, true); err != nil {
					log.Printf("could not record privacy signal audit event")
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
