package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxCachedResponseBytes = 8 << 20

type cachedHTTPResponse struct {
	Status int         `json:"status"`
	Header http.Header `json:"header"`
	Body   []byte      `json:"body"`
	Saved  time.Time   `json:"saved"`
}

type responseCacheTransport struct {
	next      http.RoundTripper
	directory string
	ttl       time.Duration
	maxBytes  int64
	mu        sync.Mutex
}

func (transport *responseCacheTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodGet || request.URL.Path == "/api/autodiscover" || request.Header.Get("Authorization") != "" || transport.ttl <= 0 || transport.maxBytes <= 0 {
		return transport.next.RoundTrip(request)
	}
	key := cacheKey(request)
	if cached, ok := transport.get(key, request); ok {
		return cached, nil
	}
	response, err := transport.next.RoundTrip(request)
	cacheControl := ""
	vary := ""
	if response != nil {
		cacheControl = strings.ToLower(response.Header.Get("Cache-Control"))
		vary = strings.TrimSpace(response.Header.Get("Vary"))
	}
	if err != nil || response == nil || response.StatusCode != http.StatusOK || vary != "" || strings.Contains(cacheControl, "no-store") || strings.Contains(cacheControl, "no-cache") || strings.Contains(cacheControl, "private") {
		return response, err
	}
	if response.ContentLength > maxCachedResponseBytes {
		return response, nil
	}
	body, readErr := io.ReadAll(io.LimitReader(response.Body, maxCachedResponseBytes+1))
	if readErr != nil {
		_ = response.Body.Close()
		return nil, readErr
	}
	if len(body) > maxCachedResponseBytes {
		response.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), response.Body))
		return response, nil
	}
	if err := response.Body.Close(); err != nil {
		return nil, fmt.Errorf("close cacheable HTTP response: %w", err)
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	transport.store(key, cachedHTTPResponse{Status: response.StatusCode, Header: response.Header.Clone(), Body: body, Saved: time.Now().UTC()})
	return response, nil
}

func cacheKey(request *http.Request) string {
	value := request.Method + "\n" + request.URL.String() + "\n" + request.Header.Get("Accept") + "\n" + request.Header.Get("Accept-Language")
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (transport *responseCacheTransport) get(key string, request *http.Request) (*http.Response, bool) {
	path := filepath.Join(transport.directory, key+".json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var cached cachedHTTPResponse
	if err := json.Unmarshal(data, &cached); err != nil || cached.Status != http.StatusOK || time.Since(cached.Saved) >= transport.ttl {
		_ = os.Remove(path)
		return nil, false
	}
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", cached.Status, http.StatusText(cached.Status)),
		StatusCode:    cached.Status,
		Header:        cached.Header.Clone(),
		Body:          io.NopCloser(bytes.NewReader(cached.Body)),
		ContentLength: int64(len(cached.Body)),
		Request:       request,
	}, true
}

func (transport *responseCacheTransport) store(key string, cached cachedHTTPResponse) {
	data, err := json.Marshal(cached)
	if err != nil || int64(len(data)) > transport.maxBytes {
		return
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if err := os.MkdirAll(transport.directory, 0o700); err != nil {
		return
	}
	temporary, err := os.CreateTemp(transport.directory, ".zipcodes-cache-*.tmp")
	if err != nil {
		return
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return
	}
	if err := temporary.Close(); err != nil {
		return
	}
	if err := os.Rename(temporaryPath, filepath.Join(transport.directory, key+".json")); err != nil {
		return
	}
	transport.trim()
}

func (transport *responseCacheTransport) trim() {
	entries, err := os.ReadDir(transport.directory)
	if err != nil {
		return
	}
	type cacheFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	files := make([]cacheFile, 0, len(entries))
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(transport.directory, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if time.Since(info.ModTime()) >= transport.ttl {
			_ = os.Remove(path)
			continue
		}
		files = append(files, cacheFile{path: path, size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
	}
	sort.Slice(files, func(left, right int) bool { return files[left].modTime.Before(files[right].modTime) })
	for _, file := range files {
		if total <= transport.maxBytes {
			break
		}
		if err := os.Remove(file.path); err == nil || errors.Is(err, os.ErrNotExist) {
			total -= file.size
		}
	}
}
