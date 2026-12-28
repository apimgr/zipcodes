package graphql

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/database"
	gql "github.com/graphql-go/graphql"
)

// ZIPStore provides the read-only data operations exposed by the GraphQL schema.
type ZIPStore interface {
	SearchByZipCode(int) (*database.Zipcode, error)
	SearchByPrefix(string) ([]database.Zipcode, error)
	SearchByStateAndCity(string, string) ([]database.Zipcode, error)
	SearchByCity(string) ([]database.Zipcode, error)
	SearchByState(string) ([]database.Zipcode, error)
	AutoComplete(string, int) ([]string, error)
	SearchWithinRadius(float64, float64, float64) ([]database.NearbyZipcode, error)
	GetRandom() (*database.Zipcode, error)
	GetStats() (map[string]interface{}, error)
}

type DatasetStore interface {
	GetDataset() ([]database.Zipcode, error)
}

type PublicReadStore interface {
	ReadPublic(name string) (any, error)
}

type SearchPageData struct {
	Results []database.Zipcode       `json:"results"`
	Nearby  []database.NearbyZipcode `json:"nearby"`
	Count   int                      `json:"count"`
	Stats   map[string]interface{}   `json:"stats"`
}

type PublicSearchStore interface {
	ReadSearch(args map[string]interface{}) (SearchPageData, error)
}

type Request struct {
	Query         string                 `json:"query"`
	OperationName string                 `json:"operationName"`
	Variables     map[string]interface{} `json:"variables"`
}

type callerIPContextKey struct{}

// ServeHTTP executes a query-only GraphQL request against the public ZIP store.
func ServeHTTP(w http.ResponseWriter, r *http.Request, store ZIPStore) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, HEAD, POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]interface{}{"errors": []map[string]string{{"message": i18n.T(i18n.FromContext(r.Context()), "errors.method_not_allowed", nil)}}})
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.TrimSpace(r.URL.Query().Get("query")) == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]interface{}{"errors": []map[string]string{{"message": i18n.T(i18n.FromContext(r.Context()), "web.docs.graphql.missing_query", nil)}}})
		return
	}
	request, err := DecodeRequest(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{"errors": []map[string]string{{"message": localizedRequestError(i18n.FromContext(r.Context()), err)}}})
		return
	}
	schema, err := NewSchema(store, i18n.FromContext(r.Context()))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"errors": []map[string]string{{"message": i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil)}}})
		return
	}
	result := gql.Do(gql.Params{
		Schema: schema, RequestString: request.Query, OperationName: request.OperationName,
		VariableValues: request.Variables, Context: context.WithValue(r.Context(), callerIPContextKey{}, callerIP(r)),
	})
	writeGraphQLResult(w, result, i18n.FromContext(r.Context()))
}

func DecodeRequest(w http.ResponseWriter, r *http.Request) (Request, error) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		request := Request{Query: r.URL.Query().Get("query"), OperationName: r.URL.Query().Get("operationName")}
		if rawVariables := r.URL.Query().Get("variables"); rawVariables != "" {
			if err := json.Unmarshal([]byte(rawVariables), &request.Variables); err != nil || request.Variables == nil {
				return Request{}, fmt.Errorf("variables must be a JSON object")
			}
		}
		return request, nil
	}
	if r.Method != http.MethodPost {
		return Request{}, fmt.Errorf("only GET and POST are supported")
	}
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if mediaType == "application/graphql" {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			return Request{}, fmt.Errorf("GraphQL request is too large or unreadable")
		}
		if strings.TrimSpace(string(body)) == "" {
			return Request{}, fmt.Errorf("query is required")
		}
		return Request{Query: string(body)}, nil
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return Request{}, fmt.Errorf("request must contain a valid GraphQL JSON document")
	}
	if strings.TrimSpace(request.Query) == "" {
		return Request{}, fmt.Errorf("query is required")
	}
	return request, nil
}

func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	w.Header().Set("Content-Type", "application/graphql-response+json; charset=utf-8")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(value)
}

func writeGraphQLResult(w http.ResponseWriter, result interface{}, language string) {
	encoded, err := json.Marshal(result)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"errors": []map[string]string{{"message": i18n.T(language, "errors.service_unavailable", nil)}}})
		return
	}
	var response map[string]interface{}
	if err := json.Unmarshal(encoded, &response); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"errors": []map[string]string{{"message": i18n.T(language, "errors.service_unavailable", nil)}}})
		return
	}
	if errors, ok := response["errors"].([]interface{}); ok && len(errors) > 0 {
		if _, hasData := response["data"]; !hasData {
			response["data"] = nil
		}
		for _, entry := range errors {
			graphqlError, ok := entry.(map[string]interface{})
			if !ok {
				continue
			}
			extensions, ok := graphqlError["extensions"].(map[string]interface{})
			if !ok {
				extensions = make(map[string]interface{})
				graphqlError["extensions"] = extensions
			}
			if _, exists := extensions["code"]; !exists {
				extensions["code"] = "GRAPHQL_EXECUTION_ERROR"
			}
			if _, exists := extensions["status"]; !exists {
				extensions["status"] = http.StatusInternalServerError
			}
		}
	}
	writeJSON(w, http.StatusOK, response)
}

func localizedRequestError(language string, err error) string {
	key := "errors.invalid_request"
	if err != nil {
		switch err.Error() {
		case "only GET and POST are supported":
			key = "errors.method_not_allowed"
		case "GraphQL request is too large or unreadable", "query is required":
			key = "errors.validation_failed"
		}
	}
	return i18n.T(language, key, nil)
}

func callerIP(r *http.Request) string {
	address, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return address
	}
	return r.RemoteAddr
}
