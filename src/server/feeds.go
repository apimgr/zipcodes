package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"net/http"
	"strconv"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
)

func (s *Server) handleAtomFeed(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	title := cfg.Server.SEO.Feed.Title
	if title == "" {
		title = cfg.Server.Branding.Title
	}
	if title == "" {
		title = config.DefaultConfig().Server.Branding.Title
	}
	updated := feedUpdated(s.buildDate)
	feed := struct {
		XMLName  xml.Name   `xml:"feed"`
		XMLNS    string     `xml:"xmlns,attr"`
		Title    string     `xml:"title"`
		Subtitle string     `xml:"subtitle,omitempty"`
		ID       string     `xml:"id"`
		Link     []atomLink `xml:"link"`
		Updated  string     `xml:"updated"`
	}{XMLNS: "http://www.w3.org/2005/Atom", Title: title, Subtitle: feedDescription(r, cfg), ID: BuildURL(r, "/feed.xml"), Link: []atomLink{{Href: BuildURL(r, "/feed.xml"), Rel: "self", Type: "application/atom+xml"}, {Href: BuildURL(r, "/"), Rel: "alternate"}}, Updated: updated}
	body, err := xml.Marshal(feed)
	if err != nil {
		http.Error(w, i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil), http.StatusInternalServerError)
		return
	}
	s.writeFeed(w, r, "application/atom+xml; charset=utf-8", append([]byte(xml.Header), append(body, '\n')...))
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
}

func (s *Server) handleRSSFeed(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	title := cfg.Server.SEO.Feed.Title
	if title == "" {
		title = cfg.Server.Branding.Title
	}
	if title == "" {
		title = config.DefaultConfig().Server.Branding.Title
	}
	description := feedDescription(r, cfg)
	feed := struct {
		XMLName xml.Name `xml:"rss"`
		Version string   `xml:"version,attr"`
		Channel struct {
			Title       string   `xml:"title"`
			Link        string   `xml:"link"`
			Description string   `xml:"description"`
			AtomLink    atomLink `xml:"http://www.w3.org/2005/Atom link"`
		} `xml:"channel"`
	}{Version: "2.0"}
	feed.Channel.Title = title
	feed.Channel.Link = BuildURL(r, "/")
	feed.Channel.Description = description
	feed.Channel.AtomLink = atomLink{Href: BuildURL(r, "/rss.xml"), Rel: "self", Type: "application/rss+xml"}
	body, err := xml.Marshal(feed)
	if err != nil {
		http.Error(w, i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil), http.StatusInternalServerError)
		return
	}
	s.writeFeed(w, r, "application/rss+xml; charset=utf-8", append([]byte(xml.Header), append(body, '\n')...))
}

func feedDescription(r *http.Request, cfg *config.ServerConfig) string {
	language := i18n.FromContext(r.Context())
	description := config.ResolveBrandingText(cfg.Server.Branding.Description, language, cfg.Server.I18N.DefaultLanguage)
	if description == "" {
		description = config.ResolveBrandingText(cfg.Server.Branding.Tagline, language, cfg.Server.I18N.DefaultLanguage)
	}
	return description
}

func (s *Server) writeFeed(w http.ResponseWriter, r *http.Request, contentType string, body []byte) {
	hash := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(hash[:]) + `"`
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", etag)
	if updated, err := time.Parse(time.RFC3339, s.buildDate); err == nil {
		modified := updated.UTC().Format(http.TimeFormat)
		w.Header().Set("Last-Modified", modified)
		if r.Header.Get("If-None-Match") == "" {
			if since, err := http.ParseTime(r.Header.Get("If-Modified-Since")); err == nil && !updated.UTC().After(since) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", stringLength(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func feedUpdated(buildDate string) string {
	if parsed, err := time.Parse(time.RFC3339, buildDate); err == nil {
		return parsed.UTC().Format(time.RFC3339)
	}
	return time.Unix(0, 0).UTC().Format(time.RFC3339)
}

func stringLength(length int) string { return strconv.Itoa(length) }
