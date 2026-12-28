package server

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/geoip"
)

type geoIPPageData struct {
	Lang      string
	LookupIP  string
	Caller    *geoip.Location
	Result    *geoip.Location
	Error     string
	HasLookup bool
}

var geoIPPageTemplate = "template/page/geoip.tmpl"

func (s *Server) handleMePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if frontendPageFormat(r) == "json" {
		geoip.MeHandler(w, r)
		return
	}
	s.handleGeoIPPage(w, r)
}

func (s *Server) handleGeoIPPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if frontendPageFormat(r) == "json" {
		apiRequest := r.Clone(r.Context())
		apiURL := *r.URL
		apiURL.Path = s.apiBasePath() + "/geoip"
		apiURL.RawPath = ""
		apiRequest.URL = &apiURL
		geoip.LookupHandler(w, apiRequest)
		return
	}
	lang := i18n.FromContext(r.Context())
	data := geoIPPageData{Lang: lang}

	if callerIP := requestClientIP(r); callerIP != "" {
		data.Caller, _ = geoip.LookupOrIP(callerIP)
	}

	data.LookupIP = strings.TrimSpace(r.URL.Query().Get("ip"))
	data.HasLookup = r.URL.Query().Has("ip")
	status := http.StatusOK
	if data.HasLookup {
		if len(data.LookupIP) > 45 {
			data.Error = i18n.T(lang, "server_pages.geoip.invalid_ip", nil)
		} else if location, err := geoip.LookupOrIP(data.LookupIP); err != nil {
			data.Error = i18n.T(lang, "server_pages.geoip.invalid_ip", nil)
		} else {
			data.Result = location
		}
		if data.Error != "" {
			status = http.StatusBadRequest
		}
	}

	format := frontendPageFormat(r)
	if format == "text" {
		writeGeoIPPageText(w, data, status)
		return
	}

	body, err := renderPageTemplate(r, geoIPPageTemplate, "content", data)
	if err != nil {
		log.Printf("ERROR render GeoIP page template: %v", err)
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPageStatus(w, r, status, publicPage{
		Title:       i18n.T(lang, "server_pages.geoip.title", nil),
		PageHeading: i18n.T(lang, "server_pages.geoip.title", nil),
		Lead:        i18n.T(lang, "server_pages.geoip.lead", nil),
		Body:        body,
		NoIndex:     true,
	})
}

func writeGeoIPPageText(w http.ResponseWriter, data geoIPPageData, status int) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if data.Error != "" {
		w.WriteHeader(status)
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "server_pages.geoip.invalid_ip", nil))
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(i18n.T(data.Lang, "server_pages.geoip.title", nil) + "\n"))
	if data.Caller != nil {
		writeGeoIPLocationText(w, data.Lang, "server_pages.geoip.caller_heading", data.Caller)
	} else {
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "server_pages.geoip.caller_unavailable", nil))
	}
	if data.HasLookup && data.Result != nil {
		writeGeoIPLocationText(w, data.Lang, "server_pages.geoip.result_heading", data.Result)
	} else if data.HasLookup {
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "server_pages.geoip.no_result", nil))
	}
}

func writeGeoIPLocationText(w http.ResponseWriter, lang, headingKey string, location *geoip.Location) {
	_, _ = w.Write([]byte("\n" + i18n.T(lang, headingKey, nil) + "\n"))
	values := []struct{ key, value string }{
		{"server_pages.geoip.ip", location.IP},
		{"server_pages.geoip.country", location.Country},
		{"server_pages.geoip.country_code", location.CountryCode},
		{"server_pages.geoip.city", location.City},
		{"server_pages.geoip.region", location.Region},
		{"server_pages.geoip.coordinates", geoIPCoordinates(location)},
		{"server_pages.geoip.timezone", location.Timezone},
		{"server_pages.geoip.asn", geoIPASN(location)},
	}
	for _, item := range values {
		if item.value == "" {
			continue
		}
		_, _ = w.Write([]byte(i18n.T(lang, item.key, nil) + ": " + item.value + "\n"))
	}
}

func geoIPCoordinates(location *geoip.Location) string {
	if location.Latitude == 0 && location.Longitude == 0 {
		return ""
	}
	return strconv.FormatFloat(location.Latitude, 'f', -1, 64) + ", " + strconv.FormatFloat(location.Longitude, 'f', -1, 64)
}

func geoIPASN(location *geoip.Location) string {
	if location.ASN == 0 {
		return ""
	}
	value := strconv.FormatUint(uint64(location.ASN), 10)
	if location.ASNOrg != "" {
		value += fmt.Sprintf(" (%s)", location.ASNOrg)
	}
	return value
}
