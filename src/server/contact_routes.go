package server

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

// SetContactWorkflow installs the shared contact flow and standard page renderer.
func (s *Server) SetContactWorkflow(workflow *ContactWorkflow) {
	if workflow == nil {
		return
	}
	workflow.RenderPage = func(w http.ResponseWriter, r *http.Request, title, lead, body string) {
		s.writePublicPage(w, r, publicPage{
			Title:       title,
			PageHeading: title,
			Lead:        lead,
			Body:        template.HTML(body),
			NoIndex:     true,
		})
	}
	workflow.TorContactEmail = func() string { return s.configSnapshot().Server.Tor.ContactEmail }
	workflow.CSRFToken = csrfToken
	workflow.VerifyCSRF = s.verifyFormCSRF
	workflow.LocalPath = requestPath
	workflow.RouteExists = func(_ *http.Request, path string) bool {
		routeContext := chi.NewRouteContext()
		if !s.router.Match(routeContext, http.MethodGet, path) {
			return false
		}
		if strings.Contains(routeContext.RoutePattern(), "/zipcodes/{code}") {
			code, err := strconv.Atoi(routeContext.URLParam("code"))
			if err != nil {
				return false
			}
			found, err := s.db.SearchByZipCode(code)
			return err == nil && found != nil
		}
		return true
	}
	s.contactWorkflow = workflow
}

func (s *Server) handleContact(w http.ResponseWriter, r *http.Request) {
	if !s.configSnapshot().Server.Pages.Contact.Enabled {
		s.writeRequestError(w, r, http.StatusNotFound, "The requested page was not found.")
		return
	}
	if s.contactWorkflow == nil {
		s.writeRequestError(w, r, http.StatusServiceUnavailable, "Contact reporting is temporarily unavailable.")
		return
	}
	s.contactWorkflow.ServeContact(w, r)
}
