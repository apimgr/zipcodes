package security

import (
	"bytes"
	"testing"
)

func TestAESGCMAtRestRoundTripAndRejections(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	plaintext := []byte("private contact metadata")
	ciphertext, err := EncryptAESGCM(key, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(ciphertext, plaintext) {
		t.Fatal("encrypted value equals plaintext")
	}
	decrypted, err := DecryptAESGCM(key, ciphertext)
	if err != nil || !bytes.Equal(decrypted, plaintext) {
		t.Fatalf("decrypt result = %q, err=%v", decrypted, err)
	}
	if _, err := DecryptAESGCM(bytes.Repeat([]byte{0x24}, 32), ciphertext); err == nil {
		t.Fatal("wrong key decrypted at-rest ciphertext")
	}
	if _, err := DecryptAESGCM(key, []byte("short")); err == nil {
		t.Fatal("short ciphertext was accepted")
	}
	if _, err := EncryptAESGCM(key[:16], plaintext); err == nil {
		t.Fatal("non-AES-256 key was accepted")
	}
}
