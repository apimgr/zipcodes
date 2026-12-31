package geoip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/health"
	"github.com/oschwald/maxminddb-golang"
)

func TestGeoIPDatabaseHealthRegistry(t *testing.T) {
	instanceMu.Lock()
	previous := instance
	instance = nil
	instanceMu.Unlock()
	t.Cleanup(func() {
		instanceMu.Lock()
		instance = previous
		instanceMu.Unlock()
	})
	if got := DatabaseHealth(); len(got) != 0 {
		t.Fatalf("health without a loaded instance = %#v", got)
	}
	if DatabaseAvailable("country") {
		t.Fatal("unloaded country database reports available")
	}
	instanceMu.Lock()
	instance = &GeoIP{}
	instanceMu.Unlock()
	if got := DatabaseHealth(); got["geoip_city_ipv4"] != "degraded" || got["geoip_city_ipv6"] != "degraded" || got["geoip_country"] != "degraded" || got["geoip_asn"] != "degraded" {
		t.Fatalf("health without readers = %#v", got)
	}
	registry := health.NewRegistry()
	if err := RegisterHealthChecks(registry); err != nil {
		t.Fatal(err)
	}
	results := registry.Results()
	if len(results) != 4 || results[0].Key != "geoip_city_ipv4" || results[0].Status != "degraded" || results[0].Critical || results[1].Key != "geoip_city_ipv6" || results[2].Key != "geoip_country" || results[3].Key != "geoip_asn" {
		t.Fatalf("health registry results = %#v", results)
	}
	if err := RegisterHealthChecks(registry); err == nil {
		t.Fatal("duplicate GeoIP checks were accepted")
	}
	directory := t.TempDir()
	paths := [4]string{
		filepath.Join(directory, "dbip-city-ipv4.mmdb"),
		filepath.Join(directory, "dbip-city-ipv6.mmdb"),
		filepath.Join(directory, "user-country.mmdb"),
		filepath.Join(directory, "origin-asn.mmdb"),
	}
	databaseIDs := []string{"city_ipv4", "city_ipv6", "country", "asn"}
	for index, path := range paths {
		if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeLastUpdated(directory, databaseIDs[index], time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	instanceMu.Lock()
	instance = &GeoIP{
		cityIPv4DB: &maxminddb.Reader{}, cityIPv6DB: &maxminddb.Reader{}, countryDB: &maxminddb.Reader{}, asnDB: &maxminddb.Reader{},
		paths: paths,
	}
	instanceMu.Unlock()
	if got := DatabaseHealth(); got["geoip_city_ipv4"] != "ok" || got["geoip_city_ipv6"] != "ok" || got["geoip_country"] != "ok" || got["geoip_asn"] != "ok" {
		t.Fatalf("health with current database files = %#v", got)
	}
	if !DatabaseAvailable("country") || DatabaseAvailable("unknown") {
		t.Fatal("database availability did not reflect the loaded country reader")
	}
	if err := os.WriteFile(filepath.Join(directory, "country.update_failed"), []byte("2026-01-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := DatabaseHealth(); got["geoip_city_ipv4"] != "ok" || got["geoip_city_ipv6"] != "ok" || got["geoip_country"] != "degraded" || got["geoip_asn"] != "ok" {
		t.Fatalf("independent health after country update failure = %#v", got)
	}
	if err := os.WriteFile(filepath.Join(directory, "country.update_failed"), []byte("error\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := DatabaseHealth(); got["geoip_city_ipv4"] != "ok" || got["geoip_city_ipv6"] != "ok" || got["geoip_country"] != "error" || got["geoip_asn"] != "ok" {
		t.Fatalf("permanent country source failure health = %#v", got)
	}
	if err := os.Remove(filepath.Join(directory, "country.update_failed")); err != nil {
		t.Fatal(err)
	}
	if err := writeLastUpdated(directory, "city_ipv4", time.Now().UTC().Add(-22*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := DatabaseHealth(); got["geoip_city_ipv4"] != "degraded" || got["geoip_city_ipv6"] != "ok" || got["geoip_country"] != "ok" || got["geoip_asn"] != "ok" {
		t.Fatalf("independent health with stale IPv4 data = %#v", got)
	}
	if err := os.Remove(filepath.Join(directory, "asn.last_updated")); err != nil {
		t.Fatal(err)
	}
	if got := DatabaseHealth(); got["geoip_city_ipv4"] != "degraded" || got["geoip_city_ipv6"] != "ok" || got["geoip_country"] != "ok" || got["geoip_asn"] != "degraded" {
		t.Fatalf("independent health without ASN update marker = %#v", got)
	}
	instanceMu.Lock()
	instance.paths[3] = filepath.Join(directory, "missing.mmdb")
	instanceMu.Unlock()
	if got := DatabaseHealth(); got["geoip_asn"] != "degraded" {
		t.Fatalf("health with missing database file = %#v", got)
	}
}

func TestGeoIPFailureHealthStatusClassifiesPermanentSourceFailures(t *testing.T) {
	for _, test := range []struct {
		status int
		want   string
	}{
		{http.StatusNotFound, "error"},
		{http.StatusGone, "error"},
		{http.StatusUnauthorized, "error"},
		{http.StatusForbidden, "error"},
		{http.StatusMethodNotAllowed, "error"},
		{http.StatusTooManyRequests, "degraded"},
		{http.StatusInternalServerError, "degraded"},
	} {
		err := fmt.Errorf("wrapped: %w", geoIPHTTPStatusError{status: test.status})
		if got := geoIPFailureHealthStatus(err); got != test.want {
			t.Errorf("geoIPFailureHealthStatus(%d) = %q, want %q", test.status, got, test.want)
		}
	}
	if got := geoIPFailureHealthStatus(errors.New("network timeout")); got != "degraded" {
		t.Fatalf("transient source failure health = %q, want degraded", got)
	}
}

func TestGeoIPMarkerWriteFailureRollsBackExistingDatabaseAndMarkers(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "user-country.mmdb")
	lastUpdatedPath := filepath.Join(directory, "country.last_updated")
	if err := os.WriteFile(databasePath, []byte("old database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lastUpdatedPath, []byte("2026-12-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	markerErr := errors.New("marker write failed")
	err := updateGeoIPDatabase(
		context.Background(), "unused", databasePath, directory, "country",
		func(_ context.Context, _, destination string) error {
			return os.WriteFile(destination, []byte("new database"), 0o600)
		},
		func(string, string, time.Time) error { return markerErr },
		writeGeoIPUpdateFailure,
		clearGeoIPUpdateFailure,
	)
	if !errors.Is(err, markerErr) {
		t.Fatalf("update error = %v, want marker write error", err)
	}
	assertFileContents(t, databasePath, "old database")
	assertFileContents(t, lastUpdatedPath, "2026-12-01T00:00:00Z\n")
	assertFileContents(t, filepath.Join(directory, "country.update_failed"), "degraded\n")
}

func TestGeoIPMarkerWriteFailureRemovesFirstLoadedDatabase(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "user-country.mmdb")
	lastUpdatedPath := filepath.Join(directory, "country.last_updated")
	markerErr := errors.New("marker write failed")
	err := updateGeoIPDatabase(
		context.Background(), "unused", databasePath, directory, "country",
		func(_ context.Context, _, destination string) error {
			return os.WriteFile(destination, []byte("new database"), 0o600)
		},
		func(string, string, time.Time) error { return markerErr },
		writeGeoIPUpdateFailure,
		clearGeoIPUpdateFailure,
	)
	if !errors.Is(err, markerErr) {
		t.Fatalf("update error = %v, want marker write error", err)
	}
	for _, path := range []string{databasePath, lastUpdatedPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("first-load rollback left %s: stat error %v", filepath.Base(path), err)
		}
	}
	assertFileContents(t, filepath.Join(directory, "country.update_failed"), "degraded\n")
}

func TestGeoIPSnapshotCleanupReportsRemovalFailure(t *testing.T) {
	directory := t.TempDir()
	backup := filepath.Join(directory, "rollback")
	if err := os.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "retained"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := (geoIPStateSnapshot{{backup: backup}}).cleanup()
	if err == nil || !strings.Contains(err.Error(), "remove GeoIP rollback snapshot") {
		t.Fatalf("cleanup error = %v, want a reported snapshot removal failure", err)
	}
}

func TestGeoIPSnapshotFailureCleansEarlierSnapshots(t *testing.T) {
	directory := t.TempDir()
	first := filepath.Join(directory, "country.mmdb")
	second := filepath.Join(directory, "not-a-file")
	if err := os.WriteFile(first, []byte("database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(second, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := snapshotGeoIPFiles(first, second); err == nil {
		t.Fatal("snapshotGeoIPFiles accepted a directory as a database file")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".geoip-rollback-") {
			t.Fatalf("partial snapshot was not cleaned: %q", entry.Name())
		}
	}
}

func TestGeoIPPermanentSourceFailureWithoutLiveDatabaseStaysDegraded(t *testing.T) {
	instanceMu.Lock()
	previous := instance
	instance = nil
	instanceMu.Unlock()
	t.Cleanup(func() {
		instanceMu.Lock()
		instance = previous
		instanceMu.Unlock()
	})
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "user-country.mmdb")
	if err := os.WriteFile(filepath.Join(directory, "country.update_failed"), []byte("error\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Initialize("", "", databasePath, ""); err == nil {
		t.Fatal("Initialize accepted an unavailable country database")
	}
	registry := health.NewRegistry()
	if err := RegisterHealthChecks(registry); err != nil {
		t.Fatal(err)
	}
	results := registry.Results()
	if len(results) != 4 || results[2].Key != "geoip_country" || results[2].Status != "degraded" {
		t.Fatalf("country health without a live database = %#v, want degraded", results)
	}
}

func assertFileContents(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", filepath.Base(path), got, want)
	}
}

func TestGeoIPLookupLifecycle(t *testing.T) {
	var nilGeoIP *GeoIP
	if _, err := nilGeoIP.Lookup("127.0.0.1"); err == nil {
		t.Fatal("nil GeoIP accepted lookup")
	}
	geo := &GeoIP{}
	if _, err := geo.Lookup("invalid"); err == nil {
		t.Fatal("Lookup accepted invalid IP")
	}
	for _, ip := range []string{"192.0.2.1", "2001:db8::1"} {
		location, err := geo.Lookup(ip)
		if err != nil || location.IP != ip {
			t.Fatalf("Lookup(%q) = %#v, %v", ip, location, err)
		}
	}
	if err := geo.Reload(filepath.Join(t.TempDir(), "missing.mmdb"), "", "", ""); err == nil {
		t.Fatal("Reload accepted missing database")
	}
	if err := geo.Close(); err != nil {
		t.Fatal(err)
	}
	if err := nilGeoIP.Close(); err != nil {
		t.Fatal(err)
	}
	if GetInstance() != nil {
		t.Fatal("unexpected GeoIP singleton")
	}
	if _, err := LookupIP("192.0.2.1"); err == nil {
		t.Fatal("LookupIP worked before initialization")
	}
}

func TestGeoIPHandlersAndFormatting(t *testing.T) {
	instance = nil
	request := httptest.NewRequest(http.MethodGet, "/?ip=192.0.2.1", nil)
	response := httptest.NewRecorder()
	LookupHandler(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("lookup status = %d", response.Code)
	}
	response = httptest.NewRecorder()
	LookupTextHandler(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("text lookup status = %d", response.Code)
	}
	if getClientIP(httptest.NewRequest(http.MethodGet, "/", nil)) == "" {
		t.Fatal("client IP was empty")
	}
	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "198.51.100.10:1234"
	request.Header.Set("X-Forwarded-For", " 192.0.2.1, 192.0.2.2")
	if got := getClientIP(request); got != "198.51.100.10" {
		t.Fatalf("untrusted X-Forwarded-For was honored: %q", got)
	}
	request.Header.Del("X-Forwarded-For")
	request.Header.Set("X-Real-IP", " 192.0.2.3 ")
	if got := getClientIP(request); got != "198.51.100.10" {
		t.Fatalf("untrusted X-Real-IP was honored: %q", got)
	}

	location := &Location{IP: "192.0.2.1", Country: "Example", CountryCode: "EX", City: "Town", Region: "Region One", Latitude: 1.25, Longitude: -2.5, Timezone: "UTC", ASN: 42, ASNOrg: "Example Net"}
	formatted := formatTextResponse(location)
	for _, field := range []string{"IP:", "Country: Example (EX)", "City: Town", "Region: Region One", "Coordinates: 1.25, -2.5", "Timezone: UTC", "ASN: 42 (Example Net)"} {
		if !strings.Contains(formatted, field) {
			t.Errorf("text response omitted %q: %s", field, formatted)
		}
	}
	encoded, err := json.Marshal(location)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(encoded, &result); err != nil {
		t.Fatal(err)
	}
	if result["region"] != "Region One" {
		t.Errorf("JSON location region = %#v, want %q", result["region"], "Region One")
	}
	if _, exists := result["state2"]; exists {
		t.Error("JSON location exposed raw state2 instead of the normalized region")
	}
	if formatFloat(1) != "1" || formatFloat(0) != "0" || formatUint(4) != "4" {
		t.Fatal("number formatting mismatch")
	}

	response = httptest.NewRecorder()
	BatchLookupHandler(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("batch method status = %d", response.Code)
	}
	response = httptest.NewRecorder()
	BatchLookupHandler(response, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{")))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid batch status = %d", response.Code)
	}
	tooMany, _ := json.Marshal(map[string][]string{"ips": make([]string, 101)})
	response = httptest.NewRecorder()
	BatchLookupHandler(response, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(tooMany))))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("oversized batch status = %d", response.Code)
	}
	response = httptest.NewRecorder()
	BatchLookupHandler(response, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"ips":["192.0.2.1"]}`)))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "results") {
		t.Fatalf("batch response = %d %s", response.Code, response.Body.String())
	}
}

func TestGeoIPErrorOmitsDetailsWithoutStructuredContext(t *testing.T) {
	response := httptest.NewRecorder()
	LookupHandler(response, httptest.NewRequest(http.MethodGet, "/?ip=not-an-ip", nil))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid lookup status = %d", response.Code)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["error"] != "GEOIP_LOOKUP_FAILED" {
		t.Fatalf("invalid lookup error = %#v", payload["error"])
	}
	if _, exists := payload["details"]; exists {
		t.Fatalf("unstructured GeoIP error contains details: %s", response.Body.String())
	}
}

func TestDatabaseDownloadHelpers(t *testing.T) {
	dir := t.TempDir()
	paths := GetDatabasePaths(dir)
	if !strings.Contains(paths.CityIPv4DB, filepath.Join("security", "geoip", "dbip-city-ipv4.mmdb")) || filepath.Base(paths.CountryDB) != "user-country.mmdb" || filepath.Base(paths.ASNDB) != "origin-asn.mmdb" {
		t.Fatalf("database path = %#v", paths)
	}
	if DatabasesExist(dir) {
		t.Fatal("DatabasesExist true before files were created")
	}
	if err := os.MkdirAll(filepath.Dir(paths.CityIPv4DB), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{paths.CityIPv4DB, paths.CityIPv6DB, paths.CountryDB, paths.ASNDB} {
		if err := os.WriteFile(path, []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if DatabasesExist(dir) {
		t.Fatal("DatabasesExist accepted invalid MMDB files")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(r.URL.Path[1:]))
	}))
	defer server.Close()
	destination := filepath.Join(t.TempDir(), "db.mmdb")
	if err := downloadFile(server.URL+"/ok", destination); err != nil {
		t.Fatal(err)
	}
	if err := downloadFile(server.URL+"/missing", filepath.Join(t.TempDir(), "missing.mmdb")); err == nil {
		t.Fatal("downloadFile accepted HTTP 404")
	}
	destination = filepath.Join(t.TempDir(), "verified.mmdb")
	validator := func(path string) bool {
		data, err := os.ReadFile(path)
		return err == nil && string(data) == "valid-mmdb"
	}
	if err := downloadValidatedFile(server.URL+"/valid-mmdb", destination, validator); err != nil {
		t.Fatal(err)
	}
	if err := downloadValidatedFile(server.URL+"/invalid", destination, validator); err == nil {
		t.Fatal("invalid MMDB candidate was accepted")
	}
	contents, err := os.ReadFile(destination)
	if err != nil || string(contents) != "valid-mmdb" {
		t.Fatalf("invalid candidate replaced existing database: %q, %v", contents, err)
	}
	if defaultTimeout <= 0 {
		t.Fatal("invalid timeout")
	}
}

func TestDownloadSelectedDatabasesContextStopsBeforeCreatingFiles(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	destination := filepath.Join(t.TempDir(), "geoip")
	if _, err := DownloadSelectedDatabasesContext(ctx, destination, true, true, true); err != context.Canceled {
		t.Fatalf("canceled download error = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("canceled download created destination: err=%v", err)
	}
}

func TestDownloadSelectedDatabasesDoesNotWriteProgressToConsole(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	originalStdout := os.Stdout
	os.Stdout = writer
	t.Cleanup(func() {
		os.Stdout = originalStdout
		_ = writer.Close()
		_ = reader.Close()
	})

	destination := filepath.Join(t.TempDir(), "geoip")
	_, downloadErr := downloadSelectedDatabasesContext(context.Background(), destination, false, true, false, func(context.Context, string, string) error {
		return os.ErrPermission
	})

	os.Stdout = originalStdout
	if downloadErr == nil {
		t.Fatal("failed download did not return an error")
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(output) != 0 {
		t.Fatalf("GeoIP download wrote to console: %q", output)
	}
}

func TestCityRegionPrefersTrimmedState1ThenState2(t *testing.T) {
	for _, test := range []struct {
		name   string
		record cityRecord
		want   string
	}{
		{name: "state1 wins", record: cityRecord{State1: "  First level  ", State2: "Second level"}, want: "First level"},
		{name: "state2 fallback", record: cityRecord{State1: "  ", State2: "  Second level  "}, want: "Second level"},
		{name: "both absent", record: cityRecord{State1: " ", State2: "\t"}, want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := cityRegion(test.record); got != test.want {
				t.Fatalf("cityRegion(%+v) = %q, want %q", test.record, got, test.want)
			}
		})
	}
}

func TestSaneMMDBMetadata(t *testing.T) {
	valid := maxminddb.Metadata{
		DatabaseType: "city ipv4", BinaryFormatMajorVersion: 2, IPVersion: 4,
		NodeCount: 1, RecordSize: 24, BuildEpoch: 1,
	}
	if !saneMMDBMetadata(valid, time.Unix(2, 0)) {
		t.Fatal("valid MMDB metadata was rejected")
	}
	invalid := valid
	invalid.DatabaseType = ""
	if saneMMDBMetadata(invalid, time.Unix(2, 0)) {
		t.Fatal("empty database type was accepted")
	}
	invalid = valid
	invalid.BuildEpoch = uint(time.Now().Add(48 * time.Hour).Unix())
	if saneMMDBMetadata(invalid, time.Now()) {
		t.Fatal("future build epoch was accepted")
	}
}

func TestExpectedMMDBUsesSourceSpecificNamesTypesAndAddresses(t *testing.T) {
	for _, test := range []struct {
		filename string
		typeName string
		address  string
	}{
		{"dbip-city-ipv4.mmdb", "city ipv4", "8.8.8.8"},
		{"dbip-city-ipv6.mmdb", "city ipv6", "2001:4860:4860::8888"},
		{"user-country.mmdb", "Country (compat=GeoLite2-Country)", "8.8.8.8"},
		{"origin-asn.mmdb", "ASN (compat=GeoLite2-ASN)", "8.8.8.8"},
	} {
		gotType, gotAddress, ok := expectedMMDB(test.filename)
		if !ok || gotType != test.typeName || gotAddress.String() != test.address {
			t.Errorf("expectedMMDB(%q) = %q, %v, %t; want %q, %s, true", test.filename, gotType, gotAddress, ok, test.typeName, test.address)
		}
	}
	for _, filename := range []string{"iptoasn-country.mmdb", "iptoasn-asn.mmdb"} {
		if _, _, ok := expectedMMDB(filename); ok {
			t.Errorf("legacy source filename %q was accepted", filename)
		}
	}
}
