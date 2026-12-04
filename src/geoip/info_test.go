package geoip

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oschwald/maxminddb-golang"
)

func TestDatabaseInfoContainsLoadedDatabaseMetadataOnly(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "city.mmdb")
	if err := os.WriteFile(path, []byte("database"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader := &maxminddb.Reader{}
	reader.Metadata.DatabaseType = "test-city"
	reader.Metadata.BuildEpoch = 12345
	active := &GeoIP{cityIPv4DB: reader, paths: [4]string{path}}

	info := active.DatabaseInfo()
	if len(info.Databases) != 1 {
		t.Fatalf("database info = %+v", info)
	}
	got := info.Databases[0]
	if got.File != "city.mmdb" || got.DatabaseType != "test-city" || got.BuildEpoch != 12345 || got.Size != int64(len("database")) {
		t.Fatalf("database metadata = %+v", got)
	}
	if info := (*GeoIP)(nil).DatabaseInfo(); info.Databases == nil || len(info.Databases) != 0 {
		t.Fatalf("nil GeoIP info = %+v", info)
	}
}
