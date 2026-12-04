package overlay

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newFakeSAM(t *testing.T) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	commands := make(chan string, 16)
	closed := make(chan struct{})
	t.Cleanup(func() {
		close(closed)
		_ = listener.Close()
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				reader := bufio.NewReader(conn)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimSpace(line)
					select {
					case commands <- line:
					default:
					}
					switch {
					case strings.HasPrefix(line, "HELLO VERSION"):
						_, _ = fmt.Fprintln(conn, "HELLO REPLY RESULT=OK VERSION=3.3")
					case strings.HasPrefix(line, "DEST GENERATE"):
						raw := make([]byte, 387)
						priv := i2pBase64.EncodeToString(raw)
						_, _ = fmt.Fprintf(conn, "DEST REPLY PUB=%s PRIV=%s RESULT=OK\n", base64.RawStdEncoding.EncodeToString(raw), priv)
					case strings.HasPrefix(line, "SESSION CREATE"):
						_, _ = fmt.Fprintln(conn, "SESSION STATUS RESULT=OK DESTINATION=local")
					case strings.HasPrefix(line, "STREAM FORWARD"):
						_, _ = fmt.Fprintln(conn, "STREAM STATUS RESULT=OK")
					case line == "QUIT":
						return
					}
				}
			}(conn)
		}
	}()
	return listener.Addr().String(), commands
}

func TestStartI2PUsesSAMAndPersistsDestination(t *testing.T) {
	address, commands := newFakeSAM(t)
	root := t.TempDir()
	service, err := StartI2P(context.Background(), I2PConfig{Enabled: true, Binary: filepath.Join(root, "missing-i2pd"), SAMAddress: address, BootstrapTimeout: 30}, Paths{
		Config: filepath.Join(root, "config"), Data: filepath.Join(root, "data"), Logs: filepath.Join(root, "logs"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if service.Provider() != ProviderSAM || !strings.HasSuffix(service.Address(), ".b32.i2p") || service.Status() != "building" {
		t.Fatalf("provider/address/status = %q/%q/%q", service.Provider(), service.Address(), service.Status())
	}
	hostnamePath := filepath.Join(root, "data", "i2p", "site", "hostname")
	hostname, err := os.ReadFile(hostnamePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(hostname)) != service.Address() {
		t.Fatalf("persisted I2P hostname = %q, want %q", strings.TrimSpace(string(hostname)), service.Address())
	}
	hostnameInfo, err := os.Stat(hostnamePath)
	if err != nil {
		t.Fatal(err)
	}
	if hostnameInfo.Mode().Perm() != 0o600 {
		t.Fatalf("I2P hostname mode = %04o, want 0600", hostnameInfo.Mode().Perm())
	}
	keyPath := filepath.Join(root, "data", "i2p", "site", "site-keys.dat")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("destination key mode = %04o, want 0600", info.Mode().Perm())
	}
	if err := service.StartForward(); err != nil {
		t.Fatal(err)
	}
	if service.Status() != "running" {
		t.Fatalf("forward status = %q, want running", service.Status())
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	if service.Status() != "disabled" || service.BackendListener() != nil {
		t.Fatalf("closed service status/listener = %q/%v", service.Status(), service.BackendListener())
	}
	seenGenerate, seenSession, seenForward := false, false, false
	deadline := time.After(time.Second)
	for !seenGenerate || !seenSession || !seenForward {
		select {
		case command := <-commands:
			seenGenerate = seenGenerate || strings.HasPrefix(command, "DEST GENERATE")
			seenSession = seenSession || strings.HasPrefix(command, "SESSION CREATE")
			seenForward = seenForward || strings.HasPrefix(command, "STREAM FORWARD")
		case <-deadline:
			t.Fatalf("SAM commands incomplete: generate=%t session=%t forward=%t", seenGenerate, seenSession, seenForward)
		}
	}
}

func TestStartI2PRejectsDisabledInvalidAndMissingProvider(t *testing.T) {
	root := t.TempDir()
	dirs := Paths{Config: filepath.Join(root, "config"), Data: filepath.Join(root, "data"), Logs: filepath.Join(root, "logs")}
	if _, err := StartI2P(context.Background(), I2PConfig{}, dirs); err != ErrI2PDisabled {
		t.Fatalf("disabled start error = %v", err)
	}
	if _, err := StartI2P(context.Background(), I2PConfig{Enabled: true, VirtualPort: 70000}, dirs); err == nil {
		t.Fatal("invalid virtual port was accepted")
	}
	if _, err := StartI2P(context.Background(), I2PConfig{Enabled: true, Binary: filepath.Join(root, "missing-i2pd"), SAMAddress: "127.0.0.1:1", BootstrapTimeout: 30}, dirs); err == nil || !strings.Contains(err.Error(), "no I2P provider") {
		t.Fatalf("missing provider error = %v", err)
	}
}

func TestSAMProtocolHelpersAndI2PDirectories(t *testing.T) {
	reply := parseSAMReply(`STREAM STATUS RESULT=OK MESSAGE="session ready"`)
	if reply.topic != "STREAM" || reply.action != "STATUS" || reply.kv["RESULT"] != "OK" || reply.kv["MESSAGE"] != "session ready" {
		t.Fatalf("parsed SAM reply = %#v", reply)
	}
	if err := validateConfig(DefaultConfig()); err != nil {
		t.Fatalf("default I2P config invalid: %v", err)
	}
	if err := validateConfig(I2PConfig{}); err == nil {
		t.Fatal("empty SAM address was accepted")
	}
	root := t.TempDir()
	if err := ensureI2PDirs(Paths{Config: filepath.Join(root, "config"), Data: filepath.Join(root, "data"), Logs: filepath.Join(root, "logs")}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(root, "config", "i2p"), filepath.Join(root, "data", "i2p", "site")} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("directory %s stat/mode = %v/%v", path, info, err)
		}
	}
}
