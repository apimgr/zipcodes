package overlay

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base32"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/sha3"
)

func TestValidateVanitySearch(t *testing.T) {
	if _, err := ValidateVanitySearch("", 1); err == nil {
		t.Fatal("empty vanity prefix was accepted")
	}
	for _, prefix := range []string{"ABCDEFG", "a1", "a9", "abcdefg"} {
		if _, err := ValidateVanitySearch(prefix, 1); err == nil {
			t.Errorf("invalid vanity prefix %q was accepted", prefix)
		}
	}
	if _, err := ValidateVanitySearch("abc", runtime.NumCPU()+1); err == nil {
		t.Fatal("worker count above logical CPUs was accepted")
	}
	workers, err := ValidateVanitySearch("a2z", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := runtime.NumCPU() - 1
	if want < 1 {
		want = 1
	}
	if workers != want {
		t.Fatalf("default workers = %d, want %d", workers, want)
	}
}

func TestTorOnionAddressUsesV3Checksum(t *testing.T) {
	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	address := TorOnionAddress(publicKey)
	if len(address) != 62 || !strings.HasSuffix(address, ".onion") {
		t.Fatalf("invalid v3 onion address %q", address)
	}
	decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimSuffix(strings.ToUpper(address), ".ONION"))
	if err != nil || len(decoded) != 35 || !bytes.Equal(decoded[:32], publicKey) || decoded[34] != 3 {
		t.Fatalf("address payload does not contain the public key and v3 version: %q, %v", address, err)
	}
	checksumInput := append([]byte(".onion checksum"), publicKey...)
	checksumInput = append(checksumInput, 3)
	//nolint:govet // Keep the fixed-size checksum result for direct byte comparison.
	checksum := sha3.Sum256(checksumInput)
	if !bytes.Equal(decoded[32:34], checksum[:2]) {
		t.Fatalf("address payload has an invalid v3 checksum: %q", address)
	}
	if TorOnionAddress(ed25519.PublicKey{1, 2}) != "" {
		t.Fatal("invalid public key produced an address")
	}
}

func TestVanityManagerWritesPrivateTorCandidate(t *testing.T) {
	root := t.TempDir()
	manager, err := NewVanityManager(root)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	address := TorOnionAddress(publicKey)
	expandedSecret := torExpandedSecret(privateKey.Seed())
	if err := manager.writeCandidate(address, publicKey, expandedSecret); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(root, "tor", "vanity", address)
	for name, expectedSize := range map[string]int{"hs_ed25519_secret_key": 96, "hs_ed25519_public_key": 64, "hostname": len(address) + 1} {
		path := filepath.Join(candidate, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 || info.Size() != int64(expectedSize) {
			t.Errorf("%s mode/size = %04o/%d, want 0600/%d", name, info.Mode().Perm(), info.Size(), expectedSize)
		}
	}
	info, err := os.Stat(candidate)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("candidate directory mode = %04o, want 0700", info.Mode().Perm())
	}
	secret, err := os.ReadFile(filepath.Join(candidate, "hs_ed25519_secret_key"))
	if err != nil {
		t.Fatal(err)
	}
	header := []byte("== ed25519v1-secret: type0 ==")
	if !bytes.Equal(secret[:len(header)], header) || !bytes.Equal(secret[len(header):torKeyHeaderSize], make([]byte, torKeyHeaderSize-len(header))) || !bytes.Equal(secret[torKeyHeaderSize:], expandedSecret) {
		t.Fatal("Tor secret-key file does not preserve the native header and expanded secret bytes")
	}
	if bytes.Equal(secret[torKeyHeaderSize:], privateKey) {
		t.Fatal("Tor secret-key file contains Go's seed-plus-public-key form instead of the expanded secret")
	}
	if expandedSecret[0]&7 != 0 || expandedSecret[31]&0x80 != 0 || expandedSecret[31]&0x40 == 0 {
		t.Fatal("Tor expanded scalar does not have the Ed25519 clamping bits")
	}
	status := manager.Status()
	if status.State != "found" || len(status.Candidates) != 1 || status.Candidates[0] != address {
		t.Fatalf("candidate status = %+v", status)
	}
}

func TestVanityImportResolveAndSwapLifecycle(t *testing.T) {
	dataDir := t.TempDir()
	manager, err := NewVanityManager(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	address := TorOnionAddress(publicKey)
	secret := torExpandedSecret(privateKey.Seed())
	source := filepath.Join(t.TempDir(), "import")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string][]byte{
		"hs_ed25519_secret_key": torKeyFile("secret", secret),
		"hs_ed25519_public_key": torKeyFile("public", publicKey),
		"hostname":              []byte(address + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(source, name), contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	importedAddress, err := manager.Import(source)
	if err != nil || importedAddress != address {
		t.Fatalf("Import() = %q, %v; want %q", importedAddress, err, address)
	}
	for _, prefix := range []string{"", address[:12], address} {
		resolved, err := manager.ResolveCandidate(prefix)
		if err != nil || resolved != address {
			t.Fatalf("ResolveCandidate(%q) = %q, %v", prefix, resolved, err)
		}
	}
	if _, err := manager.Import(filepath.Join(source, "..", "missing")); err == nil {
		t.Fatal("missing imported key directory was accepted")
	}

	siteDir := filepath.Join(dataDir, "tor", "site")
	if err := os.Mkdir(siteDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siteDir, "old-key-marker"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	swap, appliedAddress, err := manager.BeginApply(siteDir, address)
	if err != nil || appliedAddress != address {
		t.Fatalf("BeginApply() = %q, %v", appliedAddress, err)
	}
	if _, err := os.Stat(filepath.Join(siteDir, "hs_ed25519_secret_key")); err != nil {
		t.Fatalf("applied Tor secret key missing: %v", err)
	}
	if err := swap.Rollback(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(siteDir, "old-key-marker")); err != nil || string(data) != "old" {
		t.Fatalf("rollback did not restore previous Tor site: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(manager.root, address)); err != nil {
		t.Fatalf("rollback did not restore candidate directory: %v", err)
	}

	swap, _, err = manager.BeginApply(siteDir, address)
	if err != nil {
		t.Fatal(err)
	}
	if err := swap.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(siteDir + ".previous"); !os.IsNotExist(err) {
		t.Fatalf("committed Tor swap retained prior key directory: %v", err)
	}
	if len(manager.Candidates()) != 0 {
		t.Fatalf("applied candidate remains available: %+v", manager.Candidates())
	}
}
