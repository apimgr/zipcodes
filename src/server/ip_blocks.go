package server

import (
	"log"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func (s *Server) ipBlockMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isI2PBackendRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		address := requestClientIP(r)
		cfg := s.configSnapshot()
		if requestIsAllowlisted(r) || isIPAllowlisted(cfg, address) {
			if s.db != nil {
				released, err := s.db.DeleteTemporaryIPBlock(address)
				if err != nil {
					log.Printf("WARN could not release allowlisted temporary IP block")
				} else if released {
					warnSecurityAuditFailure("IP block release", s.db.RecordAuditEventFromSource("security", "security.ip_unblocked", auditRequestSource(r), s.auditClientIP(r), "ip", address, map[string]any{"reason": "added to allowlist"}, true))
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		reason := permanentIPBlockReason(cfg, address)
		if reason == "" && s.db != nil {
			blocked, err := s.db.IsTemporaryIPBlocked(address, time.Now())
			if err != nil {
				writeRequestLimitError(w, r, http.StatusServiceUnavailable, "IP_BLOCK_STATUS_UNAVAILABLE", "errors.service_unavailable")
				return
			}
			if blocked {
				reason = "temporary security block"
			}
		}
		if reason == "" {
			next.ServeHTTP(w, r)
			return
		}
		lang := i18n.FromContext(r.Context())
		blockedTitle := i18n.T(lang, "web.error.request_blocked_title", nil)
		blockedMessage := i18n.T(lang, "web.error.request_blocked_message", nil)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			respondJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "FORBIDDEN", "message": blockedMessage})
			return
		}
		s.writePublicPageStatus(w, r, http.StatusForbidden, publicPage{Title: blockedTitle, PageHeading: blockedTitle, Lead: blockedMessage})
	})
}

func warnSecurityAuditFailure(action string, err error) {
	if err != nil {
		log.Printf("WARN could not record %s audit event", action)
	}
}

func permanentIPBlockReason(cfg *config.ServerConfig, address string) string {
	if cfg == nil {
		return ""
	}
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return ""
	}
	for _, entry := range cfg.Server.Security.IPBlock.Addresses {
		prefix, err := netip.ParsePrefix(entry.CIDR)
		if err == nil && prefix.Masked().Contains(ip.Unmap()) {
			reason := strings.TrimSpace(entry.Description)
			if reason == "" || reason == "(no description)" {
				return "permanent security block"
			}
			return reason
		}
	}
	return ""
}

func auditIPPolicyChanges(db *database.DB, previous, next config.SecurityConfig) {
	if db == nil {
		return
	}
	auditEntries := func(oldEntries, newEntries []config.AllowlistEntry, addAction, removeAction, targetType string) {
		oldByCIDR := make(map[string]config.AllowlistEntry, len(oldEntries))
		newByCIDR := make(map[string]config.AllowlistEntry, len(newEntries))
		for _, entry := range oldEntries {
			oldByCIDR[entry.CIDR] = entry
		}
		for _, entry := range newEntries {
			newByCIDR[entry.CIDR] = entry
		}
		for cidr, entry := range newByCIDR {
			if _, exists := oldByCIDR[cidr]; exists {
				continue
			}
			details := map[string]any{"description": entry.Description}
			if addAction == "security.ip_blocked" {
				details = map[string]any{"reason": entry.Description, "duration": "permanent"}
			}
			if err := db.RecordAuditEvent("security", addAction, "", targetType, cidr, details, true); err != nil {
				log.Printf("WARN could not audit configured security IP policy change")
			}
		}
		for cidr := range oldByCIDR {
			if _, exists := newByCIDR[cidr]; exists {
				continue
			}
			if err := db.RecordAuditEvent("security", removeAction, "", targetType, cidr, map[string]any{"reason": "removed from configuration"}, true); err != nil {
				log.Printf("WARN could not audit configured security IP policy change")
			}
		}
	}
	auditEntries(previous.Allowlist, next.Allowlist, "security.ip_allowlisted", "security.ip_allowlist_removed", "cidr")
	auditEntries(previous.IPBlock.Addresses, next.IPBlock.Addresses, "security.ip_blocked", "security.ip_unblocked", "ip")
}

func addedPermanentIPBlocks(previous, next []config.AllowlistEntry) []config.AllowlistEntry {
	existing := make(map[string]struct{}, len(previous))
	for _, entry := range previous {
		existing[entry.CIDR] = struct{}{}
	}
	added := make([]config.AllowlistEntry, 0)
	for _, entry := range next {
		if _, found := existing[entry.CIDR]; found {
			continue
		}
		existing[entry.CIDR] = struct{}{}
		added = append(added, entry)
	}
	return added
}

func releaseAllowlistedTemporaryIPBlocks(db *database.DB, cfg *config.ServerConfig) {
	if db == nil || cfg == nil {
		return
	}
	prefixes := make([]string, 0, len(cfg.Server.Security.Allowlist))
	for _, entry := range cfg.Server.Security.Allowlist {
		prefixes = append(prefixes, entry.CIDR)
	}
	blocks, err := db.ReleaseIPBlocksCoveredBy(prefixes)
	if err != nil {
		log.Printf("WARN could not release allowlisted temporary IP blocks")
		return
	}
	for _, block := range blocks {
		if err := db.RecordAuditEvent("security", "security.ip_unblocked", "", "ip", block.IP, map[string]any{"reason": "added to allowlist"}, true); err != nil {
			log.Printf("WARN could not audit allowlist IP block release")
		}
	}
}
