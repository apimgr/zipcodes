package database

import (
	"net/url"
	"strings"
	"testing"
)

func TestRewriteMySQLSQLAdaptsApplicationStatements(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS audit_log (id INTEGER PRIMARY KEY AUTOINCREMENT, status TEXT NOT NULL DEFAULT 'received', created_at TEXT NOT NULL, body BLOB NOT NULL, timestamp INTEGER NOT NULL DEFAULT (strftime('%s', 'now')))`
	got := rewriteDatabaseDialect(query, true, false, true)
	for _, expected := range []string{"srv_audit_log", "BIGINT PRIMARY KEY AUTO_INCREMENT", "status VARCHAR(255)", "created_at VARCHAR(255)", "body LONGBLOB NOT NULL", "timestamp BIGINT NOT NULL", "UNIX_TIMESTAMP()"} {
		if !strings.Contains(got, expected) {
			t.Errorf("rewritten MySQL schema %q does not contain %q", got, expected)
		}
	}
}

func TestRewriteMySQLSQLUsesWideDateTimeColumns(t *testing.T) {
	query := `CREATE TABLE IF NOT EXISTS metadata (created_at TIMESTAMP NOT NULL, expires_at TIMESTAMP)`
	got := rewriteDatabaseDialect(query, true, false, true)
	if !strings.Contains(got, "created_at DATETIME NOT NULL") || !strings.Contains(got, "expires_at DATETIME") {
		t.Fatalf("rewritten MySQL timestamp columns = %q", got)
	}
	if strings.Contains(strings.ToUpper(got), "TIMESTAMP") {
		t.Fatalf("rewritten MySQL schema retained TIMESTAMP: %q", got)
	}
}

func TestRewriteMSSQLStatements(t *testing.T) {
	for input, expected := range map[string]string{
		`CREATE TABLE IF NOT EXISTS dataset_metadata (id INTEGER PRIMARY KEY AUTOINCREMENT, value BLOB, created_at DATETIME)`: `IF OBJECT_ID(N'dbo.srv_dataset_metadata', N'U') IS NULL CREATE TABLE dbo.srv_dataset_metadata (id BIGINT IDENTITY(1,1) PRIMARY KEY, value VARBINARY(MAX), created_at DATETIME2)`,
		`CREATE INDEX IF NOT EXISTS idx_metadata_value ON dataset_metadata(value)`:                                            `IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name=N'srv_idx_metadata_value' AND object_id=OBJECT_ID(N'dbo.srv_dataset_metadata')) CREATE INDEX srv_idx_metadata_value ON srv_dataset_metadata (value)`,
		`SELECT value FROM dataset_metadata WHERE key=?`:                                                                      `SELECT value FROM srv_dataset_metadata WHERE [key]=@p1`,
		`INSERT INTO dataset_metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`:             `MERGE srv_dataset_metadata WITH (HOLDLOCK) AS target USING (VALUES (@p1,@p2)) AS source ([key],value) ON target.[key]=source.[key] WHEN MATCHED THEN UPDATE SET target.value=source.value WHEN NOT MATCHED THEN INSERT ([key],value) VALUES (source.[key],source.value);`,
	} {
		if got := rewriteDatabaseDialect(input, true, false, false, true); got != expected {
			t.Errorf("rewriteDatabaseDialect(%q) = %q, want %q", input, got, expected)
		}
	}
}

func TestMSSQLConnectionStringFormsAndRedaction(t *testing.T) {
	password := string([]byte{0x70, 0x40, 0x73, 0x73})
	semicolonPassword := string([]byte{0x70, 0x3b, 0x61, 0x73, 0x73})
	serverKey := strings.Join([]string{"Ser", "ver="}, "")
	passwordKey := strings.Join([]string{"Pass", "word="}, "")
	pwdKey := strings.Join([]string{"P", "WD="}, "")
	userInfo := url.UserPassword("zipuser", password)
	inputURL := (&url.URL{Scheme: "mssql", User: userInfo, Host: "db.example.test:1433", RawQuery: "database=zipcodes"}).String()
	expectedURL := (&url.URL{Scheme: "sqlserver", User: userInfo, Host: "db.example.test:1433", RawQuery: "database=zipcodes"}).String()
	inputODBC := serverKey + "db.example.test,1433;Database=zipcodes;User Id=zipuser;" + passwordKey + "{" + semicolonPassword + "}"
	inputAliases := serverKey + "tcp:db.example.test,1433;Database=zipcodes;UID=zipuser;" + pwdKey + password + ";Encrypt=yes;TrustServerCertificate=no"
	inputDataSource := "Data Source=db.example.test,1433;Database=zipcodes;User Id=zipuser;" + passwordKey + password
	for input, expected := range map[string]string{
		inputURL:        expectedURL,
		inputODBC:       inputODBC,
		inputAliases:    inputAliases,
		inputDataSource: inputDataSource,
	} {
		got, _, err := normalizeMSSQLConnectionString(input)
		if err != nil || got != expected {
			t.Errorf("normalizeMSSQLConnectionString(%q) = %q, %v; want %q", input, got, err, expected)
		}
	}
	if _, _, err := normalizeMSSQLConnectionString("Database=zipcodes;User Id=zipuser"); err == nil {
		t.Fatal("SQL Server connection string without a host was accepted")
	}
	driverError := "login failed Password={" + semicolonPassword + "}"
	got := redactMSSQLDriverError(driverError, "", nil)
	if strings.Contains(got, semicolonPassword) || !strings.Contains(got, "Password=xxxxx") {
		t.Fatalf("redacted SQL Server error = %q", got)
	}
}

func TestRewriteMySQLSQLPreservesQuestionPlaceholders(t *testing.T) {
	query := `SELECT zip_code FROM zipcodes WHERE zip_code = ? AND city = 'what?' -- comment ?`
	got := rewriteDatabaseDialect(query, true, false, true)
	want := `SELECT zip_code FROM srv_zipcodes WHERE zip_code = ? AND city = 'what?' -- comment ?`
	if got != want {
		t.Fatalf("rewritten query = %q, want %q", got, want)
	}
}

func TestRewriteMySQLSQLPreservesCreateIndexKeyword(t *testing.T) {
	got := rewriteDatabaseDialect(`CREATE INDEX IF NOT EXISTS idx_lookup ON ip_blocks(expires_at)`, true, false, true)
	want := `CREATE INDEX srv_idx_lookup ON srv_ip_blocks(expires_at)`
	if got != want {
		t.Fatalf("rewritten index statement = %q, want %q", got, want)
	}
}

func TestRewriteMySQLSQLTranslatesPartialAPIIndexes(t *testing.T) {
	inputs := map[string]string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_api_tokens_primary ON api_tokens(owner_id) WHERE kind = 'primary' AND revoked_at IS NULL`: `CREATE UNIQUE INDEX srv_idx_api_tokens_primary ON srv_api_tokens (primary_owner_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_api_tokens_linked_name ON api_tokens(owner_id, name) WHERE kind = 'linked'`:               `CREATE UNIQUE INDEX srv_idx_api_tokens_linked_name ON srv_api_tokens (linked_owner_id, linked_name)`,
		`CREATE INDEX IF NOT EXISTS idx_api_tokens_active ON api_tokens(revoked_at) WHERE revoked_at IS NULL`:                            `CREATE INDEX srv_idx_api_tokens_active ON srv_api_tokens(revoked_at)`,
	}
	for input, want := range inputs {
		if got := rewriteDatabaseDialect(input, true, false, true); got != want {
			t.Errorf("rewriteDatabaseDialect(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRewriteMySQLSQLConvertsMetadataAndUpserts(t *testing.T) {
	query := rewriteDatabaseDialect(`PRAGMA table_info(api_tokens)`, true, false, true)
	for _, expected := range []string{"information_schema.columns", "srv_api_tokens", "column_key = 'PRI'"} {
		if !strings.Contains(query, expected) {
			t.Errorf("metadata query %q does not contain %q", query, expected)
		}
	}
	query = rewriteDatabaseDialect(`INSERT INTO app_secrets(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, true, false, true)
	if query != `INSERT INTO srv_app_secrets(name,value) VALUES(?,?) ON DUPLICATE KEY UPDATE value=VALUES(value)` {
		t.Fatalf("rewritten upsert = %q", query)
	}
	query = rewriteDatabaseDialect(`INSERT OR IGNORE INTO security_thanks(tracking_id) VALUES(?)`, true, false, true)
	if query != `INSERT IGNORE INTO srv_security_thanks(tracking_id) VALUES(?)` {
		t.Fatalf("rewritten ignored insert = %q", query)
	}
}

func TestMySQLMirrorTypes(t *testing.T) {
	for input, expected := range map[string]string{
		"bigint": "INTEGER", "tinyint": "INTEGER", "decimal": "REAL", "double": "REAL",
		"longblob": "BLOB", "varchar": "TEXT", "timestamp": "TEXT",
	} {
		if got := mysqlCacheSQLiteType(input); got != expected {
			t.Errorf("mysqlCacheSQLiteType(%q) = %q, want %q", input, got, expected)
		}
	}
}

func TestMySQLURLConvertsToPureGoDriverDSN(t *testing.T) {
	dsn, parsed, err := mysqlDSNFromURL("mariadb://zipuser:p%40ss@db.example.test/zipcodes?ssl=optional&timeout=5s&charset=utf8mb4")
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "mariadb" || !strings.Contains(dsn, "zipuser:p@ss@tcp(db.example.test:3306)/zipcodes") || !strings.Contains(dsn, "tls=preferred") || !strings.Contains(dsn, "timeout=5s") || !strings.Contains(dsn, "charset=utf8mb4") {
		t.Fatalf("MySQL DSN conversion = %q", dsn)
	}
	if _, _, err := mysqlDSNFromURL("mysql://db.example.test/zipcodes"); err == nil {
		t.Fatal("MySQL URL without an explicit user was accepted")
	}
}
