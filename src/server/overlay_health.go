package server

import (
	"context"
	"encoding/hex"
	"net"
	"net/http"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

func (s *Server) torRequestMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = s.markTorRequest(r)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) markTorRequest(r *http.Request) *http.Request {
	if isTorRequest(r) {
		return r
	}
	onion := s.torRuntimeAddress()
	if onion != "" {
		host, _ := candidateHost(r.Host)
		if strings.EqualFold(host, onion) {
			ctx := r.Context()
			if _, ok := ctx.Value(originalPeerKey{}).(string); !ok {
				ctx = context.WithValue(ctx, originalPeerKey{}, r.RemoteAddr)
			}
			ctx = context.WithValue(ctx, trustedPeerKey{}, false)
			ctx = context.WithValue(ctx, torRequestKey{}, onion)
			ctx = i18n.WithTorTimeZone(ctx)
			if circuit := torCircuitIdentity(r.RemoteAddr); circuit != "" {
				ctx = context.WithValue(ctx, torCircuitKey{}, circuit)
				r.RemoteAddr = "tor:" + circuit
			} else {
				r.RemoteAddr = "tor"
			}
			r = r.WithContext(ctx)
			// The managed Tor backend is not the visitor. Keep only Tor's
			// opaque circuit token, or the specified sentinel when unavailable.
		}
	}
	return r
}

// torRuntimeAddress returns the active Tor hostname for request classification.
// Publication remains separately gated by tor.publish_address.
func (s *Server) torRuntimeAddress() string {
	s.overlayMu.RLock()
	defer s.overlayMu.RUnlock()
	if !s.torEnabled {
		return ""
	}
	return s.torAddress
}

type torCircuitKey struct{}

func torCircuitIdentity(remoteAddress string) string {
	host, _, err := net.SplitHostPort(remoteAddress)
	if err != nil {
		host = strings.Trim(remoteAddress, "[]")
	}
	ip := net.ParseIP(host).To16()
	if ip == nil || ip[0] != 0xfc {
		return ""
	}
	return hex.EncodeToString(ip[8:])
}

func isTorRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	address, ok := r.Context().Value(torRequestKey{}).(string)
	return ok && strings.TrimSpace(address) != ""
}

func isI2PRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	address, ok := r.Context().Value(i2pRequestKey{}).(string)
	return ok && strings.TrimSpace(address) != ""
}

func (s *Server) SetTorState(enabled bool, state, address string) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.overlayMu.Lock()
	s.torEnabled = enabled
	s.torState = state
	s.torAddress = address
	s.overlayMu.Unlock()
	s.healthValid = false
}

func (s *Server) torHealthSnapshot() healthTor {
	s.overlayMu.RLock()
	enabled, state, address := s.torEnabled, s.torState, s.torAddress
	s.overlayMu.RUnlock()
	switch state {
	case "":
		if enabled {
			state = "error"
		} else {
			state = "no_provider"
		}
	case "disabled":
		state = "disabled"
	case "no_provider":
		state = "no_provider"
	case "starting", "bootstrapping", "building":
		if state == "bootstrapping" {
			state = "starting"
		}
	case "healthy", "running":
		state = "running"
	case "unavailable", "error":
		state = "error"
	default:
		state = "error"
	}
	status := "disabled"
	switch state {
	case "starting", "building":
		status = "starting"
	case "running":
		status = "healthy"
	case "error":
		status = "unavailable"
	}
	running := status == "healthy"
	cfg := s.configSnapshot()
	if cfg == nil || !cfg.Tor.PublishAddress {
		address = ""
	}
	if !enabled {
		running = false
		status = "disabled"
		address = ""
	}
	if !enabled && state != "no_provider" {
		state = "disabled"
	}
	return healthTor{Enabled: enabled, Running: running, State: state, Status: status, Hostname: address}
}

func (s *Server) SetI2PState(enabled bool, provider, state, address string) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	s.overlayMu.Lock()
	s.i2pEnabled = enabled
	s.i2pProvider = provider
	s.i2pState = state
	s.i2pAddress = address
	s.overlayMu.Unlock()
	s.healthValid = false
}

func (s *Server) i2pHealthSnapshot() healthI2P {
	s.overlayMu.RLock()
	enabled, provider, state, address := s.i2pEnabled, s.i2pProvider, s.i2pState, s.i2pAddress
	s.overlayMu.RUnlock()
	if state == "" {
		state = "disabled"
	}
	if provider == "" {
		provider = "none"
	}
	if state == "no_provider" {
		enabled = false
		provider = "none"
	} else if !enabled {
		state = "disabled"
		provider = "none"
	}
	status := "disabled"
	switch state {
	case "starting", "building":
		status = "starting"
	case "running":
		status = "healthy"
	case "error":
		status = "unavailable"
	}
	running := status == "healthy"
	cfg := s.configSnapshot()
	if cfg == nil || !cfg.I2P.PublishAddress {
		address = ""
	}
	if !enabled {
		running = false
		status = "disabled"
		address = ""
	}
	return healthI2P{Enabled: enabled, Running: running, State: state, Status: status, Hostname: address, Provider: provider}
}

func (s *Server) i2pCanonicalAddress() string {
	if s == nil {
		return ""
	}
	s.overlayMu.RLock()
	defer s.overlayMu.RUnlock()
	if !s.i2pEnabled || s.i2pState != "running" {
		return ""
	}
	return s.i2pAddress
}
