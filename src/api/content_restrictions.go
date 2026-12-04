package api

import (
	"net/http"

	"github.com/apimgr/zipcodes/src/common/contentpolicy"
	"github.com/apimgr/zipcodes/src/database"
)

func contentRestricted(r *http.Request, zipcode database.Zipcode) bool {
	return contentpolicy.Denies(r.Context(), "zipcode", zipcode.CanonicalID())
}

func filterZipcodes(r *http.Request, records []database.Zipcode) []database.Zipcode {
	filtered := make([]database.Zipcode, 0, len(records))
	for _, record := range records {
		if !contentRestricted(r, record) {
			filtered = append(filtered, record)
		}
	}
	return filtered
}

func filterNearbyZipcodes(r *http.Request, records []database.NearbyZipcode) []database.NearbyZipcode {
	filtered := make([]database.NearbyZipcode, 0, len(records))
	for _, record := range records {
		if !contentRestricted(r, record.Zipcode) {
			filtered = append(filtered, record)
		}
	}
	return filtered
}

func filterAutocomplete(r *http.Request, suggestions []string) []string {
	filtered := make([]string, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if len(suggestion) != 5 || !contentpolicy.Denies(r.Context(), "zipcode", suggestion) {
			filtered = append(filtered, suggestion)
		}
	}
	return filtered
}
