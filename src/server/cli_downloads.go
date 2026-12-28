package server

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"github.com/go-chi/chi/v5"
)

var cliPlatformPattern = regexp.MustCompile(`^[a-z0-9]+-[a-z0-9]+$`)

var (
	cliStableReleasePattern = regexp.MustCompile(`^(?:v|V)?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	cliSemverBetaPattern    = regexp.MustCompile(`^(?:v|V)?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-beta$`)
	cliTimestampBetaPattern = regexp.MustCompile(`^[0-9]{14}-beta$`)
	cliDevelReleasePattern  = regexp.MustCompile(`^[0-9a-f]{7}$`)
)

func (s *Server) cliBinaryDirectory(cfg *config.ServerConfig) string {
	if directory := strings.TrimSpace(cfg.CLI.BinaryDownload.Dir); directory != "" {
		return filepath.Clean(directory)
	}
	return filepath.Join(s.dataDir, "cli")
}

func (s *Server) cliVersions(cfg *config.ServerConfig) map[string]map[string]string {
	versions := make(map[string]map[string]string)
	directory := s.cliBinaryDirectory(cfg)
	versionData, err := os.ReadFile(filepath.Join(directory, "version.txt"))
	if err != nil {
		return versions
	}
	version := strings.TrimSpace(string(versionData))
	if version == "" {
		return versions
	}
	if _, ok := cliReleaseVersionFormat(version); !ok {
		s.warnCLIDiscoveryOnce("release-version\x00"+version, "ignoring CLI release with an invalid version.txt value")
		return versions
	}
	checksums, err := readCLIReleaseChecksums(filepath.Join(directory, "sha256.txt"))
	if err != nil {
		return versions
	}
	files, err := filepath.Glob(filepath.Join(directory, projectpaths.ProjectName+"-cli-*"))
	if err != nil {
		return versions
	}
	prefix := projectpaths.ProjectName + "-cli-"
	for _, path := range files {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		name := filepath.Base(path)
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		platform := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".exe")
		if !cliPlatformPattern.MatchString(platform) {
			continue
		}
		expected, ok := checksums[name]
		if !ok {
			log.Printf("Warning: CLI release checksum is missing for %s", name)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		digest := sha256.Sum256(data)
		actual := hex.EncodeToString(digest[:])
		if actual != expected {
			log.Printf("Warning: CLI release checksum mismatch for %s", name)
			continue
		}
		versions[platform] = map[string]string{"version": version, "sha256": actual}
	}
	return versions
}

func cliReleaseVersionFormat(value string) (string, bool) {
	value = strings.TrimSpace(value)
	switch {
	case cliStableReleasePattern.MatchString(value):
		return "stable", true
	case cliSemverBetaPattern.MatchString(value):
		return "semver-beta", true
	case cliTimestampBetaPattern.MatchString(value):
		if _, err := time.ParseInLocation("20060102150405", strings.TrimSuffix(value, "-beta"), time.UTC); err != nil {
			return "", false
		}
		return "timestamp-beta", true
	case cliDevelReleasePattern.MatchString(value):
		return "devel", true
	default:
		return "", false
	}
}

func (s *Server) cliMinVersion(cfg *config.ServerConfig, versions map[string]map[string]string) (string, bool) {
	minimum := strings.TrimSpace(cfg.Server.Update.CLIMinVersion)
	if minimum == "" {
		return "", true
	}
	minimumFormat, minimumOK := cliReleaseVersionFormat(minimum)
	if !minimumOK {
		s.warnCLIMinVersionOnce("malformed\x00"+minimum, "configured minimum has an unsupported format")
		return "", false
	}
	published := ""
	for _, entry := range versions {
		published = entry["version"]
		break
	}
	if published == "" {
		s.warnCLIMinVersionOnce("unpublished\x00"+minimum, "no verified CLI artifact is available")
		return "", false
	}
	publishedFormat, publishedOK := cliReleaseVersionFormat(published)
	if !publishedOK || minimumFormat != publishedFormat {
		s.warnCLIMinVersionOnce("format\x00"+minimum+"\x00"+published, "configured minimum format does not match the published CLI artifact")
		return "", false
	}
	return minimum, true
}

func (s *Server) warnCLIMinVersionOnce(key, reason string) {
	s.warnCLIDiscoveryOnce("minimum\x00"+key, "ignoring update.cli_min_version: "+reason)
}

func (s *Server) warnCLIDiscoveryOnce(key, message string) {
	s.cliMinWarningMu.Lock()
	defer s.cliMinWarningMu.Unlock()
	if s.cliMinWarnings == nil {
		s.cliMinWarnings = make(map[string]struct{})
	}
	if _, warned := s.cliMinWarnings[key]; warned {
		return
	}
	s.cliMinWarnings[key] = struct{}{}
	log.Printf("Warning: %s", message)
}

func readCLIReleaseChecksums(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	checksums := make(map[string]string)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 || len(fields[0]) != sha256.Size*2 {
			continue
		}
		if _, err := hex.DecodeString(fields[0]); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if filepath.Base(name) != name || name == "." || name == ".." {
			continue
		}
		checksums[name] = strings.ToLower(fields[0])
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return checksums, nil
}

func (s *Server) handleCLIBinary(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	if cfg.CLI.BinaryDownload.RequireAuth {
		if _, err := s.resolveOwnerCredential(r, false); err != nil {
			if s.writeAuthRateLimitError(w, r, err) {
				return
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			respondError(w, http.StatusUnauthorized, "A valid bearer token is required")
			return
		}
	}
	name := chi.URLParam(r, "filename")
	if name == "" {
		name = chi.URLParam(r, "binary")
	}
	prefix := projectpaths.ProjectName + "-cli-"
	if filepath.Base(name) != name || !strings.HasPrefix(name, prefix) {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	platform := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".exe")
	if !cliPlatformPattern.MatchString(platform) {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	entry, ok := s.cliVersions(cfg)[platform]
	if !ok {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	path := filepath.Join(s.cliBinaryDirectory(cfg), name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	digest := sha256.Sum256(data)
	actual := hex.EncodeToString(digest[:])
	if actual != entry["sha256"] {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	if err := s.db.RecordAuditEventFromSourceWithUserAgent("api", "cli.update_started", "cli", requestIP(r.RemoteAddr), r.UserAgent(), "cli", platform, map[string]any{"version": entry["version"], "os_arch": platform}, true); err != nil {
		log.Printf("could not record CLI update audit event")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	w.Header().Set("X-Checksum-Sha256", actual)
	if cfg.CLI.BinaryDownload.RequireAuth {
		w.Header().Set("Cache-Control", "private, max-age=300")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
