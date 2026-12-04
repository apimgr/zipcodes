package geoip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/oschwald/maxminddb-golang"
)

const (
	// ip-location-db databases use the canonical CDN and release URLs.
	cityIPv4URL    = "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv4.mmdb"
	cityIPv6URL    = "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv6.mmdb"
	countryURL     = "https://github.com/sapics/ip-location-db/releases/download/latest/user-country.mmdb"
	asnURL         = "https://github.com/sapics/ip-location-db/releases/download/latest/origin-asn.mmdb"
	defaultTimeout = 300 * time.Second // 5 minutes for large downloads
)

// DatabaseFiles holds paths to downloaded database files
type DatabaseFiles struct {
	CityIPv4DB string
	CityIPv6DB string
	CountryDB  string
	ASNDB      string
}

// DownloadDatabases downloads the latest ip-location-db databases.
func DownloadDatabases(dataDir string) (*DatabaseFiles, error) {
	return DownloadDatabasesInDir(filepath.Join(dataDir, "security", "geoip"))
}

// DownloadDatabasesInDir downloads databases into the configured GeoIP directory.
func DownloadDatabasesInDir(geoipDir string) (*DatabaseFiles, error) {
	return DownloadSelectedDatabases(geoipDir, true, true, true)
}

// DownloadSelectedDatabases downloads only enabled database categories.
func DownloadSelectedDatabases(geoipDir string, cityEnabled, countryEnabled, asnEnabled bool) (*DatabaseFiles, error) {
	return DownloadSelectedDatabasesContext(context.Background(), geoipDir, cityEnabled, countryEnabled, asnEnabled)
}

// DownloadSelectedDatabasesContext downloads enabled categories until ctx is canceled.
func DownloadSelectedDatabasesContext(ctx context.Context, geoipDir string, cityEnabled, countryEnabled, asnEnabled bool) (*DatabaseFiles, error) {
	return downloadSelectedDatabasesContext(ctx, geoipDir, cityEnabled, countryEnabled, asnEnabled, downloadMMDBFileContext)
}

func downloadSelectedDatabasesContext(ctx context.Context, geoipDir string, cityEnabled, countryEnabled, asnEnabled bool, download func(context.Context, string, string) error) (*DatabaseFiles, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !cityEnabled && !countryEnabled && !asnEnabled {
		return nil, fmt.Errorf("no GeoIP database categories are enabled")
	}
	if err := os.MkdirAll(geoipDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create geoip directory: %w", err)
	}

	dbFiles := &DatabaseFiles{
		CityIPv4DB: filepath.Join(geoipDir, "dbip-city-ipv4.mmdb"),
		CityIPv6DB: filepath.Join(geoipDir, "dbip-city-ipv6.mmdb"),
		CountryDB:  filepath.Join(geoipDir, "user-country.mmdb"),
		ASNDB:      filepath.Join(geoipDir, "origin-asn.mmdb"),
	}

	databases := make(map[string]string)
	if cityEnabled {
		databases[dbFiles.CityIPv4DB] = cityIPv4URL
		databases[dbFiles.CityIPv6DB] = cityIPv6URL
	}
	if countryEnabled {
		databases[dbFiles.CountryDB] = countryURL
	}
	if asnEnabled {
		databases[dbFiles.ASNDB] = asnURL
	}

	paths := make([]string, 0, len(databases))
	for dbPath := range databases {
		paths = append(paths, dbPath)
	}
	sort.Strings(paths)
	var updateErrors []error
	for _, dbPath := range paths {
		if err := ctx.Err(); err != nil {
			return dbFiles, errors.Join(append(updateErrors, err)...)
		}
		url := databases[dbPath]
		filename := filepath.Base(dbPath)
		databaseID := databaseIDForPath(dbPath)
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			updateErrors = append(updateErrors, fmt.Errorf("prepare %s: %w", filename, err))
			continue
		}
		if err := download(ctx, url, dbPath); err != nil {
			if ctx.Err() != nil {
				return dbFiles, errors.Join(append(updateErrors, ctx.Err())...)
			}
			updateErrors = append(updateErrors, fmt.Errorf("failed to download %s: %w", filename, err))
			if markerErr := writeGeoIPUpdateFailure(geoipDir, databaseID); markerErr != nil {
				updateErrors = append(updateErrors, fmt.Errorf("record %s update failure: %w", databaseID, markerErr))
			}
			continue
		}
		if err := writeLastUpdated(geoipDir, databaseID, time.Now().UTC()); err != nil {
			updateErrors = append(updateErrors, fmt.Errorf("record %s update time: %w", databaseID, err))
			if markerErr := writeGeoIPUpdateFailure(geoipDir, databaseID); markerErr != nil {
				updateErrors = append(updateErrors, fmt.Errorf("record %s update failure: %w", databaseID, markerErr))
			}
			continue
		}
		if err := clearGeoIPUpdateFailure(geoipDir, databaseID); err != nil {
			updateErrors = append(updateErrors, fmt.Errorf("clear %s update failure: %w", databaseID, err))
			continue
		}
	}
	if len(updateErrors) > 0 {
		return dbFiles, errors.Join(updateErrors...)
	}

	return dbFiles, nil
}

func databaseIDForPath(path string) string {
	switch filepath.Base(path) {
	case "dbip-city-ipv4.mmdb":
		return "city_ipv4"
	case "dbip-city-ipv6.mmdb":
		return "city_ipv6"
	case "user-country.mmdb":
		return "country"
	case "origin-asn.mmdb":
		return "asn"
	default:
		return "unknown"
	}
}

func writeGeoIPUpdateFailure(geoipDir, databaseID string) error {
	file, err := os.CreateTemp(geoipDir, "."+databaseID+".update_failed-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := file.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := fmt.Fprintf(file, "%s\n", time.Now().UTC().Format(time.RFC3339)); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return replaceFile(temporaryPath, filepath.Join(geoipDir, databaseID+".update_failed"))
}

func clearGeoIPUpdateFailure(geoipDir, databaseID string) error {
	err := os.Remove(filepath.Join(geoipDir, databaseID+".update_failed"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func writeLastUpdated(geoipDir, databaseID string, updatedAt time.Time) error {
	file, err := os.CreateTemp(geoipDir, "."+databaseID+".last_updated-*.tmp")
	if err != nil {
		return err
	}
	path := file.Name()
	defer func() { _ = os.Remove(path) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := fmt.Fprintf(file, "%s\n", updatedAt.UTC().Format(time.RFC3339)); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return replaceFile(path, filepath.Join(geoipDir, databaseID+".last_updated"))
}

func downloadMMDBFileContext(ctx context.Context, url, destination string) error {
	return downloadValidatedFileContext(ctx, url, destination, validMMDB)
}

func downloadValidatedFile(url, destination string, valid func(string) bool) error {
	return downloadValidatedFileContext(context.Background(), url, destination, valid)
}

func downloadValidatedFileContext(ctx context.Context, url, destination string, valid func(string) bool) error {
	temporaryPath, err := downloadTemporaryFileContext(ctx, url, destination)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temporaryPath) }()
	if !valid(temporaryPath) {
		return fmt.Errorf("downloaded %s is not a valid MMDB; keeping the existing database", filepath.Base(destination))
	}
	return installTemporaryFile(temporaryPath, destination)
}

// downloadFile downloads a file and atomically replaces its destination.
func downloadFile(url, destination string) error {
	temporaryPath, err := downloadTemporaryFileContext(context.Background(), url, destination)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temporaryPath) }()
	return installTemporaryFile(temporaryPath, destination)
}

func downloadTemporaryFileContext(parent context.Context, url, destination string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, defaultTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	response, err := (&http.Client{Timeout: defaultTimeout}).Do(request)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download failed with status: %d", response.StatusCode)
	}
	if response.ContentLength > 500<<20 {
		return "", fmt.Errorf("download exceeds maximum allowed size")
	}
	outFile, err := os.CreateTemp(filepath.Dir(destination), ".geoip-*.tmp")
	if err != nil {
		return "", fmt.Errorf("failed to create temporary file: %w", err)
	}
	temporaryPath := outFile.Name()
	if err := outFile.Chmod(0o600); err != nil {
		_ = outFile.Close()
		_ = os.Remove(temporaryPath)
		return "", err
	}
	written, err := io.Copy(outFile, io.LimitReader(response.Body, (500<<20)+1))
	if err != nil {
		_ = outFile.Close()
		_ = os.Remove(temporaryPath)
		return "", fmt.Errorf("failed to write file: %w", err)
	}
	if written > 500<<20 {
		_ = outFile.Close()
		_ = os.Remove(temporaryPath)
		return "", fmt.Errorf("download exceeds maximum allowed size")
	}
	if err := outFile.Sync(); err != nil {
		_ = outFile.Close()
		_ = os.Remove(temporaryPath)
		return "", err
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return "", err
	}
	return temporaryPath, nil
}

func installTemporaryFile(temporaryPath, destination string) error {
	if err := replaceFile(temporaryPath, destination); err != nil {
		return fmt.Errorf("failed to replace downloaded database: %w", err)
	}
	return nil
}

// GetDatabasePaths returns the paths to the database files
func GetDatabasePaths(dataDir string) *DatabaseFiles {
	return GetDatabasePathsInDir(filepath.Join(dataDir, "security", "geoip"))
}

// GetDatabasePathsInDir returns paths under the configured GeoIP directory.
func GetDatabasePathsInDir(geoipDir string) *DatabaseFiles {
	return &DatabaseFiles{
		CityIPv4DB: filepath.Join(geoipDir, "dbip-city-ipv4.mmdb"),
		CityIPv6DB: filepath.Join(geoipDir, "dbip-city-ipv6.mmdb"),
		CountryDB:  filepath.Join(geoipDir, "user-country.mmdb"),
		ASNDB:      filepath.Join(geoipDir, "origin-asn.mmdb"),
	}
}

// DatabasesExist checks if all required databases exist
func DatabasesExist(dataDir string) bool {
	return DatabasesExistInDir(filepath.Join(dataDir, "security", "geoip"))
}

// DatabasesExistInDir reports whether all configured databases exist.
func DatabasesExistInDir(geoipDir string) bool {
	return DatabasesExistInDirFor(geoipDir, true, true, true)
}

// DatabasesExistInDirFor checks whether all enabled categories have usable files.
func DatabasesExistInDirFor(geoipDir string, cityEnabled, countryEnabled, asnEnabled bool) bool {
	paths := GetDatabasePathsInDir(geoipDir)
	if cityEnabled && (!validMMDB(paths.CityIPv4DB) || !validMMDB(paths.CityIPv6DB)) {
		return false
	}
	if countryEnabled && !validMMDB(paths.CountryDB) {
		return false
	}
	if asnEnabled && !validMMDB(paths.ASNDB) {
		return false
	}
	return cityEnabled || countryEnabled || asnEnabled
}

// validMMDB confirms a required database can be opened before it is reused.
func validMMDB(path string) bool {
	reader, err := maxminddb.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = reader.Close() }()
	return validMMDBReader(reader, path, time.Now())
}

func validMMDBReader(reader *maxminddb.Reader, path string, now time.Time) bool {
	expectedType, address, ok := expectedMMDB(path)
	if !ok || !saneMMDBMetadata(reader.Metadata, now) || reader.Metadata.DatabaseType != expectedType {
		return false
	}
	var record map[string]any
	if err := reader.Lookup(address, &record); err != nil {
		return false
	}
	return record != nil
}

func expectedMMDB(path string) (string, net.IP, bool) {
	switch filepath.Base(path) {
	case "dbip-city-ipv4.mmdb":
		return "city ipv4", net.ParseIP("8.8.8.8"), true
	case "dbip-city-ipv6.mmdb":
		return "city ipv6", net.ParseIP("2001:4860:4860::8888"), true
	case "user-country.mmdb":
		return "Country (compat=GeoLite2-Country)", net.ParseIP("8.8.8.8"), true
	case "origin-asn.mmdb":
		return "ASN (compat=GeoLite2-ASN)", net.ParseIP("8.8.8.8"), true
	default:
		return "", nil, false
	}
}

func saneMMDBMetadata(metadata maxminddb.Metadata, now time.Time) bool {
	if strings.TrimSpace(metadata.DatabaseType) == "" || metadata.BinaryFormatMajorVersion != 2 {
		return false
	}
	if metadata.IPVersion != 4 && metadata.IPVersion != 6 {
		return false
	}
	if metadata.NodeCount == 0 || (metadata.RecordSize != 24 && metadata.RecordSize != 28 && metadata.RecordSize != 32) {
		return false
	}
	return metadata.BuildEpoch > 0 && metadata.BuildEpoch <= uint(now.Add(24*time.Hour).Unix())
}
