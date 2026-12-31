package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func installerVerificationClient(tag, checksum string, hasChecksumAsset bool) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/repos/apimgr/zipcodes/releases":
			assets := fmt.Sprintf(`{"name":%q,"browser_download_url":"https://downloads.example.test/binary"}`, BinaryName(runtime.GOOS, runtime.GOARCH))
			if hasChecksumAsset {
				assets += `,{"name":"sha256.txt","browser_download_url":"https://downloads.example.test/checksums"}`
			}
			return response(http.StatusOK, fmt.Sprintf(`[{"tag_name":%q,"assets":[%s]}]`, tag, assets)), nil
		case "/checksums":
			return response(http.StatusOK, fmt.Sprintf("%s  %s\n", checksum, BinaryName(runtime.GOOS, runtime.GOARCH))), nil
		default:
			return response(http.StatusNotFound, ""), nil
		}
	})}
}

func TestNormalizeBranch(t *testing.T) {
	for input, want := range map[string]string{"": "stable", "stable": "stable", "beta": "beta", "daily": "devel", "rolling": "devel", "dev": "devel", "development": "devel"} {
		if got := NormalizeBranch(input); got != want {
			t.Errorf("NormalizeBranch(%q)=%q, want %q", input, got, want)
		}
	}
	if NormalizeBranch("nightly") != "" {
		t.Fatal("nightly must be rejected")
	}
}

func TestSelectReleaseCumulativeAndDeferred(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	releases := []Release{
		{Tag: "v2.0.0", PublishedAt: now.Add(-40 * 24 * time.Hour)},
		{Tag: "v2.1.0", PublishedAt: now.Add(-5 * 24 * time.Hour)},
		{Tag: "20251205143022-beta", Prerelease: true, PublishedAt: now.Add(-20 * 24 * time.Hour)},
	}
	got := SelectRelease(releases, "beta", "v1.9.0", 0, now, 30, true)
	if got == nil || got.Tag != "v2.0.0" {
		t.Fatalf("scheduled beta should select newest eligible cumulative stable release, got %#v", got)
	}
	got = SelectRelease(releases, "beta", "v1.9.0", 0, now, 30, false)
	if got == nil || got.Tag != "v2.1.0" {
		t.Fatalf("manual check should ignore deferral, got %#v", got)
	}
}

func TestSelectDevelUsesBuildEpoch(t *testing.T) {
	published := time.Unix(200, 0).UTC()
	releases := []Release{{Tag: "devel", Prerelease: true, PublishedAt: published}}
	if got := SelectRelease(releases, "devel", "devel", 199, time.Now(), 365, true); got == nil {
		t.Fatal("newer rolling release should be selected")
	}
	if got := SelectRelease(releases, "devel", "devel", 200, time.Now(), 0, true); got != nil {
		t.Fatal("same build epoch must not update")
	}
}

func TestStableUpdateUsesVersionWhenPublishedBeforeBuild(t *testing.T) {
	published := time.Unix(100, 0).UTC()
	got := SelectRelease(
		[]Release{{Tag: "v1.1.0", PublishedAt: published}},
		"stable",
		"v1.0.0",
		200,
		time.Unix(300, 0).UTC(),
		0,
		false,
	)
	if got == nil || got.Tag != "v1.1.0" {
		t.Fatalf("newer stable version published before this build was not selected: %#v", got)
	}
}

func TestStableUpdateSelectsHighestVersionRegardlessOfPublishOrder(t *testing.T) {
	newer := time.Unix(100, 0).UTC()
	older := time.Unix(200, 0).UTC()
	got := SelectRelease(
		[]Release{
			{Tag: "v1.10.0", PublishedAt: newer},
			{Tag: "v1.9.0", PublishedAt: older},
		},
		"stable",
		"v1.8.0",
		0,
		time.Unix(300, 0).UTC(),
		0,
		false,
	)
	if got == nil || got.Tag != "v1.10.0" {
		t.Fatalf("highest stable version was not selected: %#v", got)
	}
}

func TestBetaUpdateUsesNewestBetaTagBeforeComparingPublicationTimes(t *testing.T) {
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	currentPublished := now.Add(-90 * 24 * time.Hour)
	got := SelectRelease(
		[]Release{
			{Tag: "v1.0.0", PublishedAt: currentPublished},
			{Tag: "20260501000000-beta", Prerelease: true, PublishedAt: now.Add(-1 * time.Hour)},
			{Tag: "20260601000000-beta", Prerelease: true, PublishedAt: now.Add(-20 * 24 * time.Hour)},
			{Tag: "v1.1.0", PublishedAt: now.Add(-10 * 24 * time.Hour)},
		},
		"beta",
		"v1.0.0",
		0,
		now,
		0,
		false,
	)
	if got == nil || got.Tag != "v1.1.0" {
		t.Fatalf("beta selection did not compare newest beta tag against stable publication time: %#v", got)
	}
}

func TestSelectReleaseRejectsNonCanonicalTags(t *testing.T) {
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	for _, tag := range []string{"1.2.3", "v01.2.3", "v1.2.03"} {
		if got := SelectRelease([]Release{{Tag: tag, PublishedAt: now}}, "stable", "v1.0.0", 0, now, 0, false); got != nil {
			t.Errorf("non-canonical stable tag %q was selected: %#v", tag, got)
		}
	}
	for _, tag := range []string{"202605010000-beta", "20261301000000-beta", "2026050100000x-beta"} {
		if got := SelectRelease([]Release{{Tag: tag, Prerelease: true, PublishedAt: now}}, "beta", "v1.0.0", 0, now, 0, false); got != nil {
			t.Errorf("non-canonical beta tag %q was selected: %#v", tag, got)
		}
	}
}

func TestCrossFormatReleaseUsesCurrentPublicationMetadata(t *testing.T) {
	currentPublished := time.Unix(200, 0).UTC()
	candidateNewer := Release{Tag: "20260601000000-beta", Prerelease: true, PublishedAt: currentPublished.Add(time.Second)}
	candidateOlder := Release{Tag: "20260602000000-beta", Prerelease: true, PublishedAt: currentPublished.Add(-time.Second)}
	releases := []Release{
		{Tag: "v1.2.0", PublishedAt: currentPublished},
		candidateNewer,
		candidateOlder,
	}
	if got := SelectRelease(releases, "beta", "v1.2.0", 0, time.Now(), 0, false); got == nil || got.Tag != candidateNewer.Tag {
		t.Fatalf("cross-format candidates should compare with the running release publication time, got %#v", got)
	}
}

func TestCrossFormatReleaseFallsBackToBuildEpochWithoutMetadata(t *testing.T) {
	candidateNewer := Release{Tag: "20260601000000-beta", Prerelease: true, PublishedAt: time.Unix(201, 0).UTC()}
	candidateOlder := Release{Tag: "20260602000000-beta", Prerelease: true, PublishedAt: time.Unix(199, 0).UTC()}
	if got := SelectRelease([]Release{candidateNewer}, "beta", "v1.2.0", 200, time.Now(), 0, false); got == nil || got.Tag != candidateNewer.Tag {
		t.Fatalf("candidate newer than BUILD_EPOCH should be selected without matching metadata, got %#v", got)
	}
	if got := SelectRelease([]Release{candidateOlder}, "beta", "v1.2.0", 200, time.Now(), 0, false); got != nil {
		t.Fatalf("candidate older than BUILD_EPOCH should not be selected without matching metadata, got %#v", got)
	}
}

func TestStableWinsExactCrossChannelPublicationTie(t *testing.T) {
	published := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	got := SelectRelease(
		[]Release{
			{Tag: "20260601000000-beta", Prerelease: true, PublishedAt: published},
			{Tag: "v1.2.0", PublishedAt: published},
		},
		"beta",
		"v1.1.0",
		0,
		time.Now(),
		0,
		false,
	)
	if got == nil || got.Tag != "v1.2.0" {
		t.Fatalf("stable should win an exact publication-time tie, got %#v", got)
	}
}

func TestBinaryName(t *testing.T) {
	if got := BinaryName("windows", "amd64"); got != "zipcodes-windows-amd64.exe" {
		t.Fatalf("unexpected windows asset %q", got)
	}
	if got := BinaryName("linux", "arm64"); got != "zipcodes-linux-arm64" {
		t.Fatalf("unexpected unix asset %q", got)
	}
}

func TestSupervisorRestartPolicy(t *testing.T) {
	for _, manager := range []string{"systemd", "launchd", "runit", "s6", "rc.d"} {
		if !SupportsSupervisorRestart(manager) {
			t.Errorf("%s should restart on exit 75", manager)
		}
	}
	for _, manager := range []string{"openrc", "sysv", "windows", "unknown"} {
		if SupportsSupervisorRestart(manager) {
			t.Errorf("%s should not restart on exit 75", manager)
		}
	}
}

func TestReleaseListingAssetsAndVerifiedDownload(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.String() != releasesURL || request.Header.Get("Accept") != "application/vnd.github+json" || request.Header.Get("User-Agent") != "zipcodes-updater" {
			t.Fatalf("release request = %s headers=%v", request.URL, request.Header)
		}
		return response(http.StatusOK, `[{"tag_name":"v1.0.0","published_at":"2026-01-01T00:00:00Z"},{"tag_name":"v2.0.0","published_at":"2026-02-01T00:00:00Z"}]`), nil
	})}
	releases, err := ListReleases(context.Background(), client)
	if err != nil || len(releases) != 2 || releases[0].Tag != "v2.0.0" {
		t.Fatalf("listed releases = %#v, err=%v", releases, err)
	}

	for _, test := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "missing releases", status: http.StatusNotFound},
		{name: "server failure", status: http.StatusInternalServerError, want: "GitHub releases API"},
		{name: "invalid JSON", status: http.StatusOK, body: "not-json", want: "invalid character"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return response(test.status, test.body), nil })}
			got, err := ListReleases(context.Background(), client)
			if test.status == http.StatusNotFound {
				if err != nil || got != nil {
					t.Fatalf("404 releases = %#v, err=%v", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("release error = %v, want %q", err, test.want)
			}
		})
	}

	contents := []byte("verified binary")
	hash := sha256.Sum256(contents)
	checksum := hex.EncodeToString(hash[:]) + "  zipcodes-linux-amd64\n"
	assets := Release{Tag: "v2.0.0", Assets: []Asset{{Name: "zipcodes-linux-amd64", URL: "https://files.example.test/server"}, {Name: "sha256.txt", URL: "https://files.example.test/checksums"}}}
	destination := filepath.Join(t.TempDir(), "release", "zipcodes")
	client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/checksums":
			return response(http.StatusOK, checksum), nil
		case "/server":
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(contents)))}, nil
		default:
			return response(http.StatusNotFound, ""), nil
		}
	})}
	verified, err := DownloadVerified(context.Background(), client, assets, "zipcodes-linux-amd64", destination)
	if err != nil || verified != checksum[:64] {
		t.Fatalf("verified download = %q, err=%v", verified, err)
	}
	got, err := os.ReadFile(destination)
	if err != nil || string(got) != string(contents) {
		t.Fatalf("downloaded file = %q, err=%v", got, err)
	}
	if _, err := DownloadVerified(context.Background(), client, assets, "zipcodes-linux-amd64", destination); err == nil {
		t.Fatal("existing destination was overwritten")
	}

	for _, test := range []struct {
		name    string
		address string
		wantErr bool
	}{{"safe", "https://downloads.example.test/file", false}, {"http", "http://downloads.example.test/file", true}, {"missing", "", true}} {
		t.Run("asset-"+test.name, func(t *testing.T) {
			_, err := AssetURL(Release{Tag: "v1", Assets: []Asset{{Name: "server", URL: test.address}}}, "server")
			if (err != nil) != test.wantErr {
				t.Fatalf("AssetURL error = %v", err)
			}
		})
	}
}

func TestUpdateFileHelpersAndInstallerFailurePaths(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "private")
	if err := writePrivate(path, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(path, []byte("second")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "second" {
		t.Fatalf("private file = %q, err=%v", data, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private file mode = %v, err=%v", info.Mode().Perm(), err)
	}
	checksum := sha256.Sum256(data)
	if err := verifyFile(path, hex.EncodeToString(checksum[:])); err != nil {
		t.Fatal(err)
	}
	if err := verifyFile(path, strings.Repeat("0", 64)); err == nil {
		t.Fatal("checksum mismatch was accepted")
	}
	if err := verifyFile(path, "bad"); err == nil {
		t.Fatal("invalid checksum length was accepted")
	}
	got, err := hashFile(path)
	if err != nil || got != hex.EncodeToString(checksum[:]) {
		t.Fatalf("file hash = %q", got)
	}
	if _, err := hashFile(filepath.Join(directory, "missing-binary")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing staged file hash error = %v, want not-exist", err)
	}

	current := filepath.Join(directory, "running-binary")
	staged := filepath.Join(directory, "staged-binary")
	if err := os.WriteFile(current, []byte("running"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("staged"), 0o600); err != nil {
		t.Fatal(err)
	}
	copyPath, err := copyBesideExecutable(current, staged)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(copyPath) }()
	copyData, err := os.ReadFile(copyPath)
	if err != nil || string(copyData) != "staged" {
		t.Fatalf("staged executable copy = %q, err=%v", copyData, err)
	}

	installer := Installer{DataDir: filepath.Join(directory, "data"), CurrentVersion: "1.0.0", BuildEpoch: 100}
	if updated, err := installer.ApplyStaged(); err != nil || updated {
		t.Fatalf("missing staged update result = %t, err=%v", updated, err)
	}
	stageDir := mustStagingPath(t, installer, "")
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := installer.MarkFailure("2.0.0"); err != nil {
		t.Fatal(err)
	}
	if got := installer.FailedVersion(); got != "2.0.0" {
		t.Fatalf("failed version = %q", got)
	}
	if BuildEpochValue("1234") != 1234 || BuildEpochValue("bad") != 0 {
		t.Fatal("build epoch parser returned unexpected values")
	}
	if err := os.Mkdir(filepath.Join(directory, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := copyBesideExecutable(filepath.Join(directory, "missing"), staged); err == nil {
		t.Fatal("copy accepted a missing current executable")
	}
}

func TestRollbackSnapshotRestoresVerifiedBinaryAndKeepsTarget(t *testing.T) {
	directory := t.TempDir()
	configDir := t.TempDir()
	current := filepath.Join(directory, "zipcodes")
	original := []byte("previous installed binary")
	if err := os.WriteFile(current, original, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(current, 0o750); err != nil {
		t.Fatal(err)
	}
	installer := Installer{DataDir: t.TempDir(), ConfigDir: configDir, CurrentVersion: "v1.2.2"}
	target, err := classifyInstallTarget(current, configDir, false)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := installer.prepareRollback(current)
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.promote(); err != nil {
		t.Fatal(err)
	}
	if err := snapshot.finish(); err != nil {
		t.Fatal(err)
	}
	metadata, err := readRollbackMetadata(snapshot, target)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Version != "v1.2.2" || metadata.GOOS != runtime.GOOS || metadata.GOARCH != runtime.GOARCH || metadata.Mode != 0o750 {
		t.Fatalf("rollback metadata = %+v", metadata)
	}
	if err := os.WriteFile(current, []byte("new installed binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := restoreRollbackFile(current, snapshot, target); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(current)
	if err != nil || string(got) != string(original) {
		t.Fatalf("restored executable = %q, %v", got, err)
	}
	info, err := os.Stat(current)
	if err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("restored mode = %v, %v", info.Mode().Perm(), err)
	}
	if got, err := os.ReadFile(snapshot.binary); err != nil || string(got) != string(original) {
		t.Fatalf("rollback target changed after restore = %q, %v", got, err)
	}
}

func TestRollbackSnapshotPromotionRestoresPreviousTargetOnFailure(t *testing.T) {
	directory := t.TempDir()
	configDir := t.TempDir()
	current := filepath.Join(directory, "zipcodes")
	if err := os.WriteFile(current, []byte("version one"), 0o700); err != nil {
		t.Fatal(err)
	}
	installer := Installer{ConfigDir: configDir, CurrentVersion: "v1.0.0"}
	first, err := installer.prepareRollback(current)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.promote(); err != nil {
		t.Fatal(err)
	}
	if err := first.finish(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(current, []byte("version two"), 0o700); err != nil {
		t.Fatal(err)
	}
	installer.CurrentVersion = "v2.0.0"
	second, err := installer.prepareRollback(current)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.promote(); err != nil {
		t.Fatal(err)
	}
	if err := second.restorePrevious(); err != nil {
		t.Fatal(err)
	}
	metadata, err := readRollbackMetadata(first, installTarget{kind: userInstall, owner: first.owner, configDir: configDir})
	if err != nil || metadata.Version != "v1.0.0" {
		t.Fatalf("prior rollback target = %+v, %v", metadata, err)
	}
	if err := second.cleanupStages(); err != nil {
		t.Fatal(err)
	}
}

func TestInstallerStagesVerifiedRelease(t *testing.T) {
	contents := []byte("verified release binary")
	hash := sha256.Sum256(contents)
	checksum := hex.EncodeToString(hash[:]) + "  " + BinaryName(runtime.GOOS, runtime.GOARCH) + "\n"
	previousClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/checksums":
			return response(http.StatusOK, checksum), nil
		case "/binary":
			return response(http.StatusOK, string(contents)), nil
		default:
			return response(http.StatusNotFound, ""), nil
		}
	})}
	t.Cleanup(func() { http.DefaultClient = previousClient })
	assets := Release{Tag: "v2.0.0", Assets: []Asset{
		{Name: BinaryName(runtime.GOOS, runtime.GOARCH), URL: "https://downloads.example.test/binary"},
		{Name: "sha256.txt", URL: "https://downloads.example.test/checksums"},
	}}
	installer := Installer{DataDir: t.TempDir()}
	if err := installer.Stage(context.Background(), assets); err != nil {
		t.Fatal(err)
	}
	stageDir := filepath.Join(installer.DataDir, "update")
	if data, err := os.ReadFile(filepath.Join(stageDir, "zipcodes.new")); err != nil || string(data) != string(contents) {
		t.Fatalf("staged binary = %q, %v", data, err)
	}
	if version, err := os.ReadFile(filepath.Join(stageDir, "zipcodes.version")); err != nil || string(version) != "v2.0.0\n" {
		t.Fatalf("staged version = %q, %v", version, err)
	}
	if storedChecksum, err := os.ReadFile(filepath.Join(stageDir, "zipcodes.sha256")); err != nil || string(storedChecksum) != hex.EncodeToString(hash[:])+"\n" {
		t.Fatalf("staged checksum = %q, %v", storedChecksum, err)
	}
	for name, wantMode := range map[string]os.FileMode{"zipcodes.new": 0o700, "zipcodes.version": 0o600, "zipcodes.sha256": 0o600} {
		info, err := os.Stat(filepath.Join(stageDir, name))
		if err != nil {
			t.Errorf("stat staged file %s: %v", name, err)
		} else if info.Mode().Perm() != wantMode {
			t.Errorf("staged file %s mode = %04o, want %04o", name, info.Mode().Perm(), wantMode)
		}
	}
}

func TestInstallerClearsIncompleteStaging(t *testing.T) {
	installer := Installer{DataDir: t.TempDir(), CurrentVersion: "1.0.0"}
	stageDir := mustStagingPath(t, installer, "")
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"zipcodes.new":     "partial binary",
		"zipcodes.sha256":  "untrusted digest",
		"notified-version": "2.0.0",
	} {
		if err := os.WriteFile(filepath.Join(stageDir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if updated, err := installer.ApplyStaged(); err != nil || updated {
		t.Fatalf("incomplete staged update = %t, %v", updated, err)
	}
	for _, name := range []string{"zipcodes.new", "zipcodes.sha256", "zipcodes.version"} {
		if _, err := os.Stat(filepath.Join(stageDir, name)); !os.IsNotExist(err) {
			t.Errorf("incomplete staged artifact %s remains: %v", name, err)
		}
	}
	if contents, err := os.ReadFile(filepath.Join(stageDir, "notified-version")); err != nil || string(contents) != "2.0.0" {
		t.Fatalf("update notification marker = %q, %v", contents, err)
	}
}

func TestInstallerRejectsAndClearsInvalidStagedUpdates(t *testing.T) {
	binary := []byte("staged executable")
	hash := sha256.Sum256(binary)
	goodChecksum := hex.EncodeToString(hash[:])
	for _, test := range []struct {
		name             string
		version          string
		checksum         string
		hasChecksumAsset bool
		wantText         string
	}{
		{name: "missing official checksum", version: "2.0.0", wantText: "no sha256.txt asset"},
		{name: "bad official checksum", version: "2.0.0", checksum: strings.Repeat("0", 64), hasChecksumAsset: true, wantText: "checksum mismatch"},
		{name: "not newer", version: "1.0.0", checksum: goodChecksum, hasChecksumAsset: true, wantText: "not newer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			installer := Installer{DataDir: t.TempDir(), CurrentVersion: "1.0.0", HTTPClient: installerVerificationClient(test.version, test.checksum, test.hasChecksumAsset)}
			stageDir := mustStagingPath(t, installer, "")
			if err := os.MkdirAll(stageDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stageDir, "zipcodes.new"), binary, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := writePrivate(filepath.Join(stageDir, "zipcodes.version"), []byte(test.version+"\n")); err != nil {
				t.Fatal(err)
			}
			if test.checksum != "" {
				if err := writePrivate(filepath.Join(stageDir, "zipcodes.sha256"), []byte(test.checksum+"\n")); err != nil {
					t.Fatal(err)
				}
			}
			if updated, err := installer.ApplyStaged(); err == nil || updated || !strings.Contains(err.Error(), test.wantText) {
				t.Fatalf("ApplyStaged() = %t, %v; want error containing %q", updated, err, test.wantText)
			}
			for _, name := range []string{"zipcodes.new", "zipcodes.sha256", "zipcodes.version"} {
				if _, err := os.Stat(filepath.Join(stageDir, name)); !os.IsNotExist(err) {
					t.Fatalf("invalid staged file %s remains: %v", name, err)
				}
			}
			if got := installer.FailedVersion(); got != test.version {
				t.Fatalf("failed version = %q, want %q", got, test.version)
			}
		})
	}
}

func TestUpdateEventHook(t *testing.T) {
	previous := eventHook
	t.Cleanup(func() { eventHook = previous })
	called := false
	SetEventHook(func(event Event) { called = event.Name == "update.available" && event.Version == "2.0.0" })
	EmitEvent(Event{Name: "update.available", Version: "2.0.0"})
	if !called {
		t.Fatal("update event hook was not called")
	}
	SetEventHook(nil)
	EmitEvent(Event{Name: "ignored"})
}

func TestUpdateContextEventHookReceivesCallerDeadline(t *testing.T) {
	previousHook, previousContextHook := eventHook, contextEventHook
	t.Cleanup(func() {
		eventHook = previousHook
		contextEventHook = previousContextHook
	})
	deadline := time.Now().Add(time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var receivedDeadline time.Time
	called := false
	SetContextEventHook(func(received context.Context, event Event) {
		called = event.Name == "update.failed"
		receivedDeadline, _ = received.Deadline()
		if received.Err() != nil {
			t.Errorf("event context is canceled: %v", received.Err())
		}
	})
	EmitEventContext(ctx, Event{Name: "update.failed"})
	if !called {
		t.Fatal("context event hook was not called")
	}
	if !receivedDeadline.Equal(deadline) {
		t.Fatalf("event deadline = %s, want caller deadline %s", receivedDeadline, deadline)
	}
}

func TestInstalledUpdateEventPersistsAcrossRestartUntilAcknowledged(t *testing.T) {
	installer := Installer{DataDir: t.TempDir(), CurrentVersion: "v1.2.3"}
	if err := installer.writeInstalledEventVersion("v1.2.2", "v1.2.3"); err != nil {
		t.Fatal(err)
	}
	previousVersion, version, found, err := installer.PendingInstalledEventVersions()
	if err != nil || !found || previousVersion != "v1.2.2" || version != "v1.2.3" {
		t.Fatalf("pending installed versions = (%q, %q, %t, %v)", previousVersion, version, found, err)
	}
	var received Event
	previous := eventHook
	SetEventHook(func(event Event) { received = event })
	t.Cleanup(func() { eventHook = previous })
	found, err = installer.EmitPendingInstalledEvent()
	if err != nil || !found {
		t.Fatalf("pending installed event = %t, %v", found, err)
	}
	if received.Name != "update_installed" || received.PreviousVersion != "v1.2.2" || received.Version != "v1.2.3" {
		t.Fatalf("installed event = %+v", received)
	}
	if err := installer.AcknowledgeInstalledEvent(); err != nil {
		t.Fatal(err)
	}
	if found, err := installer.EmitPendingInstalledEvent(); err != nil || found {
		t.Fatalf("acknowledged installed event = %t, %v", found, err)
	}
}

func TestUpdateFileHelpersDoNotWriteThroughNestedSymlinks(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("symlink creation requires privileges on Windows")
	}
	directory := t.TempDir()
	target := filepath.Join(directory, "target")
	link := filepath.Join(directory, "staged")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(link, []byte("replacement")); err == nil {
		t.Fatal("private update write replaced a staging symlink")
	}
	if err := removeStagedFile(link); err == nil {
		t.Fatal("staged cleanup removed a staging symlink")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "original" {
		t.Fatalf("nested symlink target changed to %q: %v", data, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("nested staging link changed: info=%v err=%v", info, err)
	}
}

func TestFirstNoticePreservesUpdateDirectoryLinkAndRejectsNestedFileLink(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("symlink creation requires privileges on Windows")
	}
	dataDir := t.TempDir()
	targetDir := t.TempDir()
	updateLink := filepath.Join(dataDir, "update")
	if err := os.Symlink(targetDir, updateLink); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	installer := Installer{DataDir: dataDir}
	if notified, err := installer.FirstNotice("v2.0.0"); err != nil || !notified {
		t.Fatalf("first notice = %t, %v", notified, err)
	}
	if notified, err := installer.FirstNotice("v2.0.0"); err != nil || notified {
		t.Fatalf("repeated notice = %t, %v", notified, err)
	}
	marker := filepath.Join(targetDir, "notified-version")
	markerTarget := filepath.Join(dataDir, "external-notice")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerTarget, []byte("original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(markerTarget, marker); err != nil {
		t.Fatal(err)
	}
	if notified, err := installer.FirstNotice("v2.1.0"); err == nil || notified {
		t.Fatalf("nested marker symlink notice = %t, %v", notified, err)
	}
	if data, err := os.ReadFile(markerTarget); err != nil || string(data) != "original\n" {
		t.Fatalf("nested marker target changed to %q: %v", data, err)
	}
	if info, err := os.Lstat(updateLink); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("update directory link changed: info=%v err=%v", info, err)
	}
}

func TestInstalledUpdateEventRemovesMarkerWhenNewBinaryDidNotStart(t *testing.T) {
	installer := Installer{DataDir: t.TempDir(), CurrentVersion: "v1.2.2"}
	if err := installer.writeInstalledEventVersion("v1.2.1", "v1.2.3"); err != nil {
		t.Fatal(err)
	}
	if found, err := installer.EmitPendingInstalledEvent(); err != nil || found {
		t.Fatalf("stale installed event = %t, %v", found, err)
	}
	path, err := installer.installedEventPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stale installed event marker remains: %v", err)
	}
}

func TestInstalledUpdateEventRejectsMalformedMarker(t *testing.T) {
	installer := Installer{DataDir: t.TempDir()}
	path, err := installer.installedEventPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("bad version\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := installer.EmitPendingInstalledEvent(); err == nil || found {
		t.Fatalf("malformed installed event = %t, %v", found, err)
	}
}

func TestInstalledUpdateEventUsesResolvedDataFileLink(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("symlink creation requires privileges on Windows")
	}
	dataDir := t.TempDir()
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "installed-event")
	link := filepath.Join(dataDir, "update-installed-event")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	installer := Installer{DataDir: dataDir, CurrentVersion: "v2.0.0"}
	if err := installer.writeInstalledEventVersion("v1.0.0", "v2.0.0"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("installed event link was replaced: info=%v err=%v", info, err)
	}
	previous, version, found, err := installer.PendingInstalledEventVersions()
	if err != nil || !found || previous != "v1.0.0" || version != "v2.0.0" {
		t.Fatalf("installed event through link = %q %q %t %v", previous, version, found, err)
	}
	if err := installer.AcknowledgeInstalledEvent(); err != nil {
		t.Fatal(err)
	}
	info, err = os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("acknowledgment replaced installed event link: info=%v err=%v", info, err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("acknowledged target remains: %v", err)
	}
}
