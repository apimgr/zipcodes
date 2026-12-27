package server

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/requestid"
	projectpaths "github.com/apimgr/zipcodes/src/paths"
)

const (
	maxBrandingDataURI = 256 << 10
	maxBrandingFile    = 256 << 10
	maxRemoteImage     = 256 << 10
)

type brandingAsset struct {
	data        []byte
	contentType string
	cachedAt    time.Time
}

func (s *Server) brandingAsset(ctx context.Context, value string) (brandingAsset, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return brandingAsset{}, fmt.Errorf("branding image is not configured")
	}
	if strings.HasPrefix(strings.ToLower(value), "data:") {
		return parseBrandingDataURI(value)
	}
	parsed, err := url.Parse(value)
	if err == nil && parsed.Scheme != "" {
		return s.fetchBrandingURL(ctx, parsed)
	}
	return s.readBrandingFile(value)
}

func parseBrandingDataURI(value string) (brandingAsset, error) {
	comma := strings.IndexByte(value, ',')
	if comma < 0 || len(value) > maxBrandingDataURI*2 {
		return brandingAsset{}, fmt.Errorf("invalid branding data URI")
	}
	metadata, payload := value[5:comma], value[comma+1:]
	parts := strings.Split(metadata, ";")
	contentType, _, err := mime.ParseMediaType(parts[0])
	if err != nil || !allowedBrandingDataURIMIME(contentType) || len(parts) != 2 || !strings.EqualFold(parts[1], "base64") {
		return brandingAsset{}, fmt.Errorf("unsupported branding data URI")
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || len(decoded) == 0 || len(decoded) > maxBrandingDataURI {
		return brandingAsset{}, fmt.Errorf("invalid branding data URI payload")
	}
	if !validBrandingBytes(decoded, contentType) {
		return brandingAsset{}, fmt.Errorf("branding image content does not match its media type")
	}
	return brandingAsset{data: decoded, contentType: contentType, cachedAt: time.Now()}, nil
}

func allowedBrandingDataURIMIME(contentType string) bool {
	switch contentType {
	case "image/png", "image/jpeg", "image/webp", "image/x-icon", "image/svg+xml":
		return true
	default:
		return false
	}
}

func (s *Server) readBrandingFile(name string) (brandingAsset, error) {
	if strings.TrimSpace(s.assetsDir) == "" {
		return brandingAsset{}, fmt.Errorf("branding assets are unavailable")
	}
	safeName, pathErr := projectpaths.SafeResourcePath(name)
	if pathErr != nil || filepath.Base(safeName) != safeName {
		return brandingAsset{}, fmt.Errorf("branding asset must be a file name")
	}
	ext := strings.ToLower(filepath.Ext(safeName))
	contentType := map[string]string{".svg": "image/svg+xml", ".png": "image/png", ".ico": "image/x-icon", ".webp": "image/webp", ".jpg": "image/jpeg"}[ext]
	if contentType == "" {
		return brandingAsset{}, fmt.Errorf("unsupported branding asset extension")
	}
	assetsDir := s.assetsDir
	path, pathErr := projectpaths.SafeFilePath(assetsDir, safeName)
	if pathErr != nil {
		return brandingAsset{}, fmt.Errorf("branding asset path is invalid")
	}
	pathInfo, err := os.Lstat(path)
	if err != nil {
		return brandingAsset{}, fmt.Errorf("branding asset is unavailable")
	}
	resolved := path
	linked := pathInfo.Mode()&os.ModeSymlink != 0
	if linked {
		resolved, err = projectpaths.ResolveAppFileTarget(path)
		if err != nil {
			return brandingAsset{}, fmt.Errorf("branding asset is unavailable")
		}
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBrandingFile || !linked && info.Mode().Perm()&0o077 != 0 {
		return brandingAsset{}, fmt.Errorf("branding asset is unavailable")
	}
	data, err := os.ReadFile(resolved)
	if err != nil || !validBrandingBytes(data, contentType) {
		return brandingAsset{}, fmt.Errorf("branding asset is invalid")
	}
	return brandingAsset{data: data, contentType: contentType, cachedAt: info.ModTime()}, nil
}

func (s *Server) fetchBrandingURL(ctx context.Context, target *url.URL) (brandingAsset, error) {
	if target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return brandingAsset{}, fmt.Errorf("branding image URL must use HTTPS")
	}
	cacheKey := target.String()
	s.brandingAssetMu.Lock()
	if cached, ok := s.brandingAssets[cacheKey]; ok && time.Since(cached.cachedAt) < 24*time.Hour {
		s.brandingAssetMu.Unlock()
		return cached, nil
	}
	s.brandingAssetMu.Unlock()

	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("branding host did not resolve")
		}
		for _, ip := range ips {
			if !publicBrandingIP(ip) {
				return nil, fmt.Errorf("branding host resolves to a nonpublic address")
			}
		}
		var lastErr error
		for _, ip := range ips {
			connection, dialErr := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return connection, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 5 || request.URL.Scheme != "https" || request.URL.User != nil || request.URL.Hostname() == "" {
			return fmt.Errorf("branding redirect is not allowed")
		}
		return nil
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return brandingAsset{}, fmt.Errorf("invalid branding image URL")
	}
	request.Header.Set("Accept", "image/png,image/jpeg,image/webp,image/x-icon")
	if requestID := requestid.FromContext(ctx); requestID != "" {
		request.Header.Set("X-Request-ID", requestID)
	}
	response, err := client.Do(request)
	if err != nil {
		return brandingAsset{}, fmt.Errorf("branding image fetch failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return brandingAsset{}, fmt.Errorf("branding image fetch returned status %d", response.StatusCode)
	}
	contentType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || !allowedBrandingMIME(contentType, false) {
		return brandingAsset{}, fmt.Errorf("branding image type is not allowed")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxRemoteImage+1))
	if err != nil || len(data) == 0 || len(data) > maxRemoteImage || !validBrandingBytes(data, contentType) {
		return brandingAsset{}, fmt.Errorf("branding image content is invalid")
	}
	asset := brandingAsset{data: data, contentType: contentType, cachedAt: time.Now()}
	s.brandingAssetMu.Lock()
	if s.brandingAssets == nil {
		s.brandingAssets = make(map[string]brandingAsset)
	}
	s.brandingAssets[cacheKey] = asset
	s.brandingAssetMu.Unlock()
	return asset, nil
}

func publicBrandingIP(ip netip.Addr) bool {
	return ip.IsValid() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsUnspecified() && !ip.IsMulticast() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

func allowedBrandingMIME(contentType string, allowSVG bool) bool {
	switch contentType {
	case "image/png", "image/jpeg", "image/webp", "image/x-icon", "image/vnd.microsoft.icon":
		return true
	case "image/svg+xml":
		return allowSVG
	default:
		return false
	}
}

func validBrandingBytes(data []byte, contentType string) bool {
	if contentType == "image/svg+xml" {
		lower := strings.ToLower(strings.TrimSpace(string(data)))
		return strings.HasPrefix(lower, "<svg") || strings.HasPrefix(lower, "<?xml") && strings.Contains(lower, "<svg")
	}
	return strings.HasPrefix(http.DetectContentType(data), contentType) || contentType == "image/x-icon" && strings.HasPrefix(http.DetectContentType(data), "image/vnd.microsoft.icon")
}

func (s *Server) serveBrandingImage(w http.ResponseWriter, r *http.Request, value, fallbackName string) {
	asset, err := s.brandingAsset(r.Context(), value)
	if err != nil {
		if fallbackName == "" {
			s.writeRequestError(w, r, http.StatusNotFound, "Brand image unavailable")
			return
		}
		file, openErr := staticFS.Open(fallbackName)
		if openErr != nil {
			s.writeRequestError(w, r, http.StatusNotFound, "Brand image unavailable")
			return
		}
		defer func() { _ = file.Close() }()
		info, statErr := file.Stat()
		if statErr != nil {
			s.writeRequestError(w, r, http.StatusNotFound, "Brand image unavailable")
			return
		}
		data, readErr := io.ReadAll(file)
		if readErr != nil {
			s.writeRequestError(w, r, http.StatusNotFound, "Brand image unavailable")
			return
		}
		contentType := mime.TypeByExtension(filepath.Ext(fallbackName))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		if mediaType, _, parseErr := mime.ParseMediaType(contentType); parseErr == nil {
			contentType = mediaType
		}
		asset = brandingAsset{data: data, contentType: contentType, cachedAt: info.ModTime()}
	}
	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("Content-Length", fmt.Sprint(len(asset.data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeContent(w, r, "branding-image", asset.cachedAt, strings.NewReader(string(asset.data)))
}

func (s *Server) handleBrandingLogo(w http.ResponseWriter, r *http.Request) {
	s.serveBrandingImage(w, r, s.configSnapshot().Server.Branding.Logo, "images/icon.svg")
}

func (s *Server) handleBrandingOGImage(w http.ResponseWriter, r *http.Request) {
	s.serveBrandingImage(w, r, s.configSnapshot().Server.SEO.OGImage, "")
}
