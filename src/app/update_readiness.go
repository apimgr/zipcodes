package app

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

const updateReadinessTimeout = 60 * time.Second

func waitForUpdateReadiness(ctx context.Context, listeners []net.Listener, tlsListeners []bool, serverName string) error {
	deadline, cancel := context.WithTimeout(ctx, updateReadinessTimeout)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		ready := len(listeners) > 0 && len(listeners) == len(tlsListeners)
		for index, listener := range listeners {
			if err := probeUpdateListener(deadline, listener.Addr(), tlsListeners[index], serverName); err != nil {
				lastErr = err
				ready = false
				break
			}
		}
		if ready {
			return nil
		}
		select {
		case <-deadline.Done():
			if lastErr != nil {
				return fmt.Errorf("local update readiness check failed: %w", lastErr)
			}
			return fmt.Errorf("local update readiness check timed out: %w", deadline.Err())
		case <-ticker.C:
		}
	}
}

func probeUpdateListener(ctx context.Context, address net.Addr, isTLS bool, serverName string) error {
	host, port, err := net.SplitHostPort(address.String())
	if err != nil {
		return fmt.Errorf("parse local listener address: %w", err)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if ip.To4() == nil {
			host = "::1"
		} else {
			host = "127.0.0.1"
		}
	}
	scheme := "http"
	transport := &http.Transport{}
	if isTLS {
		scheme = "https"
		// The local listener uses the configured certificate name while dialing its bound address.
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	defer transport.CloseIdleConnections()
	endpoint := url.URL{Scheme: scheme, Host: net.JoinHostPort(host, port), Path: "/server/healthz"}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return fmt.Errorf("create local readiness request: %w", err)
	}
	if isTLS && serverName != "" {
		request.Host = net.JoinHostPort(serverName, port)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("request local readiness endpoint: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("local readiness endpoint returned HTTP %d", response.StatusCode)
	}
	return nil
}
