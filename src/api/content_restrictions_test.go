package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/apimgr/zipcodes/src/common/contentpolicy"
	"github.com/apimgr/zipcodes/src/database"
)

func TestContentRestrictionsFilterEveryZIPRepresentation(t *testing.T) {
	ctx := contentpolicy.WithDenied(context.Background(), map[string]struct{}{"zipcode:90210": {}})
	request := httptest.NewRequest("GET", "/", nil).WithContext(ctx)
	zipcodes := []database.Zipcode{{Zip: "90210"}, {Zip: "10001"}}
	if got, want := filterZipcodes(request, zipcodes), []database.Zipcode{{Zip: "10001"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filterZipcodes() = %#v, want %#v", got, want)
	}
	nearby := []database.NearbyZipcode{{Zipcode: database.Zipcode{Zip: "90210"}}, {Zipcode: database.Zipcode{Zip: "10001"}}}
	if got := filterNearbyZipcodes(request, nearby); len(got) != 1 || got[0].Zipcode.Zip != "10001" {
		t.Fatalf("filterNearbyZipcodes() = %#v", got)
	}
	if got, want := filterAutocomplete(request, []string{"90210", "10001", "Beverly Hills"}), []string{"10001", "Beverly Hills"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filterAutocomplete() = %#v, want %#v", got, want)
	}
	response := httptest.NewRecorder()
	respondList[database.Zipcode](response, request, zipcodes)
	var payload struct {
		Data []database.Zipcode `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 1 || payload.Data[0].Zip != "10001" {
		t.Fatalf("restricted response data = %#v", payload.Data)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("country-specific response cache policy = %q, want no-store", got)
	}
}
