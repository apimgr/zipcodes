package app

import (
	"errors"
	"net"
	"strconv"
	"testing"
)

func TestListenWithIPv4FallbackOnlyWhenIPv6IsUnavailable(t *testing.T) {
	calls := make([]string, 0, 2)
	listen := func(network, address string) (net.Listener, error) {
		calls = append(calls, address)
		if len(calls) == 1 {
			return nil, errors.New("socket: address family not supported by protocol")
		}
		return net.Listen(network, "127.0.0.1:0")
	}
	listener, address, err := listenWithIPv4Fallback(listen, "[::]", "8080")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	if address != "0.0.0.0" || len(calls) != 2 || calls[0] != "[::]:8080" || calls[1] != "0.0.0.0:8080" {
		t.Fatalf("fallback address=%q calls=%v", address, calls)
	}
}

func TestListenWithIPv4FallbackDoesNotMaskOtherBindErrors(t *testing.T) {
	calls := 0
	wantErr := errors.New("bind: address already in use")
	listen := func(string, string) (net.Listener, error) {
		calls++
		return nil, wantErr
	}
	listener, address, err := listenWithIPv4Fallback(listen, "::", "443")
	if listener != nil || address != "::" || !errors.Is(err, wantErr) || calls != 1 {
		t.Fatalf("listener=%v address=%q err=%v calls=%d", listener, address, err, calls)
	}
}

func TestSelectAvailableServerPortUsesRandomRange(t *testing.T) {
	port, err := selectAvailableServerPort("127.0.0.1", net.Listen)
	if err != nil {
		t.Fatal(err)
	}
	value, err := strconv.Atoi(port)
	if err != nil || value < 64000 || value > 64999 {
		t.Fatalf("selected port = %q, err = %v; want 64000-64999", port, err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatalf("selected port %s remained bound: %v", port, err)
	}
	_ = listener.Close()
}
