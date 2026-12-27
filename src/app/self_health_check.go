package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

const selfHealthCheckTimeout = 10 * time.Second

func selfHealthCheck(ctx context.Context, servers []*http.Server, tlsListeners []bool, baseURL, apiVersion string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	address, useTLS, err := selfHealthListenerAddress(servers, tlsListeners)
	if err != nil {
		return err
	}
	requestPath := path.Join(strings.TrimSuffix(baseURL, "/"), "api", apiVersion, "server/healthz")
	if !strings.HasPrefix(requestPath, "/") {
		requestPath = "/" + requestPath
	}
	endpoint := url.URL{Scheme: "http", Host: address, Path: requestPath}
	transport := &http.Transport{Proxy: nil}
	if useTLS {
		// The check targets the already-bound local listener, so its public certificate identity is irrelevant.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		endpoint.Scheme = "https"
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   selfHealthCheckTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	requestContext, cancel := context.WithTimeout(ctx, selfHealthCheckTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return fmt.Errorf("create self-health request: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("self-health request failed: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusServiceUnavailable {
		return fmt.Errorf("self-health request returned HTTP %d", response.StatusCode)
	}
	return nil
}

func selfHealthListenerAddress(servers []*http.Server, tlsListeners []bool) (string, bool, error) {
	selected := -1
	for index, server := range servers {
		if server != nil && index < len(tlsListeners) && tlsListeners[index] {
			selected = index
			break
		}
	}
	if selected < 0 {
		for index, server := range servers {
			if server != nil {
				selected = index
				break
			}
		}
	}
	if selected < 0 {
		return "", false, errors.New("self-health check has no bound server listener")
	}
	host, port, err := net.SplitHostPort(servers[selected].Addr)
	if err != nil {
		return "", false, fmt.Errorf("read bound self-health listener address: %w", err)
	}
	if ip := net.ParseIP(host); ip == nil || ip.To4() != nil {
		host = "127.0.0.1"
	} else {
		host = "::1"
	}
	useTLS := selected < len(tlsListeners) && tlsListeners[selected]
	return net.JoinHostPort(host, port), useTLS, nil
}
