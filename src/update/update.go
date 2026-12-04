package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	releasesURL    = "https://api.github.com/repos/apimgr/zipcodes/releases"
	maxReleaseBody = 8 << 20
	maxBinarySize  = 256 << 20
)

type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type Release struct {
	Tag         string    `json:"tag_name"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []Asset   `json:"assets"`
}

type Event struct {
	Name            string
	Version         string
	PreviousVersion string
	FailureStage    string
	Reason          string
}

type EventHook func(Event)

type ContextEventHook func(context.Context, Event)

var eventHook EventHook
var contextEventHook ContextEventHook

func SetEventHook(hook EventHook) {
	eventHook = hook
	contextEventHook = nil
}

func SetContextEventHook(hook ContextEventHook) {
	contextEventHook = hook
	eventHook = nil
}

func EmitEvent(event Event) {
	if contextEventHook != nil {
		contextEventHook(context.Background(), event)
		return
	}
	if eventHook != nil {
		eventHook(event)
	}
}

func EmitEventContext(ctx context.Context, event Event) {
	if ctx == nil {
		ctx = context.Background()
	}
	if contextEventHook != nil {
		contextEventHook(ctx, event)
		return
	}
	EmitEvent(event)
}

func NormalizeBranch(branch string) string {
	switch strings.ToLower(strings.TrimSpace(branch)) {
	case "", "stable":
		return "stable"
	case "beta":
		return "beta"
	case "devel", "daily", "rolling", "dev", "development":
		return "devel"
	default:
		return ""
	}
}

func BinaryName(goos, goarch string) string {
	name := "zipcodes-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

func SupportsSupervisorRestart(manager string) bool {
	switch strings.ToLower(strings.TrimSpace(manager)) {
	case "systemd", "launchd", "runit", "s6", "rc.d":
		return true
	default:
		return false
	}
}

func ListReleases(ctx context.Context, client *http.Client) ([]Release, error) {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releasesURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "zipcodes-updater")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub releases API returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxReleaseBody {
		return nil, fmt.Errorf("GitHub releases response exceeds limit")
	}
	var releases []Release
	if err := json.Unmarshal(body, &releases); err != nil {
		return nil, err
	}
	sort.SliceStable(releases, func(i, j int) bool { return releases[i].PublishedAt.After(releases[j].PublishedAt) })
	return releases, nil
}

// SelectRelease applies cumulative channel membership, semver ordering and optional scheduled deferral.
func SelectRelease(releases []Release, branch, current string, buildEpoch int64, now time.Time, deferDays int, scheduled bool) *Release {
	branch = NormalizeBranch(branch)
	if branch == "" {
		return nil
	}
	var currentRelease *Release
	if current != "devel" {
		for i := range releases {
			if releases[i].Tag == current {
				currentRelease = &releases[i]
				break
			}
		}
	}
	var eligible []Release
	for _, release := range releases {
		if !matches(release, branch) {
			continue
		}
		if scheduled && branch != "devel" && deferDays > 0 && now.Sub(release.PublishedAt) < time.Duration(deferDays)*24*time.Hour {
			continue
		}
		if !newerThanCurrent(release, current, currentRelease, buildEpoch) {
			continue
		}
		eligible = append(eligible, release)
	}
	if len(eligible) == 0 {
		return nil
	}
	switch branch {
	case "stable":
		return newestStableRelease(eligible)
	case "beta":
		stable := newestStableRelease(eligible)
		beta := newestBetaRelease(eligible)
		if stable == nil {
			return beta
		}
		if beta == nil || !beta.PublishedAt.After(stable.PublishedAt) {
			return stable
		}
		return beta
	default:
		sort.SliceStable(eligible, func(i, j int) bool { return eligible[i].PublishedAt.After(eligible[j].PublishedAt) })
		selected := eligible[0]
		return &selected
	}
}

func matches(r Release, branch string) bool {
	if r.Tag == "devel" {
		return branch == "devel"
	}
	if _, ok := betaTagTimestamp(r.Tag); ok {
		return branch == "beta" || branch == "devel"
	}
	return !r.Prerelease && stableTag(r.Tag)
}

func stableTag(tag string) bool {
	if !strings.HasPrefix(tag, "v") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(tag, "v"), ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || len(part) > 1 && part[0] == '0' {
			return false
		}
		for _, digit := range part {
			if digit < '0' || digit > '9' {
				return false
			}
		}
	}
	return true
}

func betaTagTimestamp(tag string) (time.Time, bool) {
	if !strings.HasSuffix(tag, "-beta") {
		return time.Time{}, false
	}
	stamp := strings.TrimSuffix(tag, "-beta")
	if len(stamp) != len("20060102150405") {
		return time.Time{}, false
	}
	parsed, err := time.Parse("20060102150405", stamp)
	if err != nil || parsed.Format("20060102150405") != stamp {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func compareVersions(a, b string) int {
	aParts := strings.Split(strings.TrimPrefix(a, "v"), ".")
	bParts := strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < 3; i++ {
		if len(aParts[i]) < len(bParts[i]) {
			return -1
		}
		if len(aParts[i]) > len(bParts[i]) {
			return 1
		}
		if compared := strings.Compare(aParts[i], bParts[i]); compared != 0 {
			return compared
		}
	}
	return 0
}

func releaseFormat(tag string) string {
	if tag == "devel" {
		return "devel"
	}
	if stableTag(tag) {
		return "stable"
	}
	if _, ok := betaTagTimestamp(tag); ok {
		return "beta"
	}
	return ""
}

func newerThanCurrent(candidate Release, current string, currentRelease *Release, buildEpoch int64) bool {
	if candidate.Tag == current && current != "devel" {
		return false
	}
	candidateFormat := releaseFormat(candidate.Tag)
	currentFormat := releaseFormat(current)
	switch {
	case candidateFormat == "stable" && currentFormat == "stable":
		return compareVersions(candidate.Tag, current) > 0
	case candidateFormat == "beta" && currentFormat == "beta":
		candidateStamp, candidateOK := betaTagTimestamp(candidate.Tag)
		currentStamp, currentOK := betaTagTimestamp(current)
		return candidateOK && currentOK && candidateStamp.After(currentStamp)
	case candidateFormat == "devel" && currentFormat == "devel":
		return buildEpoch > 0 && candidate.PublishedAt.Unix() > buildEpoch
	}
	if currentRelease != nil && !currentRelease.PublishedAt.IsZero() {
		return candidate.PublishedAt.After(currentRelease.PublishedAt)
	}
	return buildEpoch > 0 && candidate.PublishedAt.Unix() > buildEpoch
}

func newestStableRelease(releases []Release) *Release {
	var newest *Release
	for i := range releases {
		if !stableTag(releases[i].Tag) {
			continue
		}
		if newest == nil || compareVersions(releases[i].Tag, newest.Tag) > 0 {
			newest = &releases[i]
		}
	}
	return newest
}

func newestBetaRelease(releases []Release) *Release {
	var newest *Release
	var newestStamp time.Time
	for i := range releases {
		stamp, ok := betaTagTimestamp(releases[i].Tag)
		if !ok {
			continue
		}
		if newest == nil || stamp.After(newestStamp) {
			newest = &releases[i]
			newestStamp = stamp
		}
	}
	return newest
}

func AssetURL(release Release, name string) (string, error) {
	for _, asset := range release.Assets {
		if asset.Name == name {
			u, err := url.Parse(asset.URL)
			if err != nil || u.Scheme != "https" || u.Host == "" {
				return "", fmt.Errorf("release asset URL is not HTTPS")
			}
			return asset.URL, nil
		}
	}
	return "", fmt.Errorf("release %s has no %s asset", release.Tag, name)
}

func DownloadVerified(ctx context.Context, client *http.Client, release Release, name string, destination string) (string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	assetURL, err := AssetURL(release, name)
	if err != nil {
		return "", err
	}
	checksumURL, err := AssetURL(release, "sha256.txt")
	if err != nil {
		return "", err
	}
	checksum, err := fetchChecksum(ctx, client, checksumURL, name)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return "", err
	}
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		_ = file.Close()
		_ = os.Remove(destination)
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		_ = file.Close()
		_ = os.Remove(destination)
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		_ = file.Close()
		_ = os.Remove(destination)
		return "", fmt.Errorf("binary download returned %s", response.Status)
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, maxBinarySize+1))
	bodyCloseErr := response.Body.Close()
	closeErr := file.Close()
	if copyErr == nil && bodyCloseErr != nil {
		copyErr = bodyCloseErr
	}
	if copyErr != nil {
		_ = os.Remove(destination)
		return "", copyErr
	}
	if written > maxBinarySize {
		_ = os.Remove(destination)
		return "", fmt.Errorf("binary exceeds size limit")
	}
	if closeErr != nil {
		_ = os.Remove(destination)
		return "", closeErr
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if !strings.EqualFold(actual, checksum) {
		_ = os.Remove(destination)
		return "", fmt.Errorf("checksum mismatch for %s", name)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(destination, 0o700); err != nil {
			_ = os.Remove(destination)
			return "", err
		}
	}
	return actual, nil
}

func fetchChecksum(ctx context.Context, client *http.Client, address, name string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksum download returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name && len(fields[0]) == 64 {
			if _, err := hex.DecodeString(fields[0]); err == nil {
				return strings.ToLower(fields[0]), nil
			}
		}
	}
	return "", fmt.Errorf("checksum entry for %s not found", name)
}
