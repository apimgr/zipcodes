package database

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestOpenRemoteLibSQLUsesSeparateToken(t *testing.T) {
	db, err := openRemoteLibSQL("libsql://db.example.test", "separate-token")
	if err != nil {
		t.Fatalf("open remote connector: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close remote connector: %v", err)
	}
}

func TestOpenRemoteMirrorCandidateDoesNotRequireRemotePing(t *testing.T) {
	db, err := OpenRemoteMirrorCandidate("libsql://db.example.test", "separate-token", 2, 1, time.Minute, time.Minute)
	if err != nil {
		t.Fatalf("open lazy remote mirror candidate: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close lazy remote mirror candidate: %v", err)
	}
}

func TestOpenRemoteLibSQLRejectsQueryCredentialsAndTLS(t *testing.T) {
	for _, test := range []struct {
		name string
		url  string
		want string
	}{
		{name: "authToken", url: "libsql://db.example.test?authToken=query-secret", want: "db.token"},
		{name: "auth_token", url: "libsql://db.example.test?auth_token=query-secret", want: "db.token"},
		{name: "jwt", url: "libsql://db.example.test?jwt=query-secret", want: "db.token"},
		{name: "tls", url: "libsql://db.example.test?tls=false", want: "tls query parameter"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := openRemoteLibSQL(test.url, "separate-token")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("open remote URL error = %v, want %q", err, test.want)
			}
			if strings.Contains(err.Error(), "query-secret") {
				t.Fatalf("URL token leaked in error: %v", err)
			}
		})
	}
}

func TestOpenRemoteLibSQLRequiresSeparateToken(t *testing.T) {
	_, err := openRemoteLibSQL("libsql://db.example.test", " ")
	if err == nil || !strings.Contains(err.Error(), "db.token") {
		t.Fatalf("missing token error = %v", err)
	}
}

func TestOpenPostgresCreatesPureGoSQLPool(t *testing.T) {
	db, err := openPostgres("postgres://zipcodes:secret@127.0.0.1:5432/zipcodes?sslmode=disable")
	if err != nil {
		t.Fatalf("open PostgreSQL pool: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close PostgreSQL pool: %v", err)
	}
}

func TestOpenPostgresMirrorCandidateCanCloseBeforeConnect(t *testing.T) {
	db, err := OpenPostgresMirrorCandidate("postgres://zipcodes@127.0.0.1:5432/zipcodes?sslmode=disable", 2, 1, time.Minute, time.Minute)
	if err != nil {
		t.Fatalf("open lazy PostgreSQL mirror candidate: %v", err)
	}
	closed := make(chan error, 1)
	go func() { closed <- db.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("close lazy PostgreSQL mirror candidate: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closing a PostgreSQL mirror candidate before its first connection blocked")
	}
}

func TestInitializePostgresRejectsInvalidURLWithoutConnecting(t *testing.T) {
	if _, err := InitializePostgres("libsql://db.example.test", 1, 1, time.Minute, time.Minute); err == nil || !strings.Contains(err.Error(), "PostgreSQL connection string") {
		t.Fatalf("invalid PostgreSQL URL error = %v", err)
	}
}

func TestRedactPostgresCredential(t *testing.T) {
	password := "private" + "-password"
	databaseURL := (&url.URL{
		Scheme: "postgres",
		User:   url.UserPassword("operator", password),
		Host:   "db.example.test",
		Path:   "/zipcodes",
	}).String()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	got := redactPostgresCredential("dial "+databaseURL+" failed", parsed)
	if strings.Contains(got, password) || strings.Contains(got, "operator:") {
		t.Fatalf("PostgreSQL URL credential leaked: %q", got)
	}
	if !strings.Contains(got, "xxxxx@") {
		t.Fatalf("PostgreSQL URL credential was not masked: %q", got)
	}
}
