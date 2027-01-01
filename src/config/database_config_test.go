package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestNormalizeDatabaseDriverAliases(t *testing.T) {
	for input, expected := range map[string]string{
		"sqlite2": "sqlite", "sqlite3": "sqlite", "turso": "libsql", "LIBSQL": "libsql",
		"pgsql": "postgres", "postgresql": "postgres", "mysql": "mysql", "mariadb": "mysql",
		"mssql": "sqlserver", "sqlserver": "sqlserver",
	} {
		if got := NormalizeDatabaseDriver(input); got != expected {
			t.Errorf("NormalizeDatabaseDriver(%q) = %q, want %q", input, got, expected)
		}
	}
}

func TestDatabaseTLSSettingsLoadFromCanonicalKeys(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	writeConfigTestFile(t, configPath, "db:\n  sslmode: verify-full\n  ssl_ca: ca.pem\n  ssl_cert: client.pem\n  ssl_key: client-key.pem\n")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	database := cfg.Server.Database
	if database.SSLMode != "verify-full" || database.SSLCA != "ca.pem" || database.SSLCert != "client.pem" || database.SSLKey != "client-key.pem" {
		t.Fatalf("database TLS configuration = %#v", database)
	}
}

func TestInvalidDatabaseDriverUsesSQLiteDefault(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.Database.Driver = "unsupported-driver"
	validateConfig(cfg)
	if cfg.Server.Database.Driver != "sqlite" {
		t.Fatalf("invalid database driver default = %q, want sqlite", cfg.Server.Database.Driver)
	}
}

func TestInvalidFirstRunDatabaseDriverWarningNamesEnvironmentVariable(t *testing.T) {
	t.Setenv("DB_TYPE", "unsupported-driver")
	t.Setenv("DATABASE_URL", "")
	output := captureDatabaseConfigLogs(t)

	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "sqlite" {
		t.Fatalf("invalid first-run driver = %q, want sqlite", cfg.Server.Database.Driver)
	}
	warning := output.String()
	if !strings.Contains(warning, "DB_TYPE") {
		t.Fatalf("warning does not name the environment setting: %s", warning)
	}
	if strings.Contains(warning, "db.driver") {
		t.Fatalf("environment warning misidentifies the setting as a file key: %s", warning)
	}
}

func TestFirstRunDatabaseDriverWithoutURLIsAppliedAndSaved(t *testing.T) {
	t.Setenv("DB_TYPE", "turso")
	t.Setenv("DATABASE_URL", "")
	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "libsql" {
		t.Fatalf("first-run driver = %q, want normalized libsql", cfg.Server.Database.Driver)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "driver: libsql") {
		t.Fatalf("first-run driver was not persisted: %s", data)
	}
	values, err := readConfigMapForTest(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := getPath(values, []string{"server", "database"}); exists {
		t.Fatal("first-run config still writes database settings under server.database")
	}
	if got, exists := getPath(values, []string{"db", "driver"}); !exists || got != "libsql" {
		t.Fatalf("first-run db.driver = %#v, want libsql", got)
	}
}

func TestDatabaseURLSchemeOverridesEnvironmentDriverWithOneWarning(t *testing.T) {
	t.Setenv("DB_TYPE", "postgres")
	t.Setenv("DATABASE_URL", "libsql://db.example.test")
	output := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(filepath.Join(t.TempDir(), "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "libsql" {
		t.Fatalf("scheme-selected driver = %q, want libsql", cfg.Server.Database.Driver)
	}
	warnings := strings.Count(output.String(), "Warning:")
	if warnings != 1 || !strings.Contains(output.String(), "DATABASE_URL") || !strings.Contains(output.String(), "DB_TYPE") {
		t.Fatalf("scheme override must emit one warning naming both environment variables, got %d: %s", warnings, output.String())
	}
}

func captureDatabaseConfigLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})
	return &output
}

func TestDatabaseDriverComesFromURLScheme(t *testing.T) {
	for value, expected := range map[string]string{
		"file:/var/lib/zipcodes/server.db":                                                          "sqlite",
		"libsql://db.example.test":                                                                  "libsql",
		"https://db.example.test":                                                                   "libsql",
		"postgres://db.example.test":                                                                "postgres",
		"postgresql://db.example.test":                                                              "postgres",
		"mysql://zipcodes@db.example.test/zipcodes":                                                 "mysql",
		"mariadb://zipcodes@db.example.test/zipcodes":                                               "mysql",
		"sqlserver://zipcodes@db.example.test?database=zipcodes":                                    "sqlserver",
		"mssql://zipcodes@db.example.test?database=zipcodes":                                        "sqlserver",
		"host=db.example.test port=5432 dbname=zipcodes user=zipcodes":                              "postgres",
		"Server=tcp:db.example.test,1433;Database=zipcodes;UID=zipcodes;PWD=private-pass":           "sqlserver",
		"Data Source=db.example.test,1433;Database=zipcodes;User Id=zipcodes;Password=private-pass": "sqlserver",
	} {
		if got := DatabaseDriverFromURL(value); got != expected {
			t.Errorf("DatabaseDriverFromURL(%q) = %q, want %q", value, got, expected)
		}
	}
}

func TestNativePostgresConnectionStringIsCredentialAndDriverInput(t *testing.T) {
	connection := "host=db.example.test port=5432 dbname='zip codes' user=zipcodes password='private pass' sslmode=require"
	if got := DatabaseDriverFromURL(connection); got != "postgres" {
		t.Fatalf("native PostgreSQL driver = %q, want postgres", got)
	}
	if !databaseURLHasCredential(connection) {
		t.Fatal("native PostgreSQL password was not detected as a credential")
	}
	if databaseURLHasCredential("host=db.example.test port=5432 dbname=zipcodes user=zipcodes") {
		t.Fatal("credential-free native PostgreSQL connection was marked secret")
	}

	t.Setenv("DB_TYPE", "mysql")
	t.Setenv("DATABASE_URL", connection)
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "postgres" || cfg.Server.Database.URL != connection || cfg.Secrets.Server.Database.URL != connection {
		t.Fatalf("native PostgreSQL config = driver %q, url %q, secret url %q", cfg.Server.Database.Driver, cfg.Server.Database.URL, cfg.Secrets.Server.Database.URL)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverData), "private pass") || !strings.Contains(string(secretData), "private pass") {
		t.Fatalf("native PostgreSQL credential placement is incorrect: server=%s secrets=%s", serverData, secretData)
	}
}

func TestNativeMSSQLConnectionStringIsCredentialAndDriverInput(t *testing.T) {
	connection := "Server=tcp:db.example.test,1433;Database=zipcodes;UID=zipcodes;PWD={private; pass};Encrypt=yes;TrustServerCertificate=no"
	if got := DatabaseDriverFromURL(connection); got != "sqlserver" {
		t.Fatalf("native SQL Server driver = %q, want sqlserver", got)
	}
	if !databaseURLHasCredential(connection) {
		t.Fatal("native SQL Server password was not detected as a credential")
	}
	if databaseURLHasCredential("Server=db.example.test;Database=zipcodes;UID=zipcodes") {
		t.Fatal("credential-free native SQL Server connection was marked secret")
	}

	t.Setenv("DB_TYPE", "mysql")
	t.Setenv("DATABASE_URL", connection)
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "sqlserver" || cfg.Server.Database.URL != connection || cfg.Secrets.Server.Database.URL != connection {
		t.Fatalf("native SQL Server config = driver %q, url %q, secret url %q", cfg.Server.Database.Driver, cfg.Server.Database.URL, cfg.Secrets.Server.Database.URL)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverData), "private; pass") || !strings.Contains(string(secretData), "private; pass") {
		t.Fatalf("native SQL Server credential placement is incorrect: server=%s secrets=%s", serverData, secretData)
	}
}

func TestFirstRunDatabaseURLSchemeOverridesDriverEnvironment(t *testing.T) {
	t.Setenv("DB_TYPE", "sqlite")
	t.Setenv("DATABASE_URL", "libsql://db.example.test")

	directory := t.TempDir()
	cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "libsql" || cfg.Server.Database.URL != "libsql://db.example.test" {
		t.Fatalf("first-run database settings = driver %q, URL %q", cfg.Server.Database.Driver, cfg.Server.Database.URL)
	}

	data, err := os.ReadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "driver: libsql") || !strings.Contains(string(data), "url: libsql://db.example.test") {
		t.Fatalf("first-run database connection was not persisted: %s", data)
	}
}

func TestCredentialDatabaseURLMovesToSecrets(t *testing.T) {
	for _, name := range []string{"authToken", "auth_token", "jwt"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DATABASE_URL", "")
			directory := t.TempDir()
			configPath := filepath.Join(directory, "server.yml")
			content := "db:\n  driver: libsql\n  url: libsql://db.example.test?" + name + "=private-token\n"
			writeConfigTestFile(t, configPath, content)
			logs := captureDatabaseConfigLogs(t)
			cfg, err := LoadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Server.Database.URL != "libsql://db.example.test" || cfg.Secrets.Server.Database.URL != "libsql://db.example.test" || cfg.Secrets.Server.Database.Token != "private-token" {
				t.Fatalf("normalized database URL/token = %q / %q / %q", cfg.Server.Database.URL, cfg.Secrets.Server.Database.URL, cfg.Secrets.Server.Database.Token)
			}
			serverData, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
			if err != nil {
				t.Fatal(err)
			}
			for _, output := range []string{string(serverData), logs.String()} {
				if strings.Contains(output, "private-token") || strings.Contains(output, name+"=") {
					t.Fatalf("URL token or query parameter remained in config/logs: %s", output)
				}
			}
			if strings.Contains(string(secretData), name+"=") {
				t.Fatalf("token query parameter remained in secrets.yml: %s", secretData)
			}
			if !strings.Contains(string(secretData), "token: private-token") || !strings.Contains(string(secretData), "url: libsql://db.example.test") {
				t.Fatalf("secrets.yml does not contain the normalized URL and token: %s", secretData)
			}
		})
	}
}

func TestDatabaseURLQueryTokenUsesSeparateTokenPrecedence(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, configPath, "db:\n  driver: libsql\n  url: libsql://db.example.test?authToken=url-copy\n")
	if err := os.WriteFile(filepath.Join(directory, "secrets.yml"), []byte("db:\n  token: existing-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.URL != "libsql://db.example.test" || cfg.Secrets.Server.Database.Token != "existing-token" {
		t.Fatalf("separate token did not win: URL=%q token=%q", cfg.Server.Database.URL, cfg.Secrets.Server.Database.Token)
	}
	if !strings.Contains(logs.String(), "db.token") || strings.Contains(logs.String(), "url-copy") || strings.Contains(logs.String(), "existing-token") {
		t.Fatalf("token conflict warning must name only the setting: %s", logs.String())
	}
}

func TestFirstRunDatabaseURLMovesQueryTokenToSecrets(t *testing.T) {
	t.Setenv("DATABASE_URL", "libsql://db.example.test?jwt=environment-token")
	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "libsql" || cfg.Server.Database.URL != "libsql://db.example.test" || cfg.Secrets.Server.Database.Token != "environment-token" {
		t.Fatalf("first-run normalized database configuration = driver %q, URL %q, token %q", cfg.Server.Database.Driver, cfg.Server.Database.URL, cfg.Secrets.Server.Database.Token)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "environment-token") || !strings.Contains(string(data), "url: libsql://db.example.test") {
		t.Fatalf("first-run configuration did not persist a clean URL: %s", data)
	}
}

func TestCredentialDatabaseURLEnvironmentRemainsEffectiveInMemory(t *testing.T) {
	t.Setenv("DATABASE_URL", "libsql://user:private-pass@db.example.test")
	for _, name := range []string{"DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PASSWORD"} {
		t.Setenv(name, "")
	}
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.URL != "libsql://user:private-pass@db.example.test" {
		t.Fatalf("credential-bearing connection URL was not retained in memory: %q", cfg.Server.Database.URL)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverData), "private-pass") || !strings.Contains(string(secretData), "url: libsql://user:private-pass@db.example.test") {
		t.Fatalf("credential URL persistence is unsafe or incomplete: server=%s secrets=%s", serverData, secretData)
	}
}

func TestLibSQLDropsAndWarnsForUnsupportedQueryOptions(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	directory := t.TempDir()
	dropin := filepath.Join(directory, "server.d", "database.yml")
	if err := os.MkdirAll(filepath.Dir(dropin), 0o700); err != nil {
		t.Fatal(err)
	}
	original := "db:\n  url: libsql://db.example.test?region=private-region&tls=true\n"
	if err := os.WriteFile(dropin, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Server.Database.URL; got != "libsql://db.example.test" {
		t.Fatalf("effective libSQL URL = %q, want query-free URL", got)
	}
	if got := logs.String(); !strings.Contains(got, "region") || !strings.Contains(got, "tls") || strings.Contains(got, "private-region") {
		t.Fatalf("unsupported option warnings must name keys and omit values: %s", got)
	}
	loaded, err := readConfigMapForTest(dropin)
	if err != nil {
		t.Fatal(err)
	}
	if got, exists := getPath(loaded, []string{"db", "url"}); !exists || got != "libsql://db.example.test?region=private-region&tls=true" {
		t.Fatalf("db.url = %#v, want unchanged input URL", got)
	}
}

func readConfigMapForTest(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		return nil, err
	}
	return values, nil
}

func TestLibSQLDatabaseURLEnvironmentDropsUnsupportedQueryOptions(t *testing.T) {
	t.Setenv("DATABASE_URL", "libsql://db.example.test?region=private-region")
	logs := captureDatabaseConfigLogs(t)
	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.URL != "libsql://db.example.test" {
		t.Fatalf("first-run libSQL URL = %q, want query-free URL", cfg.Server.Database.URL)
	}
	if got := logs.String(); !strings.Contains(got, "DATABASE_URL") || !strings.Contains(got, "region") || strings.Contains(got, "private-region") {
		t.Fatalf("environment option warning must name the setting/key and omit values: %s", got)
	}
}

func TestLibSQLCredentialURLDropsUnsupportedQueryOptions(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, configPath, "db:\n  url: libsql://db.example.test?authToken=private-token&region=private-region\n")
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.URL != "libsql://db.example.test" || cfg.Secrets.Server.Database.URL != "libsql://db.example.test" || cfg.Secrets.Server.Database.Token != "private-token" {
		t.Fatalf("normalized database URL/token = %q / %q / %q", cfg.Server.Database.URL, cfg.Secrets.Server.Database.URL, cfg.Secrets.Server.Database.Token)
	}
	secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(secretData), "region") || strings.Contains(logs.String(), "private-region") || strings.Contains(logs.String(), "private-token") {
		t.Fatalf("unsupported option or credential leaked: secrets=%s logs=%s", secretData, logs.String())
	}
	if !strings.Contains(logs.String(), "region") {
		t.Fatalf("unsupported query option warning missing: %s", logs.String())
	}
}

func TestSeparateDatabaseEnvironmentSeedsLibSQLAndSecret(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("DB_TYPE", "LiBsQl")
	t.Setenv("DB_HOST", "db.example.test")
	t.Setenv("DB_PORT", "5432")
	t.Setenv("DB_NAME", "ignored-name")
	t.Setenv("DB_USER", "ignored-user")
	t.Setenv("DB_PASSWORD", "ignored-password")
	t.Setenv("DB_TOKEN", "private-db-token")
	directory := t.TempDir()
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "libsql" || cfg.Server.Database.URL != "libsql://db.example.test" {
		t.Fatalf("separate libSQL settings = driver %q, URL %q", cfg.Server.Database.Driver, cfg.Server.Database.URL)
	}
	if cfg.Secrets.Server.Database.Token != "private-db-token" {
		t.Fatal("DB_TOKEN did not seed the libSQL token")
	}
	serverData, err := os.ReadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	secretData, err := os.ReadFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverData), "private-db-token") || strings.Contains(logs.String(), "private-db-token") || strings.Contains(string(secretData), "ignored-password") || strings.Contains(logs.String(), "ignored-password") {
		t.Fatal("database credential or ignored password leaked")
	}
	if !strings.Contains(string(secretData), "token: private-db-token") {
		t.Fatalf("DB_TOKEN was not saved in secrets.yml: %s", secretData)
	}
	for _, ignored := range []string{"DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		if !strings.Contains(logs.String(), ignored) {
			t.Errorf("ignored unsupported field warning does not name %s: %s", ignored, logs.String())
		}
	}
	if strings.Contains(logs.String(), "ignored-name") || strings.Contains(logs.String(), "ignored-user") {
		t.Fatalf("ignored database values leaked in logs: %s", logs.String())
	}
}

func TestDatabaseHostPathInfersSQLite(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	databasePath := filepath.Join(t.TempDir(), "seeded.db")
	t.Setenv("DB_HOST", databasePath)
	cfg, err := LoadFile(filepath.Join(t.TempDir(), "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "sqlite" || cfg.Server.Database.URL != databasePath {
		t.Fatalf("path-based database settings = driver %q, URL %q", cfg.Server.Database.Driver, cfg.Server.Database.URL)
	}
}

func TestDatabaseHostRequiresDriverWhenNotAFilePath(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("DB_HOST", "remote.example.test")
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(filepath.Join(t.TempDir(), "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "libsql" || cfg.Server.Database.URL != "invalid://database-type-required" || cfg.Server.Database.URL == "" {
		t.Fatalf("host without driver was silently defaulted: driver=%q URL=%q", cfg.Server.Database.Driver, cfg.Server.Database.URL)
	}
	if !strings.Contains(logs.String(), "DB_TYPE") || strings.Contains(logs.String(), "remote.example.test") {
		t.Fatalf("missing-driver diagnostic must name the setting, not expose the host: %s", logs.String())
	}
}

func TestDatabaseURLWinsOverSeparateDatabaseEnvironment(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("DATABASE_URL", "libsql://saved.example.test")
	t.Setenv("DB_TYPE", "libsql")
	t.Setenv("DB_HOST", "ignored.example.test")
	t.Setenv("DB_TOKEN", "ignored-token")
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(filepath.Join(t.TempDir(), "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.URL != "libsql://saved.example.test" || cfg.Secrets.Server.Database.Token != "" {
		t.Fatalf("DATABASE_URL did not take precedence: URL=%q token=%q", cfg.Server.Database.URL, cfg.Secrets.Server.Database.Token)
	}
	warning := logs.String()
	if strings.Count(warning, "Warning:") != 1 || !strings.Contains(warning, "DB_TYPE") || !strings.Contains(warning, "DB_HOST") || !strings.Contains(warning, "DB_TOKEN") || strings.Contains(warning, "ignored-token") {
		t.Fatalf("DATABASE_URL precedence should warn once with names only: %s", warning)
	}
}

func TestUnsupportedDatabaseDriverEnvironmentIsIgnored(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("DATABASE_DRIVER", "postgres")
	t.Setenv("DB_HOST", filepath.Join(t.TempDir(), "seeded.db"))
	cfg, err := LoadFile(filepath.Join(t.TempDir(), "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "sqlite" {
		t.Fatalf("unsupported DATABASE_DRIVER changed the selected driver: %q", cfg.Server.Database.Driver)
	}
}

func TestDatabaseEnvironmentDoesNotOverrideSavedConnection(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	writeConfigTestFile(t, configPath, "db:\n  driver: sqlite\n  url: file:///saved.db\n")
	t.Setenv("DB_TYPE", "libsql")
	t.Setenv("DB_HOST", "changed.example.test")
	t.Setenv("DB_PASSWORD", "ignored-token")
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "sqlite" || cfg.Server.Database.URL != "file:///saved.db" || cfg.Secrets.Server.Database.Token != "" {
		t.Fatalf("init-only DB environment changed saved configuration: driver=%q URL=%q token=%q", cfg.Server.Database.Driver, cfg.Server.Database.URL, cfg.Secrets.Server.Database.Token)
	}
	if !strings.Contains(logs.String(), "database environment settings are init-only") || strings.Contains(logs.String(), "ignored-token") {
		t.Fatalf("saved database precedence warning missing or leaked a value: %s", logs.String())
	}
}

func TestSavedDatabaseURLTakesPrecedenceOverHostField(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	contents := "db:\n  driver: libsql\n  url: libsql://saved.example.test\n  host: ignored.example.test\n"
	writeConfigTestFile(t, configPath, contents)
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.URL != "libsql://saved.example.test" {
		t.Fatalf("host field replaced the saved URL: %q", cfg.Server.Database.URL)
	}
	if strings.Contains(logs.String(), "ignored.example.test") {
		t.Fatalf("configuration warning leaked a host value: %s", logs.String())
	}
}

func TestLocalizedBrandingMapIgnoresUnknownLanguageWithSourceWarning(t *testing.T) {
	directory := t.TempDir()
	brandingPath := filepath.Join(directory, "server.d", "branding.yml")
	if err := os.MkdirAll(filepath.Dir(brandingPath), 0o700); err != nil {
		t.Fatal(err)
	}
	contents := "branding:\n  tagline:\n    en: English\n    fr: Francais\n    zz: Unknown\n  description:\n    de: Beschreibung\n"
	if err := os.WriteFile(brandingPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := captureDatabaseConfigLogs(t)
	cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := ResolveBrandingText(cfg.Server.Branding.Tagline, "fr", cfg.Server.I18N.DefaultLanguage); got != "Francais" {
		t.Fatalf("French tagline = %q, want Francais", got)
	}
	if got := ResolveBrandingText(cfg.Server.Branding.Description, "fr", "de"); got != "Beschreibung" {
		t.Fatalf("default-language description = %q, want Beschreibung", got)
	}
	if output := logs.String(); strings.Count(output, "branding.tagline.zz") != 1 || !strings.Contains(output, "branding.yml:") {
		t.Fatalf("unknown language warning lacks one source-attributed entry: %s", output)
	}
}

func TestRemoteDatabaseSQLiteCacheConfig(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("DATA_DIR", dataDir)
	defaults := DefaultConfig().Server.Database.Cache
	if defaults.SyncInterval != "30s" || defaults.MaxAge != "1h" {
		t.Fatalf("database cache defaults = %#v", defaults)
	}
	path := filepath.Join(t.TempDir(), "server.yml")
	contents := "db:\n  driver: libsql\n  cache:\n    type: memory\n    pool_size: 10\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cache := cfg.Server.Database.Cache
	if cache.Path != "" || cache.SyncInterval != "30s" || cache.MaxAge != "1h" {
		t.Fatalf("database cache configuration = %#v", cache)
	}

	cacheRuntime := cfg.Server.Cache
	cacheRuntime.Type = "invalid"
	cacheRuntime.PoolSize = 0
	validateCacheConfig(&cacheRuntime, DefaultConfig().Server.Cache)
	runtimeDefaults := DefaultConfig().Server.Cache
	if cacheRuntime.Type != runtimeDefaults.Type || cacheRuntime.PoolSize != runtimeDefaults.PoolSize {
		t.Fatalf("invalid cache settings were not reset: %#v", cacheRuntime)
	}
}
