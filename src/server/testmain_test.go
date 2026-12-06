package server

import (
	"crypto/rand"
	"os"
	"testing"
	"time"
)

var testCSRFSecret []byte

func TestMain(m *testing.M) {
	testCSRFSecret = make([]byte, 32)
	if _, err := rand.Read(testCSRFSecret); err != nil {
		os.Exit(1)
	}
	ConfigureCSRFSecrets(testCSRFSecret, nil, time.Time{})
	os.Exit(m.Run())
}
