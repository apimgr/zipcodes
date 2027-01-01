package server

import "net/http"

func auditNetworkActorIP(pciDSS bool, address string) string {
	if !pciDSS {
		return ""
	}
	return address
}

func (s *Server) auditClientIP(r *http.Request) string {
	if s == nil || r == nil {
		return ""
	}
	config := s.configSnapshot()
	if config == nil {
		return ""
	}
	return auditNetworkActorIP(config.Compliance.PCIDSS, requestIP(r.RemoteAddr))
}
