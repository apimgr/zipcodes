package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"

	"github.com/apimgr/zipcodes/src/common/contentpolicy"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/database"
	graphqlapi "github.com/apimgr/zipcodes/src/graphql"
)

type graphQLStore struct {
	graphqlapi.ZIPStore
	dataset []byte
	server  *Server
	request *http.Request
}

func (store graphQLStore) ReadSearch(args map[string]interface{}) (graphqlapi.SearchPageData, error) {
	query := url.Values{}
	for _, name := range []string{"q", "zip", "radius", "lat", "lng"} {
		if value := graphQLSearchArgument(args[name]); value != "" {
			query.Set(name, value)
		}
	}
	request := store.request.Clone(store.request.Context())
	request.Method = http.MethodGet
	request.URL.Path = store.server.apiBasePath() + "/search"
	request.URL.RawPath = ""
	request.URL.RawQuery = query.Encode()
	request.Header.Set("Accept", "application/json")
	recorder := httptest.NewRecorder()
	store.server.handleSearchAPI(recorder, request)
	if recorder.Code >= http.StatusBadRequest {
		code := publicReadErrorCode(recorder.Body.Bytes())
		message := i18n.T(i18n.FromContext(store.request.Context()), "web.docs.graphql.schema.public_read_unavailable", nil)
		return graphqlapi.SearchPageData{}, graphqlapi.NewResolverError(message, code, recorder.Code)
	}
	var envelope struct {
		Data graphqlapi.SearchPageData `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		return graphqlapi.SearchPageData{}, fmt.Errorf("%s", i18n.T(i18n.FromContext(store.request.Context()), "web.docs.graphql.schema.public_read_unavailable", nil))
	}
	return envelope.Data, nil
}

func graphQLSearchArgument(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return ""
	}
}

func (store graphQLStore) ReadPublic(name string) (any, error) {
	path := ""
	var handler http.HandlerFunc
	switch name {
	case "apiRoot":
		path, handler = store.server.apiBasePath(), store.server.handleAPIRoot
	case "apiAutodiscover":
		path, handler = store.server.apiBasePath()+"/autodiscover", store.server.handleAutoDiscover
	case "health":
		path, handler = store.server.apiBasePath()+"/server/healthz", store.server.handleHealth
	case "homepage":
		path, handler = store.server.apiBasePath()+"/homepage", store.server.handleHomepage
	case "serverAbout":
		path, handler = store.server.apiBasePath()+"/server/about", store.server.handleAbout
	case "serverHelp":
		path, handler = store.server.apiBasePath()+"/server/help", store.server.handleHelp
	case "serverHelpMcp":
		path, handler = store.server.apiBasePath()+"/server/help/mcp", store.server.handleMCPHelp
	case "serverPrivacy":
		path, handler = store.server.apiBasePath()+"/server/privacy", store.server.handlePrivacy
	case "serverTerms":
		path, handler = store.server.apiBasePath()+"/server/terms", store.server.handleTerms
	case "serverDpo":
		path, handler = store.server.apiBasePath()+"/server/dpo", store.server.handleDPO
	case "serverSecurity":
		path, handler = store.server.apiBasePath()+"/server/security", store.server.handleSecurityOverview
	case "serverSecurityPolicy":
		path, handler = store.server.apiBasePath()+"/server/security/policy", store.server.handleSecurityPolicy
	case "serverSecurityThanks":
		path, handler = store.server.apiBasePath()+"/server/security/thanks", store.server.handleSecurityThanks
	default:
		return nil, fmt.Errorf("%s", i18n.T(i18n.FromContext(store.request.Context()), "web.docs.graphql.schema.public_read_unavailable", nil))
	}
	request := store.request.Clone(store.request.Context())
	request.Method = http.MethodGet
	request.URL.Path = path
	request.URL.RawPath = ""
	request.URL.RawQuery = ""
	request.Header.Set("Accept", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code >= http.StatusBadRequest {
		code := publicReadErrorCode(recorder.Body.Bytes())
		message := i18n.T(i18n.FromContext(store.request.Context()), "web.docs.graphql.schema.public_read_unavailable", nil)
		return nil, graphqlapi.NewResolverError(message, code, recorder.Code)
	}
	var result any
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		return nil, fmt.Errorf("%s", i18n.T(i18n.FromContext(store.request.Context()), "web.docs.graphql.schema.public_read_unavailable", nil))
	}
	if envelope, ok := result.(map[string]any); ok {
		if data, exists := envelope["data"]; exists {
			return data, nil
		}
	}
	return result, nil
}

func publicReadErrorCode(body []byte) string {
	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		return "SERVER_ERROR"
	}
	switch value := response["error"].(type) {
	case string:
		if value != "" {
			return value
		}
	case map[string]any:
		if code, ok := value["code"].(string); ok && code != "" {
			return code
		}
	}
	return "SERVER_ERROR"
}

func (store graphQLStore) GetDataset() ([]database.Zipcode, error) {
	var records []database.Zipcode
	if err := json.Unmarshal(store.dataset, &records); err != nil {
		return nil, err
	}
	return store.filterZipcodes(records), nil
}

func (store graphQLStore) filterZipcodes(records []database.Zipcode) []database.Zipcode {
	filtered := make([]database.Zipcode, 0, len(records))
	for _, record := range records {
		if !contentpolicy.Denies(store.request.Context(), "zipcode", record.CanonicalID()) {
			filtered = append(filtered, record)
		}
	}
	return filtered
}

func (store graphQLStore) SearchByZipCode(code int) (*database.Zipcode, error) {
	record, err := store.ZIPStore.SearchByZipCode(code)
	if err != nil || record == nil || contentpolicy.Denies(store.request.Context(), "zipcode", record.CanonicalID()) {
		return nil, err
	}
	return record, nil
}

func (store graphQLStore) SearchByPrefix(prefix string) ([]database.Zipcode, error) {
	records, err := store.ZIPStore.SearchByPrefix(prefix)
	return store.filterZipcodes(records), err
}

func (store graphQLStore) SearchByStateAndCity(state, city string) ([]database.Zipcode, error) {
	records, err := store.ZIPStore.SearchByStateAndCity(state, city)
	return store.filterZipcodes(records), err
}

func (store graphQLStore) SearchByCity(city string) ([]database.Zipcode, error) {
	records, err := store.ZIPStore.SearchByCity(city)
	return store.filterZipcodes(records), err
}

func (store graphQLStore) SearchByState(state string) ([]database.Zipcode, error) {
	records, err := store.ZIPStore.SearchByState(state)
	return store.filterZipcodes(records), err
}

func (store graphQLStore) AutoComplete(query string, limit int) ([]string, error) {
	suggestions, err := store.ZIPStore.AutoComplete(query, limit)
	filtered := make([]string, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if !contentpolicy.Denies(store.request.Context(), "zipcode", suggestion) {
			filtered = append(filtered, suggestion)
		}
	}
	return filtered, err
}

func (store graphQLStore) SearchWithinRadius(latitude, longitude, radius float64) ([]database.NearbyZipcode, error) {
	records, err := store.ZIPStore.SearchWithinRadius(latitude, longitude, radius)
	filtered := make([]database.NearbyZipcode, 0, len(records))
	for _, record := range records {
		if !contentpolicy.Denies(store.request.Context(), "zipcode", record.Zipcode.CanonicalID()) {
			filtered = append(filtered, record)
		}
	}
	return filtered, err
}

func (store graphQLStore) GetRandom() (*database.Zipcode, error) {
	record, err := store.ZIPStore.GetRandom()
	if err != nil || record == nil || contentpolicy.Denies(store.request.Context(), "zipcode", record.CanonicalID()) {
		return nil, err
	}
	return record, nil
}

func (s *Server) serveGraphQL(w http.ResponseWriter, r *http.Request) {
	graphqlapi.ServeHTTP(w, r, graphQLStore{ZIPStore: s.db, dataset: s.zipcodesData, server: s, request: r})
}
