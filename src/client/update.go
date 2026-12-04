package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

func validSHA256(value string) bool {
	decoded, err := hex.DecodeString(strings.TrimSpace(value))
	return err == nil && len(decoded) == sha256.Size
}

func verifyChecksum(path, expectedHash string, languages ...string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if !strings.EqualFold(actual, strings.TrimSpace(expectedHash)) {
		return errors.New(i18n.T(firstLanguage(languages), "client.messages.update_checksum_mismatch", map[string]any{"expected": expectedHash, "actual": actual}))
	}
	return nil
}

func createCLIUpdateTempDir(languages ...string) (string, error) {
	language := firstLanguage(languages)
	tempRoot := strings.TrimSpace(os.Getenv("TMPDIR"))
	if tempRoot == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", localizedClientFailure(language, "update_temp_home_failed", err)
		}
		tempRoot = filepath.Join(home, ".local", "tmp")
	}
	base := filepath.Join(tempRoot, internalOrg, projectName, "runs")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", localizedClientFailure(language, "update_temp_directory_failed", err)
	}
	if err := os.Chmod(base, 0o700); err != nil {
		return "", localizedClientFailure(language, "update_temp_directory_failed", err)
	}
	directory, err := os.MkdirTemp(base, projectName+"-")
	if err != nil {
		return "", localizedClientFailure(language, "update_temp_directory_failed", err)
	}
	return directory, nil
}

func updateCLI(client *http.Client, server, apiVersion, token string, info cliVersionInfo, currentVersion, goos, goarch string, languages ...string) error {
	parsed, err := url.Parse(server)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New(i18n.T(firstLanguage(languages), "client.messages.update_https_required", nil))
	}
	if !validSHA256(info.SHA256) {
		return errors.New(i18n.T(firstLanguage(languages), "client.messages.update_checksum_invalid", nil))
	}
	temporaryDir, err := createCLIUpdateTempDir(firstLanguage(languages))
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temporaryDir) }()
	temporaryBinary := filepath.Join(temporaryDir, "cli.update.tmp")
	filename := projectName + "-cli-" + goos + "-" + goarch
	if goos == "windows" {
		filename += ".exe"
	}
	request, err := http.NewRequest(http.MethodGet, cliBinaryDownloadURL(server, apiVersion, filename), nil)
	if err != nil {
		return cliUpdateFailure(firstLanguage(languages), "update_request_failed", nil, err)
	}
	request.Header.Set("Accept", "application/octet-stream")
	setClientLanguage(request, languages...)
	request.Header.Set("User-Agent", projectName+"-cli/"+displayVersion(Version, CommitID))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return cliUpdateFailure(firstLanguage(languages), "update_download_failed", nil, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return errors.New(i18n.T(firstLanguage(languages), "client.messages.update_download_status_failed", map[string]any{"status": response.Status}))
	}
	file, err := os.OpenFile(temporaryBinary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return cliUpdateFailure(firstLanguage(languages), "update_temp_file_failed", nil, err)
	}
	if _, err := io.Copy(file, response.Body); err != nil {
		return errors.Join(cliUpdateFailure(firstLanguage(languages), "update_temp_file_failed", nil, err), file.Close())
	}
	if err := file.Sync(); err != nil {
		return errors.Join(cliUpdateFailure(firstLanguage(languages), "update_temp_file_failed", nil, err), file.Close())
	}
	if err := file.Close(); err != nil {
		return cliUpdateFailure(firstLanguage(languages), "update_temp_file_failed", nil, err)
	}
	if err := verifyChecksum(temporaryBinary, info.SHA256, firstLanguage(languages)); err != nil {
		eventErr := writeCLIUpdateEvent(os.Stderr, "cli.update_checksum_invalid", map[string]string{
			"current_version": currentVersion,
			"new_version":     info.Version,
			"os_arch":         goos + "/" + goarch,
		}, firstLanguage(languages))
		return errors.Join(cliUpdateFailure(firstLanguage(languages), "update_checksum_verify_failed", nil, err), eventErr)
	}
	currentPath, err := os.Executable()
	if err != nil {
		return cliUpdateFailure(firstLanguage(languages), "update_current_binary_failed", nil, err)
	}
	stage, err := os.CreateTemp(filepath.Dir(currentPath), "."+filepath.Base(currentPath)+".update-*")
	if err != nil {
		return permissionUpdateError(currentPath, err, firstLanguage(languages))
	}
	stagePath := stage.Name()
	defer func() { _ = os.Remove(stagePath) }()
	if _, err := stage.Seek(0, io.SeekStart); err != nil {
		_ = stage.Close()
		return cliUpdateFailure(firstLanguage(languages), "update_stage_failed", nil, err)
	}
	if err := stage.Close(); err != nil {
		return cliUpdateFailure(firstLanguage(languages), "update_stage_failed", nil, err)
	}
	source, err := os.Open(temporaryBinary)
	if err != nil {
		return cliUpdateFailure(firstLanguage(languages), "update_stage_failed", nil, err)
	}
	destination, err := os.OpenFile(stagePath, os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		_ = source.Close()
		return permissionUpdateError(currentPath, err, firstLanguage(languages))
	}
	_, copyErr := io.Copy(destination, source)
	sourceCloseErr := source.Close()
	syncErr := destination.Sync()
	destinationCloseErr := destination.Close()
	if err := errors.Join(copyErr, sourceCloseErr, syncErr, destinationCloseErr); err != nil {
		return cliUpdateFailure(firstLanguage(languages), "update_stage_failed", nil, err)
	}
	if err := replaceBinary(currentPath, stagePath); err != nil {
		return permissionUpdateError(currentPath, err, firstLanguage(languages))
	}
	return nil
}

func cliUpdateFailure(language, key string, fields map[string]any, cause error) error {
	if fields == nil {
		fields = make(map[string]any)
	}
	fields["error"] = clientCauseMessage(language, cause)
	return localizedClientError{message: i18n.T(language, "client.messages."+key, fields), cause: cause}
}

func cliBinaryDownloadURL(server, apiVersion, filename string) string {
	return strings.TrimRight(server, "/") + "/api/" + apiVersion + "/cli/binaries/" + url.PathEscape(filename)
}

func permissionUpdateError(binaryPath string, err error, languages ...string) error {
	if errors.Is(err, os.ErrPermission) {
		return errors.New(i18n.T(firstLanguage(languages), "client.messages.update_permission_denied", map[string]any{"path": binaryPath}))
	}
	language := firstLanguage(languages)
	message := i18n.T(language, "client.messages.update_install_failed", map[string]any{
		"path": binaryPath, "error": clientCauseMessage(language, err),
	})
	return localizedClientError{message: message, cause: err}
}

func localizedClientFailure(language, key string, cause error) error {
	return localizedClientError{
		message: i18n.T(language, "client.messages."+key, map[string]any{"error": clientCauseMessage(language, cause)}),
		cause:   cause,
	}
}

func cliRestartFailure(language string, cause error) error {
	return localizedClientFailure(language, "update_restart_failed", cause)
}

func clientCauseMessage(language string, cause error) string {
	var localized localizedClientError
	if errors.As(cause, &localized) {
		return localized.Error()
	}
	return i18n.T(language, "client.messages.system_error", nil)
}

type localizedClientError struct {
	message string
	cause   error
}

func (err localizedClientError) Error() string { return err.message }
func (err localizedClientError) Unwrap() error { return err.cause }

func writeCLIUpdateEvent(stderr io.Writer, event string, fields map[string]string, languages ...string) error {
	return writeCLIUpdateEventWithAudit(stderr, event, fields, writeClientAudit, languages...)
}

func writeCLIUpdateEventWithAudit(stderr io.Writer, event string, fields map[string]string, audit func(string, map[string]string) error, languages ...string) error {
	language := firstLanguage(languages)
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var line strings.Builder
	line.WriteString(time.Now().UTC().Format(time.RFC3339))
	line.WriteString(" event=")
	line.WriteString(event)
	for _, key := range keys {
		line.WriteByte(' ')
		line.WriteString(key)
		line.WriteByte('=')
		line.WriteString(fields[key])
	}
	line.WriteByte('\n')
	if _, err := io.WriteString(stderr, line.String()); err != nil {
		return cliUpdateFailure(language, "update_event_record_failed", nil, err)
	}
	if err := audit(event, fields); err != nil {
		return cliUpdateFailure(language, "update_event_record_failed", nil, err)
	}
	return nil
}

func recordPendingUpdateEvent(stderr io.Writer, languages ...string) error {
	return recordPendingUpdateEventWithAudit(stderr, writeClientAudit, languages...)
}

func recordPendingUpdateEventWithAudit(stderr io.Writer, audit func(string, map[string]string) error, languages ...string) error {
	language := firstLanguage(languages)
	marker, err := readCLIUpdateCompletionMarker()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return cliUpdateFailure(language, "update_event_record_failed", nil, err)
	}
	if marker.OldVersion == displayVersion(Version, CommitID) {
		return removeCLIUpdateCompletionMarker()
	}
	if err := writeCLIUpdateEventWithAudit(stderr, "cli.update_completed", map[string]string{
		"old_version": marker.OldVersion,
		"new_version": displayVersion(Version, CommitID),
		"os_arch":     runtime.GOOS + "/" + runtime.GOARCH,
	}, audit, language); err != nil {
		return err
	}
	if err := removeCLIUpdateCompletionMarker(); err != nil {
		return cliUpdateFailure(language, "update_event_record_failed", nil, err)
	}
	return nil
}

type cliUpdateCompletionMarker struct {
	OldVersion string `json:"old_version"`
}

func cliUpdateCompletionMarkerPath() (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, projectName, "update-completion.json"), nil
}

func writeCLIUpdateCompletionMarker(oldVersion string) error {
	path, err := cliUpdateCompletionMarkerPath()
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".update-completion-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := json.NewEncoder(temporary).Encode(cliUpdateCompletionMarker{OldVersion: strings.TrimSpace(oldVersion)}); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return nil
}

func readCLIUpdateCompletionMarker() (cliUpdateCompletionMarker, error) {
	path, err := cliUpdateCompletionMarkerPath()
	if err != nil {
		return cliUpdateCompletionMarker{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return cliUpdateCompletionMarker{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return cliUpdateCompletionMarker{}, errors.New("update completion marker is not a private regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cliUpdateCompletionMarker{}, err
	}
	var marker cliUpdateCompletionMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		return cliUpdateCompletionMarker{}, err
	}
	if strings.TrimSpace(marker.OldVersion) == "" {
		return cliUpdateCompletionMarker{}, errors.New("update completion marker has no previous version")
	}
	return marker, nil
}

func removeCLIUpdateCompletionMarker() error {
	path, err := cliUpdateCompletionMarkerPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
