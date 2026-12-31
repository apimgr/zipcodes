package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type gpcWellKnownResponse struct {
	GPC        bool   `json:"gpc"`
	LastUpdate string `json:"lastUpdate"`
}

func (s *Server) handleGPCJSON(w http.ResponseWriter, r *http.Request) {
	if !s.configSnapshot().Web.Headers.HonorSecGPC {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(gpcWellKnownResponse{
		GPC:        true,
		LastUpdate: wellKnownBuildDate(s.buildDate),
	})
}

func wellKnownBuildDate(value string) string {
	value = strings.TrimSpace(value)
	for _, layout := range []string{time.RFC3339, time.DateOnly} {
		if built, err := time.Parse(layout, value); err == nil {
			return built.UTC().Format(time.DateOnly)
		}
	}
	return value
}
