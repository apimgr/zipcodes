package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/overlay"
)

type torApplyRequest struct {
	Address string `json:"address,omitempty"`
	Confirm bool   `json:"confirm"`
}

type torImportRequest struct {
	Path    string `json:"path"`
	Confirm bool   `json:"confirm"`
}

func decodeTorControlJSON(w http.ResponseWriter, r *http.Request, target any) error {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		return errors.New("Content-Type must be application/json")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || len(strings.TrimSpace(string(body))) == 0 || strings.TrimSpace(string(body))[0] != '{' {
		return errors.New("request body must be a JSON object")
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("request must contain one JSON value")
	}
	return nil
}

func torControlError(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any) {
	lang := i18n.FromContext(r.Context())
	localized := localizeRequestError(lang, message)
	if localized == message {
		keys := map[string]string{
			"NOT_FOUND":           "errors.not_found",
			"BAD_REQUEST":         "errors.invalid_request",
			"VALIDATION_FAILED":   "errors.validation_failed",
			"SERVER_ERROR":        "errors.service_unavailable",
			"SERVICE_UNAVAILABLE": "errors.service_unavailable",
		}
		if key := keys[code]; key != "" {
			localized = i18n.T(lang, key, nil)
		}
	}
	body := map[string]any{"ok": false, "error": code, "message": localized}
	if len(details) > 0 {
		body["details"] = details
	}
	writeJSON(w, status, body)
}

func (s *Server) currentTorService() *overlay.TorService {
	s.overlayMu.RLock()
	defer s.overlayMu.RUnlock()
	return s.torService
}

func (s *Server) handleTorRestart(w http.ResponseWriter, r *http.Request) {
	if !isTorControlLoopback(r) {
		torControlError(w, r, http.StatusNotFound, "NOT_FOUND", "The requested endpoint was not found.", nil)
		return
	}
	var request struct{}
	if err := decodeTorControlJSON(w, r, &request); err != nil {
		torControlError(w, r, http.StatusBadRequest, "BAD_REQUEST", "Request body must be one valid JSON object with only supported fields.", nil)
		return
	}
	service := s.currentTorService()
	if service == nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", "Tor is not running.", nil)
		return
	}
	started, err := s.restartTor(service)
	if err != nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", "Tor failed to come back after restart: "+err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"restarted": true, "onion_address": started.OnionAddress()}})
}

func (s *Server) handleTorRegenerate(w http.ResponseWriter, r *http.Request) {
	if !isTorControlLoopback(r) {
		torControlError(w, r, http.StatusNotFound, "NOT_FOUND", "The requested endpoint was not found.", nil)
		return
	}
	var request struct {
		Confirm bool `json:"confirm"`
	}
	if err := decodeTorControlJSON(w, r, &request); err != nil {
		torControlError(w, r, http.StatusBadRequest, "BAD_REQUEST", "Request body must be one valid JSON object with only supported fields.", nil)
		return
	}
	if !request.Confirm {
		torControlError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Confirmation is required.", map[string]any{"field": "confirm"})
		return
	}
	service := s.currentTorService()
	if service == nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", "Tor is not running.", nil)
		return
	}
	previous := service.OnionAddress()
	site := filepath.Join(s.dataDir, "tor", "site")
	backup := filepath.Join(s.dataDir, "tor", "site.regeneration-backup")
	if _, err := os.Lstat(backup); err == nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", "A previous Tor key backup already exists.", nil)
		return
	}
	preserved := false
	started, err := s.restartTorWithMutation(service, func() error {
		if err := os.Rename(site, backup); err != nil {
			return err
		}
		preserved = true
		return nil
	})
	if err != nil {
		if preserved {
			_ = os.RemoveAll(site)
			_ = os.Rename(backup, site)
			if started != nil {
				_, _ = s.restartTor(started)
			}
		}
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", "Tor failed to come back after regeneration: "+err.Error(), nil)
		return
	}
	if err := os.RemoveAll(backup); err != nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", "Tor regenerated its identity but the previous key backup could not be removed.", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"onion_address": started.OnionAddress(), "previous_address": previous}})
}

func (s *Server) restartTor(current *overlay.TorService) (*overlay.TorService, error) {
	if err := current.Close(); err != nil {
		return nil, err
	}
	return s.waitForTorRestart(current)
}

func (s *Server) restartTorWithMutation(current *overlay.TorService, mutate func() error) (*overlay.TorService, error) {
	if err := current.Close(); err != nil {
		return nil, err
	}
	mutationErr := mutate()
	started, restartErr := s.waitForTorRestart(current)
	return started, errors.Join(mutationErr, restartErr)
}

func (s *Server) waitForTorRestart(current *overlay.TorService) (*overlay.TorService, error) {
	deadline := time.NewTimer(90 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if next := s.currentTorService(); next != nil && next != current {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			status, err := next.RuntimeStatus(ctx)
			cancel()
			if err == nil && status.Running {
				return next, nil
			}
		}
		select {
		case <-deadline.C:
			return nil, fmt.Errorf("timed out waiting for the managed Tor service")
		case <-ticker.C:
		}
	}
}
