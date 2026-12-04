package geoip

import (
	"os"
	"path/filepath"

	"github.com/oschwald/maxminddb-golang"
)

type DatabaseInfo struct {
	Databases []DatabaseMetadata `json:"databases"`
}

type DatabaseMetadata struct {
	File         string `json:"file"`
	DatabaseType string `json:"database_type"`
	BuildEpoch   uint   `json:"build_epoch"`
	Size         int64  `json:"size"`
}

func GetDatabaseInfo() DatabaseInfo {
	instanceMu.RLock()
	active := instance
	instanceMu.RUnlock()
	return active.DatabaseInfo()
}

func (g *GeoIP) DatabaseInfo() DatabaseInfo {
	if g == nil {
		return DatabaseInfo{Databases: []DatabaseMetadata{}}
	}
	g.mu.RLock()
	defer g.mu.RUnlock()

	entries := []struct {
		path   string
		reader *maxminddb.Reader
	}{
		{path: g.paths[0], reader: g.cityIPv4DB},
		{path: g.paths[1], reader: g.cityIPv6DB},
		{path: g.paths[2], reader: g.countryDB},
		{path: g.paths[3], reader: g.asnDB},
	}
	info := DatabaseInfo{Databases: make([]DatabaseMetadata, 0, len(entries))}
	for _, entry := range entries {
		reader := entry.reader
		if reader == nil || entry.path == "" {
			continue
		}
		stat, err := os.Stat(entry.path)
		if err != nil || !stat.Mode().IsRegular() {
			continue
		}
		info.Databases = append(info.Databases, DatabaseMetadata{
			File:         filepath.Base(entry.path),
			DatabaseType: reader.Metadata.DatabaseType,
			BuildEpoch:   reader.Metadata.BuildEpoch,
			Size:         stat.Size(),
		})
	}
	return info
}
