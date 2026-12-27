package server

import (
	"context"
	"encoding/base64"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestBrandingAssetDataURIAndLocalFile(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n")
	dataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	asset, err := parseBrandingDataURI(dataURI)
	if err != nil || asset.contentType != "image/png" || string(asset.data) != string(png) {
		t.Fatalf("data URI asset = %#v, %v", asset, err)
	}
	if _, err := parseBrandingDataURI("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte("<svg/>"))); err != nil {
		t.Fatalf("safe SVG data URI rejected: %v", err)
	}
	if _, err := parseBrandingDataURI("data:image/png;base64,%%%not-base64%%%"); err == nil {
		t.Fatal("malformed data URI was accepted")
	}
	if _, err := parseBrandingDataURI("data:image/vnd.microsoft.icon;base64," + base64.StdEncoding.EncodeToString([]byte("icon"))); err == nil {
		t.Fatal("unlisted data URI media type was accepted")
	}

	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	if err := os.Mkdir(assets, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(assets, "logo.png")
	if err := os.WriteFile(path, png, 0o600); err != nil {
		t.Fatal(err)
	}
	server := &Server{assetsDir: assets}
	asset, err = server.brandingAsset(context.Background(), "logo.png")
	if err != nil || asset.contentType != "image/png" {
		t.Fatalf("local branding asset = %#v, %v", asset, err)
	}
	if _, err := server.brandingAsset(context.Background(), "../logo.png"); err == nil {
		t.Fatal("path traversal was accepted")
	}
	if _, err := server.brandingAsset(context.Background(), "http://127.0.0.1/logo.png"); err == nil {
		t.Fatal("non-HTTPS remote branding URL was accepted")
	}
}

func TestBrandingDataURIEnforcesDecodedSizeLimit(t *testing.T) {
	maximum := []byte("<svg>" + strings.Repeat(" ", maxBrandingDataURI-11) + "</svg>")
	if len(maximum) != maxBrandingDataURI {
		t.Fatalf("maximum fixture size = %d, want %d", len(maximum), maxBrandingDataURI)
	}
	if _, err := parseBrandingDataURI("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(maximum)); err != nil {
		t.Fatalf("maximum decoded data URI rejected: %v", err)
	}
	tooLarge := []byte("<svg>" + strings.Repeat(" ", maxBrandingDataURI-10) + "</svg>")
	if len(tooLarge) != maxBrandingDataURI+1 {
		t.Fatalf("oversized fixture size = %d, want %d", len(tooLarge), maxBrandingDataURI+1)
	}
	if _, err := parseBrandingDataURI("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(tooLarge)); err == nil {
		t.Fatal("data URI above the decoded limit was accepted")
	}
}

func TestBrandingLogoHandlerUsesConfiguredAsset(t *testing.T) {
	root := t.TempDir()
	assets := filepath.Join(root, "assets")
	if err := os.Mkdir(assets, 0o700); err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\n")
	if err := os.WriteFile(filepath.Join(assets, "logo.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Branding.Logo = "logo.png"
	server := &Server{config: cfg, assetsDir: assets}
	response := httptest.NewRecorder()
	server.handleBrandingLogo(response, httptest.NewRequest("GET", "/server/branding/logo", nil))
	if response.Code != 200 || response.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(response.Body.String(), "\x89PNG") {
		t.Fatalf("logo response = status %d type %q body %q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}

func TestBrandingAssetReadsExternalFileSymlinkWithoutChangingIt(t *testing.T) {
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	external := filepath.Join(root, "external.png")
	if err := os.Mkdir(assetsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	contents := []byte("\x89PNG\r\n\x1a\n")
	if err := os.WriteFile(external, contents, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(assetsDir, "logo.png")
	if err := os.Symlink(external, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	server := &Server{assetsDir: assetsDir}
	asset, err := server.brandingAsset(context.Background(), "logo.png")
	if err != nil || asset.contentType != "image/png" || string(asset.data) != string(contents) {
		t.Fatalf("external symlink asset = %#v, %v", asset, err)
	}
	info, err := os.Stat(external)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("external asset mode = %v, %v; want unchanged 0644", info, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("asset link info = %v, %v; want preserved symlink", info, err)
	}
}
