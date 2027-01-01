package overlay

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cretz/bine/control"
)

func TestBootstrapComplete(t *testing.T) {
	for _, value := range []string{
		"NOTICE BOOTSTRAP PROGRESS=100 TAG=done SUMMARY=Done",
		"PROGRESS=100",
	} {
		if !bootstrapComplete(value) {
			t.Errorf("bootstrap completion not recognized in %q", value)
		}
	}
	for _, value := range []string{"", "PROGRESS=99 TAG=loading", "NOTPROGRESS=100"} {
		if bootstrapComplete(value) {
			t.Errorf("incomplete bootstrap accepted in %q", value)
		}
	}
}

func TestParseTorBootstrapPercent(t *testing.T) {
	for input, want := range map[string]int{
		"NOTICE BOOTSTRAP PROGRESS=0 TAG=starting": 0,
		"NOTICE BOOTSTRAP PROGRESS=77 TAG=loading": 77,
		"PROGRESS=100":              100,
		"PROGRESS=120 TAG=complete": 100,
		"PROGRESS=-5":               0,
		"unknown":                   0,
	} {
		if got := parseTorBootstrapPercent(input); got != want {
			t.Errorf("parseTorBootstrapPercent(%q) = %d, want %d", input, got, want)
		}
	}
}

func TestTorControlHealthCheckFailsWhenControlEndpointIsUnavailable(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	controlFile := filepath.Join(t.TempDir(), "control_port")
	if err := os.WriteFile(controlFile, []byte("PORT="+address+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := &TorService{processExited: make(chan struct{}), controlPortFile: controlFile}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := service.CheckControl(ctx); err == nil {
		t.Fatal("health check accepted an unavailable Tor control endpoint")
	}
}

func TestWaitControlPortRequiresCompleteLoopbackRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control_port")
	service := &TorService{processExited: make(chan struct{})}
	if err := os.WriteFile(path, []byte("PORT=127.0.0.1:1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := waitControlPort(ctx, service, path, time.Second); err == nil {
		t.Fatal("partial control port record was accepted")
	}
	if err := os.WriteFile(path, []byte("PORT=127.0.0.1:1234\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	address, err := waitControlPort(context.Background(), service, path, time.Second)
	if err != nil || address != "127.0.0.1:1234" {
		t.Fatalf("waitControlPort() = %q, %v", address, err)
	}
	for _, invalid := range []string{"PORT=0.0.0.0:1234\n", "PORT=127.0.0.1:0\n", "PORT=127.0.0.1:1234\nextra\n"} {
		if err := os.WriteFile(path, []byte(invalid), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := waitControlPort(ctx, service, path, time.Second)
		cancel()
		if err == nil {
			t.Errorf("invalid control port record accepted: %q", invalid)
		}
	}
}

func TestWaitOnionHostname(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hostname")
	want := strings.Repeat("a", 56) + ".onion"
	if err := os.WriteFile(path, []byte(want+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := waitOnionHostname(context.Background(), path)
	if err != nil || got != want {
		t.Fatalf("waitOnionHostname() = %q, %v", got, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := waitOnionHostname(ctx, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing hostname without context cancellation returned successfully")
	}
}

func TestTorBinaryResolutionAndBackendListener(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "tor")
	if err := os.WriteFile(binary, []byte("tor executable"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveTorBinary(binary); err != nil || got != binary {
		t.Fatalf("ResolveTorBinary(%q) = %q, %v", binary, got, err)
	}
	if _, err := ResolveTorBinary(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing Tor executable was accepted")
	}
	if _, err := ResolveTorBinary(t.TempDir()); err == nil {
		t.Fatal("directory was accepted as a Tor executable")
	}
	listener, port, err := allocateTorBackendListener()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close fake Tor listener: %v", err)
		}
	})
	if port < 64000 || port > 64999 {
		t.Fatalf("allocated Tor backend port %d outside reserved range", port)
	}
	if listener.Addr().String() != net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) {
		t.Fatalf("Tor backend listener bound to %s", listener.Addr())
	}
}

func TestTorServiceAccessorsAndClose(t *testing.T) {
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	service := &TorService{
		ctx: ctx, cancel: cancel, backend: backend, proxyBackend: backend,
		backendPort: 64042, onionAddress: strings.Repeat("b", 56) + ".onion",
		processExited: make(chan struct{}),
	}
	if service.BackendListener() != backend || service.BackendPort() != 64042 || service.Done() != service.processExited || service.OnionAddress() == "" || service.OutboundEnabled() {
		t.Fatal("Tor service accessors returned unexpected state")
	}
	if client := service.GetHTTPClient(false); client.Timeout != 30*time.Second || client.Transport != nil {
		t.Fatalf("clearnet HTTP client = %#v", client)
	}
	service.setProcessError(errors.New("stopped"))
	if err := service.getProcessError(); err == nil || err.Error() != "stopped" {
		t.Fatalf("Tor process error = %v", err)
	}
	if err := service.ExitError(); err == nil || err.Error() != "stopped" {
		t.Fatalf("Tor exit error = %v", err)
	}
	if err := service.Close(); err != nil {
		t.Fatalf("close Tor service: %v", err)
	}
	if err := service.Close(); err != nil {
		t.Fatalf("second close Tor service: %v", err)
	}
	if _, err := backend.Accept(); err == nil {
		t.Fatal("Tor backend listener remained open after close")
	}
}

func TestTorServiceCloseBoundsUnresponsiveControlConnection(t *testing.T) {
	client, server := net.Pipe()
	defer func() {
		if err := server.Close(); err != nil {
			t.Errorf("close Tor control peer: %v", err)
		}
	}()
	service := &TorService{ctrl: control.NewConn(textproto.NewConn(client)), ctrlSocket: client}
	started := time.Now()
	if err := service.Close(); err != nil {
		t.Fatalf("close Tor service: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("close blocked %s on the Tor control connection", elapsed)
	}
}

func TestTorServiceCloseSignalsOnCommandSocketAfterStoppingEventReader(t *testing.T) {
	commandSocket, commandPeer := net.Pipe()
	eventSocket, eventPeer := net.Pipe()
	defer func() {
		if err := commandPeer.Close(); err != nil {
			t.Errorf("close Tor command peer: %v", err)
		}
	}()
	defer func() {
		if err := eventPeer.Close(); err != nil {
			t.Errorf("close Tor event peer: %v", err)
		}
	}()
	commands := make(chan string, 2)
	go func() {
		reader := textproto.NewReader(bufio.NewReader(commandPeer))
		writer := textproto.NewWriter(bufio.NewWriter(commandPeer))
		for range 2 {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			commands <- line
			if err := writer.PrintfLine("250 OK"); err != nil {
				return
			}
			if err := writer.W.Flush(); err != nil {
				return
			}
		}
	}()
	eventControl := control.NewConn(textproto.NewConn(eventSocket))
	eventDone := make(chan struct{})
	go func() {
		_ = eventControl.HandleEvents(context.Background())
		close(eventDone)
	}()
	service := &TorService{
		ctrl: control.NewConn(textproto.NewConn(commandSocket)), ctrlSocket: commandSocket,
		eventSocket: eventSocket,
	}
	started := time.Now()
	if err := service.Close(); err != nil {
		t.Fatalf("close Tor service: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("close blocked %s while stopping the Tor event reader", elapsed)
	}
	select {
	case <-eventDone:
	case <-time.After(time.Second):
		t.Fatal("Tor event reader remained blocked after its socket closed")
	}
	for _, want := range []string{"SIGNAL SHUTDOWN", "QUIT"} {
		select {
		case command := <-commands:
			if command != want {
				t.Fatalf("Tor control command %q, want %q", command, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("Tor control command %q was not sent", want)
		}
	}
}
