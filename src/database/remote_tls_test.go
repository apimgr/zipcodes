package database

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

func TestPostgresURLUsesConfiguredTLS(t *testing.T) {
	got, err := postgresURLWithTLS("postgres://zipcodes@example.test/zipcodes?sslmode=disable", RemoteTLSOptions{Mode: "verify-full", CAFile: "/config/ssl/ca.pem", CertFile: "/config/ssl/client.pem", KeyFile: "/config/ssl/client-key.pem"})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"sslmode=verify-full", "sslrootcert=%2Fconfig%2Fssl%2Fca.pem", "sslcert=%2Fconfig%2Fssl%2Fclient.pem", "sslkey=%2Fconfig%2Fssl%2Fclient-key.pem"} {
		if !strings.Contains(got, expected) {
			t.Errorf("configured PostgreSQL URL %q does not contain %q", got, expected)
		}
	}
}

func TestPostgresLibpqConnectionStringParsesAndUsesTLS(t *testing.T) {
	connection := "host=db.example.test port=5432 dbname='zip codes' user=zipcodes password='private pass' sslmode=require"
	parsed, err := postgresConfigWithTLS(connection, RemoteTLSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Host != "db.example.test" || parsed.Port != 5432 || parsed.Database != "zip codes" || parsed.User != "zipcodes" || parsed.Password != "private pass" || parsed.TLSConfig == nil {
		t.Fatalf("parsed PostgreSQL native config = host=%q port=%d db=%q user=%q password=%q TLS=%t", parsed.Host, parsed.Port, parsed.Database, parsed.User, parsed.Password, parsed.TLSConfig != nil)
	}
	prefer, err := postgresConfigWithTLS("host=db.example.test user=zipcodes sslmode=disable", RemoteTLSOptions{Mode: "prefer"})
	if err != nil {
		t.Fatal(err)
	}
	if prefer.TLSConfig == nil || len(prefer.Fallbacks) != 1 || prefer.Fallbacks[0].TLSConfig != nil {
		t.Fatalf("PostgreSQL prefer mode TLS configuration = %#v", prefer)
	}
}

func TestPostgresNativeConnectionErrorRedactsPassword(t *testing.T) {
	connection := "host=db.example.test user=zipcodes password='private pass'"
	message := "failed with " + connection + " and password=private"
	got := redactPostgresConnectionError(message, connection, nil)
	if strings.Contains(got, "private pass") || strings.Contains(got, "password=private") {
		t.Fatalf("PostgreSQL native connection error leaked credentials: %s", got)
	}
}

func TestMySQLConfiguredTLSBuildsTLSDSN(t *testing.T) {
	dsn, _, err := mysqlDSNFromURL("mysql://zipcodes@example.test/zipcodes", RemoteTLSOptions{Mode: "require"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mysqldriver.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.TLS == nil || parsed.TLS.MinVersion != tls.VersionTLS12 || !parsed.TLS.InsecureSkipVerify {
		t.Fatalf("MySQL TLS config = %#v", parsed.TLS)
	}
}

func TestMSSQLConfiguredTLSBuildsConnector(t *testing.T) {
	conn, err := openMSSQL("sqlserver://zipcodes@example.test?database=zipcodes", RemoteTLSOptions{Mode: "verify-full"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close SQL Server connector: %v", err)
		}
	}()
	if conn == nil {
		t.Fatal("SQL Server TLS connector is nil")
	}
}

func TestRemoteTLSRejectsIncompleteClientIdentity(t *testing.T) {
	if _, err := (RemoteTLSOptions{CertFile: "client.pem"}).tlsConfig(); err == nil {
		t.Fatal("TLS client certificate without its key was accepted")
	}
	if _, err := postgresURLWithTLS("postgres://zipcodes@example.test/zipcodes", RemoteTLSOptions{Mode: "unknown"}); err == nil {
		t.Fatal("unsupported database TLS mode was accepted")
	}
	if _, _, err := mysqlDSNFromURL("mysql://zipcodes@example.test/zipcodes", RemoteTLSOptions{Mode: "disable", CAFile: "ca.pem"}); err == nil {
		t.Fatal("CA file combined with disabled TLS was accepted")
	}
}

func TestRemoteTLSVerifyCAChecksChainWithoutHostname(t *testing.T) {
	now := time.Now()
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test root"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTemplate, rootTemplate, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "database certificate"},
		DNSNames: []string{"database.invalid"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, root, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(leafDER)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := (RemoteTLSOptions{Mode: "verify-ca", CAFile: caPath}).tlsConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf, root}}); err != nil {
		t.Fatalf("verify-ca rejected a valid chain with a different hostname: %v", err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: config.RootCAs, DNSName: "expected.database.invalid"}); err == nil {
		t.Fatal("test leaf unexpectedly passed full hostname verification")
	}
}
