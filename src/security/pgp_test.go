package security

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
)

func TestReadArmoredPublicKeyAndEncrypt(t *testing.T) {
	entity, err := openpgp.NewEntity("Researcher", "", "researcher@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	var public bytes.Buffer
	publicArmor, err := armor.Encode(&public, "PGP PUBLIC KEY BLOCK", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := entity.Serialize(publicArmor); err != nil {
		t.Fatal(err)
	}
	if err := publicArmor.Close(); err != nil {
		t.Fatal(err)
	}
	entities, err := ReadArmoredPublicKey(public.Bytes())
	if err != nil || len(entities) != 1 {
		t.Fatalf("read public key entities=%d err=%v", len(entities), err)
	}
	ciphertext, err := EncryptArmoredToPublicKey(public.Bytes(), []byte("private report"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ciphertext), "-----BEGIN PGP MESSAGE-----") {
		t.Fatalf("encrypted message is not armored: %q", ciphertext)
	}
	if _, err := EncryptArmoredToPublicKey([]byte("invalid key"), []byte("report")); err == nil {
		t.Fatal("invalid public key was accepted")
	}
	if _, err := ReadArmoredPublicKey(nil); err == nil {
		t.Fatal("empty public key was accepted")
	}
}

func TestReadArmoredPublicKeyRejectsPrivateMaterial(t *testing.T) {
	entity, err := openpgp.NewEntity("Project", "", "security@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	var private bytes.Buffer
	if err := entity.SerializePrivate(&private, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadArmoredPublicKey(private.Bytes()); err == nil {
		t.Fatal("private key material was accepted as a public key")
	}
}

func TestPublicKeyURLValidation(t *testing.T) {
	for _, test := range []struct {
		value string
		want  bool
	}{
		{value: "https://keys.example.test/pub.asc", want: true},
		{value: " HTTPS://keys.example.test/pub.asc ", want: true},
		{value: "http://keys.example.test/pub.asc", want: false},
		{value: "", want: false},
	} {
		if got := IsPublicKeyURL(test.value); got != test.want {
			t.Errorf("IsPublicKeyURL(%q)=%v, want %v", test.value, got, test.want)
		}
	}
	for _, value := range []string{"", "http://example.test/key", "https://user@example.test/key", "https://example.test:444/key"} {
		if _, err := FetchArmoredPublicKey(context.Background(), value); err == nil {
			t.Errorf("FetchArmoredPublicKey(%q) unexpectedly succeeded", value)
		}
	}
}
