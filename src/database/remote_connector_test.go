package database

import (
	"strings"
	"testing"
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

func TestOpenRemoteLibSQLRejectsQueryCredentialsAndTLS(t *testing.T) {
	for _, test := range []struct {
		name string
		url  string
		want string
	}{
		{name: "authToken", url: "libsql://db.example.test?authToken=query-secret", want: "server.database.token"},
		{name: "auth_token", url: "libsql://db.example.test?auth_token=query-secret", want: "server.database.token"},
		{name: "jwt", url: "libsql://db.example.test?jwt=query-secret", want: "server.database.token"},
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
	if err == nil || !strings.Contains(err.Error(), "server.database.token") {
		t.Fatalf("missing token error = %v", err)
	}
}
