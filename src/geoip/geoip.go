package geoip

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/common/health"
	"github.com/oschwald/maxminddb-golang"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

// GeoIP owns readers for the CC BY 4.0 ip-location-db databases.
type GeoIP struct {
	cityIPv4DB *maxminddb.Reader
	cityIPv6DB *maxminddb.Reader
	countryDB  *maxminddb.Reader
	asnDB      *maxminddb.Reader
	paths      [4]string
	mu         sync.RWMutex
}

type cityRecord struct {
	City        string  `maxminddb:"city"`
	CountryCode string  `maxminddb:"country_code"`
	State1      string  `maxminddb:"state1"`
	State2      string  `maxminddb:"state2"`
	Postcode    string  `maxminddb:"postcode"`
	Latitude    float64 `maxminddb:"latitude"`
	Longitude   float64 `maxminddb:"longitude"`
	Timezone    string  `maxminddb:"timezone"`
}

type countryRecord struct {
	Country countryISO `maxminddb:"country"`
}

type countryISO struct {
	ISOCode string `maxminddb:"iso_code"`
}

type asnRecord struct {
	Number       uint   `maxminddb:"autonomous_system_number"`
	Organization string `maxminddb:"autonomous_system_organization"`
}

// Location represents the available approximate location for an IP address.
type Location struct {
	IP          string  `json:"ip"`
	Country     string  `json:"country"`
	CountryCode string  `json:"country_code"`
	City        string  `json:"city"`
	Region      string  `json:"region"`
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
	Timezone    string  `json:"timezone"`
	ASN         uint    `json:"asn,omitempty"`
	ASNOrg      string  `json:"asn_org,omitempty"`
}

var (
	instance   *GeoIP
	instanceMu sync.RWMutex
)

// Initialize opens the configured MMDB files and replaces the active readers.
func Initialize(cityIPv4DBPath, cityIPv6DBPath, countryDBPath, asnDBPath string) error {
	readers := make([]*maxminddb.Reader, 4)
	paths := []string{cityIPv4DBPath, cityIPv6DBPath, countryDBPath, asnDBPath}
	var openErrors []error
	for index, path := range paths {
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			openErrors = append(openErrors, fmt.Errorf("GeoIP database %q is unavailable: %w", path, err))
			continue
		}
		reader, err := maxminddb.Open(path)
		if err != nil {
			openErrors = append(openErrors, fmt.Errorf("failed to open GeoIP database %q: %w", path, err))
			continue
		}
		if !validMMDBReader(reader, path, time.Now()) {
			_ = reader.Close()
			openErrors = append(openErrors, fmt.Errorf("GeoIP database %q failed MMDB metadata or known-address validation", path))
			continue
		}
		readers[index] = reader
	}
	if readers[0] == nil && readers[1] == nil && readers[2] == nil && readers[3] == nil {
		return errors.Join(append([]error{fmt.Errorf("no valid GeoIP databases are available")}, openErrors...)...)
	}
	initialized := &GeoIP{cityIPv4DB: readers[0], cityIPv6DB: readers[1], countryDB: readers[2], asnDB: readers[3], paths: [4]string{cityIPv4DBPath, cityIPv6DBPath, countryDBPath, asnDBPath}}
	instanceMu.Lock()
	previous := instance
	instance = initialized
	instanceMu.Unlock()
	if previous != nil {
		_ = previous.Close()
	}
	return errors.Join(openErrors...)
}

// Disable closes the current readers and makes all local GeoIP lookups unavailable.
func Disable() error {
	instanceMu.Lock()
	previous := instance
	instance = nil
	instanceMu.Unlock()
	return previous.Close()
}

// DatabaseHealth reports public-safe status values for the loaded datasets.
// A last-known database becomes degraded after three missed weekly updates.
func DatabaseHealth() map[string]string {
	instanceMu.RLock()
	current := instance
	instanceMu.RUnlock()
	if current == nil {
		return map[string]string{}
	}
	current.mu.RLock()
	defer current.mu.RUnlock()
	result := make(map[string]string, 4)
	result["geoip_city_ipv4"] = databaseHealth(current.cityIPv4DB, current.paths[0], "city_ipv4")
	result["geoip_city_ipv6"] = databaseHealth(current.cityIPv6DB, current.paths[1], "city_ipv6")
	result["geoip_country"] = databaseHealth(current.countryDB, current.paths[2], "country")
	result["geoip_asn"] = databaseHealth(current.asnDB, current.paths[3], "asn")
	return result
}

func DatabaseAvailable(databaseID string) bool {
	instanceMu.RLock()
	current := instance
	instanceMu.RUnlock()
	if current == nil {
		return false
	}
	current.mu.RLock()
	defer current.mu.RUnlock()
	switch databaseID {
	case "city_ipv4":
		return current.cityIPv4DB != nil
	case "city_ipv6":
		return current.cityIPv6DB != nil
	case "country":
		return current.countryDB != nil
	case "asn":
		return current.asnDB != nil
	default:
		return false
	}
}

func databaseHealth(reader *maxminddb.Reader, path, databaseID string) string {
	updatedAt, updated := lastSuccessfulUpdate(path, databaseID)
	failureStatus := geoIPUpdateFailureStatus(path, databaseID)
	if failureStatus == "error" && reader != nil {
		return "error"
	}
	updateFailed := failureStatus == "degraded"
	return databaseCategoryHealth(reader, path, updatedAt, updated, updateFailed)
}

// RegisterHealthChecks installs one non-critical check for each GeoIP database.
func RegisterHealthChecks(registry *health.Registry) error {
	for _, name := range []string{"city_ipv4", "city_ipv6", "country", "asn"} {
		name := name
		if err := registry.Register("geoip_"+name, false, func() string {
			status := DatabaseHealth()["geoip_"+name]
			if status == "" {
				return "degraded"
			}
			return status
		}); err != nil {
			return err
		}
	}
	return nil
}

func databaseCategoryHealth(reader *maxminddb.Reader, path string, updatedAt time.Time, updated, updateFailed bool) string {
	if reader == nil || path == "" {
		return "degraded"
	}
	if _, err := os.Stat(path); err != nil {
		return "degraded"
	}
	if updateFailed || !updated || time.Since(updatedAt) > 21*24*time.Hour {
		return "degraded"
	}
	return "ok"
}

func geoIPUpdateFailureStatus(path, databaseID string) string {
	if path == "" {
		return ""
	}
	value, err := os.ReadFile(filepath.Join(filepath.Dir(path), databaseID+".update_failed"))
	if err != nil {
		return ""
	}
	if strings.TrimSpace(string(value)) == "error" {
		return "error"
	}
	return "degraded"
}

func lastSuccessfulUpdate(path, databaseID string) (time.Time, bool) {
	if path == "" {
		return time.Time{}, false
	}
	value, err := os.ReadFile(filepath.Join(filepath.Dir(path), databaseID+".last_updated"))
	if err != nil {
		return time.Time{}, false
	}
	updatedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(string(value)))
	if err != nil || updatedAt.After(time.Now().Add(time.Minute)) {
		return time.Time{}, false
	}
	return updatedAt, true
}

// GetInstance returns the active GeoIP reader set.
func GetInstance() *GeoIP {
	instanceMu.RLock()
	defer instanceMu.RUnlock()
	return instance
}

// Lookup queries the local IP-location databases without making network requests.
func (g *GeoIP) Lookup(ip string) (*Location, error) {
	if g == nil {
		return nil, fmt.Errorf("GeoIP not initialized")
	}
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return nil, fmt.Errorf("invalid IP address")
	}
	if !isPublicAddress(parsedIP) {
		return &Location{IP: parsedIP.String()}, nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	location := &Location{IP: parsedIP.String()}
	var cityDB *maxminddb.Reader
	if parsedIP.To4() != nil {
		cityDB = g.cityIPv4DB
	} else {
		cityDB = g.cityIPv6DB
	}
	if cityDB != nil {
		var record cityRecord
		if err := cityDB.Lookup(parsedIP, &record); err == nil {
			location.City = record.City
			location.Region = cityRegion(record)
			location.CountryCode = record.CountryCode
			location.Latitude = record.Latitude
			location.Longitude = record.Longitude
			location.Timezone = record.Timezone
		}
	}
	if location.CountryCode == "" && g.countryDB != nil {
		var record countryRecord
		if err := g.countryDB.Lookup(parsedIP, &record); err == nil {
			location.CountryCode = record.Country.ISOCode
		}
	}
	if location.CountryCode != "" {
		if region, err := language.ParseRegion(location.CountryCode); err == nil {
			location.Country = display.English.Regions().Name(region)
		}
	}
	if g.asnDB != nil {
		var record asnRecord
		if err := g.asnDB.Lookup(parsedIP, &record); err == nil {
			location.ASN = record.Number
			location.ASNOrg = record.Organization
		}
	}
	return location, nil
}

func cityRegion(record cityRecord) string {
	if region := strings.TrimSpace(record.State1); region != "" {
		return region
	}
	return strings.TrimSpace(record.State2)
}

// Reload replaces all active database readers with the updated files.
func (g *GeoIP) Reload(cityIPv4DBPath, cityIPv6DBPath, countryDBPath, asnDBPath string) error {
	return Initialize(cityIPv4DBPath, cityIPv6DBPath, countryDBPath, asnDBPath)
}

// Close closes all database readers owned by this instance.
func (g *GeoIP) Close() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var firstErr error
	for _, reader := range []*maxminddb.Reader{g.cityIPv4DB, g.cityIPv6DB, g.countryDB, g.asnDB} {
		if reader != nil {
			if err := reader.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// LookupIP is a convenience function to lookup an IP using the global instance
func LookupIP(ip string) (*Location, error) {
	instanceMu.RLock()
	defer instanceMu.RUnlock()
	if instance == nil {
		return nil, fmt.Errorf("GeoIP not initialized")
	}
	return instance.Lookup(ip)
}

// LookupOrIP returns location data when available and otherwise preserves the valid IP-only result.
func LookupOrIP(ip string) (*Location, error) {
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return nil, fmt.Errorf("invalid IP address")
	}
	normalized := parsedIP.String()
	if !isPublicAddress(parsedIP) {
		return &Location{IP: normalized}, nil
	}
	location, err := LookupIP(normalized)
	if err != nil || location == nil {
		return &Location{IP: normalized}, nil
	}
	return location, nil
}
