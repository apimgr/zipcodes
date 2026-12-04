package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/overlay"
)

type torVanityStartRequest struct {
	Prefix  string `json:"prefix"`
	Workers int    `json:"workers,omitempty"`
}

func torControlMessage(r *http.Request, key string) string {
	return i18n.T(i18n.FromContext(r.Context()), key, nil)
}

func (s *Server) handleTorVanityStart(w http.ResponseWriter, r *http.Request) {
	if !isTorControlLoopback(r) || r.Method != http.MethodPost {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "NOT_FOUND", "message": torControlMessage(r, "errors.not_found")})
		return
	}
	manager := s.torVanityManager()
	if manager == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "SERVER_ERROR", "message": torControlMessage(r, "errors.service_unavailable")})
		return
	}
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "BAD_REQUEST", "message": torControlMessage(r, "errors.invalid_request")})
		return
	}
	var request torVanityStartRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || decoder.Decode(new(any)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "BAD_REQUEST", "message": torControlMessage(r, "errors.invalid_request")})
		return
	}
	if err := manager.Start(request.Prefix, request.Workers); err != nil {
		var conflict *overlay.VanityConflictError
		if errors.As(err, &conflict) {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "CONFLICT", "message": torControlMessage(r, "errors.vanity_search_running"), "details": map[string]any{"prefix": conflict.Prefix}})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "VALIDATION_FAILED", "message": torControlMessage(r, "errors.validation_failed"), "details": map[string]any{"field": "prefix"}})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "data": map[string]any{"state": "running", "prefix": request.Prefix, "workers": normalizedVanityWorkers(request.Workers)}})
}

func (s *Server) handleTorVanityStop(w http.ResponseWriter, r *http.Request) {
	if !isTorControlLoopback(r) || r.Method != http.MethodPost {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "NOT_FOUND", "message": torControlMessage(r, "errors.not_found")})
		return
	}
	var request struct{}
	if err := decodeTorControlJSON(w, r, &request); err != nil {
		torControlError(w, r, http.StatusBadRequest, "BAD_REQUEST", torControlMessage(r, "errors.invalid_request"), nil)
		return
	}
	manager := s.torVanityManager()
	if manager == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "SERVER_ERROR", "message": torControlMessage(r, "errors.service_unavailable")})
		return
	}
	stopped := manager.Stop()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"stopped": stopped, "candidates": manager.Status().Candidates}})
}

func (s *Server) handleTorStatus(w http.ResponseWriter, r *http.Request) {
	if !isTorControlLoopback(r) || r.Method != http.MethodGet {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "NOT_FOUND", "message": torControlMessage(r, "errors.not_found")})
		return
	}
	status := overlay.TorRuntimeStatus{OnionAddress: s.torHealthSnapshot().Hostname}
	s.overlayMu.RLock()
	service, manager := s.torService, s.torVanity
	s.overlayMu.RUnlock()
	if service != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		current, err := service.RuntimeStatus(ctx)
		cancel()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "SERVER_ERROR", "message": torControlMessage(r, "errors.service_unavailable")})
			return
		}
		status = current
	}
	vanity := overlay.VanityProgress{State: "idle"}
	if manager != nil {
		vanity = manager.Status()
	}
	data := map[string]any{
		"running": status.Running, "version": status.Version,
		"bootstrap_percent": status.BootstrapPercent, "circuit_established": status.CircuitEstablished,
		"vanity": vanity,
	}
	if status.PID > 0 {
		data["pid"] = status.PID
	}
	if status.OnionAddress != "" {
		data["onion_address"] = status.OnionAddress
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}

func (s *Server) handleTorValidate(w http.ResponseWriter, r *http.Request) {
	if !isTorControlLoopback(r) || r.Method != http.MethodPost {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "NOT_FOUND", "message": torControlMessage(r, "errors.not_found")})
		return
	}
	var request struct{}
	if err := decodeTorControlJSON(w, r, &request); err != nil {
		torControlError(w, r, http.StatusBadRequest, "BAD_REQUEST", torControlMessage(r, "errors.invalid_request"), nil)
		return
	}
	cfg := s.configSnapshot().Server.Tor
	issues := make([]map[string]string, 0)
	checked := overlay.TorConfig{
		Binary: cfg.Binary, StartupTimeout: cfg.StartupTimeout, BootstrapTimeout: cfg.BootstrapTimeout,
		UseNetwork: cfg.UseNetwork, MaxCircuits: cfg.MaxCircuits, CircuitTimeout: cfg.CircuitTimeout,
		SafeLogging: cfg.SafeLogging, MaxStreamsPerCircuit: cfg.MaxStreamsPerCircuit,
		CloseCircuitOnStreamLimit: cfg.CloseCircuitOnStreamLimit, BandwidthRate: cfg.BandwidthRate,
		BandwidthBurst: cfg.BandwidthBurst, MaxMonthlyBandwidth: cfg.MaxMonthlyBandwidth,
		NumIntroPoints: cfg.NumIntroPoints, VirtualPort: cfg.VirtualPort,
	}
	if err := overlay.ValidateTorConfig(checked); err != nil {
		issues = append(issues, map[string]string{"field": "server.tor", "message": torControlMessage(r, "errors.validation_failed")})
	}
	if binary := strings.TrimSpace(cfg.Binary); binary != "" {
		if _, err := overlay.ResolveTorBinary(binary); err != nil {
			issues = append(issues, map[string]string{"field": "server.tor.binary", "message": torControlMessage(r, "errors.service_unavailable")})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"valid": len(issues) == 0, "errors": issues}})
}

func (s *Server) handleTorVanityApply(w http.ResponseWriter, r *http.Request) {
	if !isTorControlLoopback(r) {
		torControlError(w, r, http.StatusNotFound, "NOT_FOUND", torControlMessage(r, "errors.not_found"), nil)
		return
	}
	var request torApplyRequest
	if err := decodeTorControlJSON(w, r, &request); err != nil {
		torControlError(w, r, http.StatusBadRequest, "BAD_REQUEST", torControlMessage(r, "errors.invalid_request"), nil)
		return
	}
	if !request.Confirm {
		torControlError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", torControlMessage(r, "errors.validation_failed"), map[string]any{"field": "confirm"})
		return
	}
	manager := s.torVanityManager()
	if manager == nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	service := s.currentTorService()
	if service == nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	prefix := request.Address
	if _, err := manager.ResolveCandidate(prefix); err != nil {
		if errors.Is(err, overlay.ErrVanityCandidateNotFound) {
			torControlError(w, r, http.StatusNotFound, "NOT_FOUND", torControlMessage(r, "errors.not_found"), nil)
		} else if errors.Is(err, overlay.ErrVanityCandidateAmbiguous) {
			matches := strings.TrimSpace(strings.TrimPrefix(err.Error(), overlay.ErrVanityCandidateAmbiguous.Error()+":"))
			torControlError(w, r, http.StatusConflict, "CONFLICT", torControlMessage(r, "errors.validation_failed"), map[string]any{"candidates": strings.Split(matches, ", ")})
		} else {
			torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		}
		return
	}
	var swap *overlay.VanityKeySwap
	var address string
	newService, err := s.restartTorWithMutation(service, func() error {
		var applyErr error
		swap, address, applyErr = manager.BeginApply(filepath.Join(s.dataDir, "tor", "site"), prefix)
		return applyErr
	})
	if err != nil && swap == nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	if err != nil || newService.OnionAddress() != address {
		if swap != nil && newService != nil {
			_, _ = s.restartTorWithMutation(newService, swap.Rollback)
		} else if swap != nil {
			_ = swap.Rollback()
		}
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	if err := swap.Commit(); err != nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"onion_address": address}})
}

func (s *Server) handleTorImportKeys(w http.ResponseWriter, r *http.Request) {
	if !isTorControlLoopback(r) {
		torControlError(w, r, http.StatusNotFound, "NOT_FOUND", torControlMessage(r, "errors.not_found"), nil)
		return
	}
	var request torImportRequest
	if err := decodeTorControlJSON(w, r, &request); err != nil {
		torControlError(w, r, http.StatusBadRequest, "BAD_REQUEST", torControlMessage(r, "errors.invalid_request"), nil)
		return
	}
	if !request.Confirm {
		torControlError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", torControlMessage(r, "errors.validation_failed"), map[string]any{"field": "confirm"})
		return
	}
	if !filepath.IsAbs(request.Path) {
		torControlError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", torControlMessage(r, "errors.invalid_request"), map[string]any{"field": "path"})
		return
	}
	manager := s.torVanityManager()
	service := s.currentTorService()
	if manager == nil || service == nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	address, err := manager.Import(request.Path)
	if err != nil {
		torControlError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", torControlMessage(r, "errors.validation_failed"), map[string]any{"field": "path"})
		return
	}
	var swap *overlay.VanityKeySwap
	newService, err := s.restartTorWithMutation(service, func() error {
		var applyErr error
		swap, address, applyErr = manager.BeginApply(filepath.Join(s.dataDir, "tor", "site"), address)
		return applyErr
	})
	if err != nil && swap == nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	if err != nil || newService.OnionAddress() != address {
		if swap != nil && newService != nil {
			_, _ = s.restartTorWithMutation(newService, swap.Rollback)
		} else if swap != nil {
			_ = swap.Rollback()
		}
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	if err := swap.Commit(); err != nil {
		torControlError(w, r, http.StatusInternalServerError, "SERVER_ERROR", torControlMessage(r, "errors.service_unavailable"), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"onion_address": address}})
}

func (s *Server) torVanityManager() *overlay.VanityManager {
	s.overlayMu.RLock()
	defer s.overlayMu.RUnlock()
	return s.torVanity
}

func isTorControlLoopback(r *http.Request) bool {
	peer := r.RemoteAddr
	if original, ok := r.Context().Value(originalPeerKey{}).(string); ok {
		peer = original
	}
	ip, valid := normalizeProxyIP(peer)
	return valid && ip.IsLoopback()
}

func normalizedVanityWorkers(workers int) int {
	if workers != 0 {
		return workers
	}
	return overlay.DefaultVanityWorkers()
}
