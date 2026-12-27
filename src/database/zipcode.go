package database

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/logging"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/microsoft/go-mssqldb"
	mssqldriver "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/tursodatabase/libsql-client-go/libsql"
	_ "modernc.org/sqlite"
)

// Zipcode represents a US zipcode record
type Zipcode struct {
	Zip       string      `json:"zip"`
	State     string      `json:"state"`
	StateFull string      `json:"state_full"`
	City      string      `json:"city"`
	County    string      `json:"county"`
	ZipCode   int         `json:"zip_code"`
	Latitude  interface{} `json:"latitude"`
	Longitude interface{} `json:"longitude"`
	Timezone  string      `json:"timezone"`
	AreaCodes []string    `json:"area_codes"`
}

func (z Zipcode) CanonicalID() string {
	if z.Zip != "" {
		return z.Zip
	}
	return fmt.Sprintf("%05d", z.ZipCode)
}

// MarshalJSON emits ZIP codes and coordinates in their public API forms.
func (z Zipcode) MarshalJSON() ([]byte, error) {
	type zipcodeJSON struct {
		Zip       string   `json:"zip"`
		State     string   `json:"state"`
		StateFull string   `json:"state_full"`
		City      string   `json:"city"`
		County    string   `json:"county"`
		ZipCode   int      `json:"zip_code"`
		Latitude  *float64 `json:"latitude"`
		Longitude *float64 `json:"longitude"`
		Timezone  string   `json:"timezone"`
		AreaCodes []string `json:"area_codes"`
	}
	zip := z.Zip
	if zip == "" {
		zip = fmt.Sprintf("%05d", z.ZipCode)
	}
	latitude := coordinatePointer(z.Latitude)
	longitude := coordinatePointer(z.Longitude)
	areaCodes := z.AreaCodes
	if areaCodes == nil {
		areaCodes = []string{}
	}
	return json.Marshal(zipcodeJSON{zip, z.State, z.StateFull, z.City, z.County, z.ZipCode, latitude, longitude, z.Timezone, areaCodes})
}

func coordinatePointer(value interface{}) *float64 {
	if value == nil {
		return nil
	}
	coordinate, err := strconv.ParseFloat(fmt.Sprint(value), 64)
	if err != nil {
		return nil
	}
	return &coordinate
}

// GetLatitudeString returns latitude as string
func (z *Zipcode) GetLatitudeString() string {
	if z.Latitude == nil {
		return ""
	}
	switch v := z.Latitude.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%.6f", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// GetLongitudeString returns longitude as string
func (z *Zipcode) GetLongitudeString() string {
	if z.Longitude == nil {
		return ""
	}
	switch v := z.Longitude.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%.6f", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// DB holds the database connection
type DB struct {
	conn                          *instrumentedSQLDB
	auditOutboxMu                 sync.Mutex
	rateTable                     string
	legacyTokenIDs                bool
	schedulerHistoryTextID        bool
	schedulerHistoryHasName       bool
	schedulerHistoryErrorRequired bool
	hotMu                         sync.Mutex
	hotTokens                     map[string]int64
	hotRates                      map[string]RateLimitCounter
	hotStop                       chan struct{}
	hotDone                       chan struct{}
	closeOnce                     sync.Once
	closeErr                      error
}

// Initialize creates and initializes the database
func Initialize(dbPath string) (*DB, error) {
	return InitializeWithPool(dbPath, 25, 5, 5*time.Minute, time.Minute)
}

// InitializeWithPool opens independent read-only and single-writer SQLite pools.
func InitializeWithPool(dbPath string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	if parsed, err := url.Parse(dbPath); err == nil && parsed.Scheme == "file" {
		if parsed.Host != "" && parsed.Host != "localhost" {
			return nil, fmt.Errorf("SQLite file URL must not name a remote host")
		}
		dbPath = parsed.Path
		if dbPath == "" {
			return nil, fmt.Errorf("SQLite file URL requires a path")
		}
	}
	if dbPath != ":memory:" {
		if err := validateDatabaseFilesystem(dbPath); err != nil {
			return nil, err
		}
	}
	if maxOpen <= 0 {
		maxOpen = 25
	}
	if maxIdle < 0 || maxIdle > maxOpen {
		maxIdle = min(5, maxOpen)
	}
	writeDB, err := sql.Open("sqlite", sqliteDSN(dbPath, false))
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)
	readDB, err := sql.Open("sqlite", sqliteDSN(dbPath, true))
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("failed to open SQLite read pool: %w", err)
	}
	readDB.SetMaxOpenConns(maxOpen)
	readDB.SetMaxIdleConns(maxIdle)
	readDB.SetConnMaxLifetime(maxLifetime)
	readDB.SetConnMaxIdleTime(maxIdleTime)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := writeDB.PingContext(ctx); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}
	if dbPath != ":memory:" {
		var journal string
		if err := writeDB.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil || !strings.EqualFold(journal, "wal") {
			_ = readDB.Close()
			_ = writeDB.Close()
			if err != nil {
				return nil, fmt.Errorf("enable WAL for %s: %w", dbPath, err)
			}
			return nil, fmt.Errorf("SQLite database %s refused WAL mode (got %q); local disk is required", dbPath, journal)
		}
	}
	if _, err := writeDB.ExecContext(ctx, "PRAGMA synchronous=NORMAL"); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, fmt.Errorf("set SQLite synchronous mode: %w", err)
	}
	db := &DB{conn: &instrumentedSQLDB{DB: readDB, writeDB: writeDB}, rateTable: "rate_limits", hotTokens: make(map[string]int64), hotRates: make(map[string]RateLimitCounter), hotStop: make(chan struct{}), hotDone: make(chan struct{})}

	// Create schema
	if err := db.createSchema(); err != nil {
		_ = db.conn.Close()
		return nil, fmt.Errorf("failed to create schema: %w", err)
	}
	if err := verifyInitializedDatabase(db); err != nil {
		_ = db.conn.Close()
		return nil, err
	}
	if _, err := db.DeleteExpiredIPBlocks(time.Now()); err != nil {
		_ = db.conn.Close()
		return nil, fmt.Errorf("remove expired IP blocks: %w", err)
	}
	if err := db.loadRateLimitEvents(); err != nil {
		_ = db.conn.Close()
		return nil, fmt.Errorf("load rate-limit state: %w", err)
	}
	go db.flushHotCountersLoop()

	return db, nil
}

// InitializeRemote opens the configured libSQL database through the pure-Go database/sql driver.
func InitializeRemote(databaseURL, token string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "libsql" && parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" {
		return nil, fmt.Errorf("remote database URL must use libsql://, https://, or an allowed private http:// host")
	}
	if parsed.Scheme == "http" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := validatePrivateHTTPHost(ctx, parsed.Hostname()); err != nil {
			return nil, err
		}
	}
	if maxOpen <= 0 {
		maxOpen = 25
	}
	if maxIdle < 0 {
		maxIdle = 5
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	conn, err := openRemoteLibSQL(parsed.String(), token)
	if err != nil {
		return nil, fmt.Errorf("open remote libSQL database: %w", err)
	}
	conn.SetMaxOpenConns(maxOpen)
	conn.SetMaxIdleConns(maxIdle)
	conn.SetConnMaxLifetime(maxLifetime)
	conn.SetConnMaxIdleTime(maxIdleTime)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("connect to remote libSQL database failed: %w", remoteConnectionFailure{cause: err, message: redactRemoteCredential(err.Error(), parsed, token), connection: isDatabaseConnectionError(err) || errors.Is(err, context.DeadlineExceeded)})
	}
	db := &DB{conn: &instrumentedSQLDB{DB: conn, writeDB: conn, remote: true}, rateTable: "rate_limits", hotTokens: make(map[string]int64), hotRates: make(map[string]RateLimitCounter), hotStop: make(chan struct{}), hotDone: make(chan struct{})}
	if err := db.createSchema(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("initialize remote libSQL schema: %s", redactRemoteCredential(err.Error(), parsed, token))
	}
	if err := verifyInitializedDatabase(db); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("verify remote libSQL integrity: %s", redactRemoteCredential(err.Error(), parsed, token))
	}
	if _, err := db.DeleteExpiredIPBlocks(time.Now()); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("remove expired remote IP blocks: %s", redactRemoteCredential(err.Error(), parsed, token))
	}
	if err := db.loadRateLimitEvents(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("load remote rate-limit state: %s", redactRemoteCredential(err.Error(), parsed, token))
	}
	go db.flushHotCountersLoop()
	return db, nil
}

// InitializePostgres opens a pooled PostgreSQL primary and initializes its prefixed schema.
func InitializePostgres(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	return InitializePostgresWithTLS(databaseURL, maxOpen, maxIdle, maxLifetime, maxIdleTime, RemoteTLSOptions{})
}

// InitializePostgresWithTLS opens a pooled PostgreSQL primary with configured TLS files.
func InitializePostgresWithTLS(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration, tlsOptions RemoteTLSOptions) (*DB, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() == "" || parsed.User == nil {
		return nil, fmt.Errorf("PostgreSQL database URL must use postgres:// or postgresql:// and include a user")
	}
	conn, err := openPostgres(databaseURL, tlsOptions)
	if err != nil {
		return nil, fmt.Errorf("configure PostgreSQL connection: %w", err)
	}
	configureRemotePool(conn, maxOpen, maxIdle, maxLifetime, maxIdleTime)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("connect to PostgreSQL failed: %w", remoteConnectionFailure{cause: err, message: redactPostgresCredential(err.Error(), parsed), connection: isDatabaseConnectionError(err)})
	}
	db := newRemoteDB(conn, true)
	db.conn.postgres = true
	if err := db.createSchema(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize PostgreSQL schema: %s", redactPostgresCredential(err.Error(), parsed))
	}
	if err := verifyInitializedDatabase(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("verify PostgreSQL schema: %s", redactPostgresCredential(err.Error(), parsed))
	}
	if _, err := db.DeleteExpiredIPBlocks(time.Now()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("remove expired PostgreSQL IP blocks: %s", redactPostgresCredential(err.Error(), parsed))
	}
	if err := db.loadRateLimitEvents(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("load PostgreSQL rate-limit state: %s", redactPostgresCredential(err.Error(), parsed))
	}
	return db, nil
}

// OpenPostgresMirrorCandidate creates a lazy primary handle for recovery with an existing local mirror.
func OpenPostgresMirrorCandidate(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	return OpenPostgresMirrorCandidateWithTLS(databaseURL, maxOpen, maxIdle, maxLifetime, maxIdleTime, RemoteTLSOptions{})
}

// OpenPostgresMirrorCandidateWithTLS creates a lazy PostgreSQL primary handle with configured TLS files.
func OpenPostgresMirrorCandidateWithTLS(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration, tlsOptions RemoteTLSOptions) (*DB, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() == "" || parsed.User == nil {
		return nil, fmt.Errorf("PostgreSQL database URL must use postgres:// or postgresql:// and include a user")
	}
	conn, err := openPostgres(databaseURL, tlsOptions)
	if err != nil {
		return nil, fmt.Errorf("configure PostgreSQL connection: %s", redactPostgresCredential(err.Error(), parsed))
	}
	configureRemotePool(conn, maxOpen, maxIdle, maxLifetime, maxIdleTime)
	db := newRemoteDB(conn, true)
	db.conn.postgres = true
	return db, nil
}

// InitializeMySQL opens a pooled MySQL or MariaDB primary and initializes its prefixed schema.
func InitializeMySQL(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	return InitializeMySQLWithTLS(databaseURL, maxOpen, maxIdle, maxLifetime, maxIdleTime, RemoteTLSOptions{})
}

// InitializeMySQLWithTLS opens a pooled MySQL or MariaDB primary with configured TLS files.
func InitializeMySQLWithTLS(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration, tlsOptions RemoteTLSOptions) (*DB, error) {
	dsn, parsed, err := mysqlDSNFromURL(databaseURL, tlsOptions)
	if err != nil {
		return nil, err
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("configure MySQL connection: %s", redactPostgresCredential(err.Error(), parsed))
	}
	configureRemotePool(conn, maxOpen, maxIdle, maxLifetime, maxIdleTime)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("connect to MySQL failed: %w", remoteConnectionFailure{cause: err, message: redactPostgresCredential(err.Error(), parsed), connection: isDatabaseConnectionError(err) || errors.Is(err, context.DeadlineExceeded)})
	}
	db := newRemoteDB(conn, false)
	db.conn.mysql = true
	if err := db.createSchema(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize MySQL schema: %s", redactPostgresCredential(err.Error(), parsed))
	}
	if err := verifyInitializedDatabase(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("verify MySQL schema: %s", redactPostgresCredential(err.Error(), parsed))
	}
	if _, err := db.DeleteExpiredIPBlocks(time.Now()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("remove expired MySQL IP blocks: %s", redactPostgresCredential(err.Error(), parsed))
	}
	if err := db.loadRateLimitEvents(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("load MySQL rate-limit state: %s", redactPostgresCredential(err.Error(), parsed))
	}
	return db, nil
}

// OpenMySQLMirrorCandidate opens a lazy primary handle for recovery with an existing local mirror.
func OpenMySQLMirrorCandidate(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	return OpenMySQLMirrorCandidateWithTLS(databaseURL, maxOpen, maxIdle, maxLifetime, maxIdleTime, RemoteTLSOptions{})
}

// OpenMySQLMirrorCandidateWithTLS creates a lazy MySQL primary handle with configured TLS files.
func OpenMySQLMirrorCandidateWithTLS(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration, tlsOptions RemoteTLSOptions) (*DB, error) {
	dsn, parsed, err := mysqlDSNFromURL(databaseURL, tlsOptions)
	if err != nil {
		return nil, err
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("configure MySQL connection: %s", redactPostgresCredential(err.Error(), parsed))
	}
	configureRemotePool(conn, maxOpen, maxIdle, maxLifetime, maxIdleTime)
	db := newRemoteDB(conn, false)
	db.conn.mysql = true
	return db, nil
}

// InitializeMSSQL opens a pooled SQL Server primary and initializes its prefixed schema.
func InitializeMSSQL(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	return InitializeMSSQLWithTLS(databaseURL, maxOpen, maxIdle, maxLifetime, maxIdleTime, RemoteTLSOptions{})
}

// InitializeMSSQLWithTLS opens a pooled SQL Server primary with configured TLS files.
func InitializeMSSQLWithTLS(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration, tlsOptions RemoteTLSOptions) (*DB, error) {
	connectionString, parsed, err := normalizeMSSQLConnectionString(databaseURL)
	if err != nil {
		return nil, err
	}
	conn, err := openMSSQL(connectionString, tlsOptions)
	if err != nil {
		return nil, fmt.Errorf("configure SQL Server connection: %s", redactMSSQLDriverError(err.Error(), connectionString, parsed))
	}
	configureRemotePool(conn, maxOpen, maxIdle, maxLifetime, maxIdleTime)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("connect to SQL Server failed: %w", remoteConnectionFailure{cause: err, message: redactMSSQLDriverError(err.Error(), connectionString, parsed), connection: isDatabaseConnectionError(err) || errors.Is(err, context.DeadlineExceeded)})
	}
	db := newRemoteDB(conn, false)
	db.conn.mssql = true
	if err := db.createSchema(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize SQL Server schema: %s", redactMSSQLDriverError(err.Error(), connectionString, parsed))
	}
	if err := verifyInitializedDatabase(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("verify SQL Server schema: %s", redactMSSQLDriverError(err.Error(), connectionString, parsed))
	}
	if _, err := db.DeleteExpiredIPBlocks(time.Now()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("remove expired SQL Server IP blocks: %s", redactMSSQLDriverError(err.Error(), connectionString, parsed))
	}
	if err := db.loadRateLimitEvents(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("load SQL Server rate-limit state: %s", redactMSSQLDriverError(err.Error(), connectionString, parsed))
	}
	return db, nil
}

// OpenMSSQLMirrorCandidate opens a lazy SQL Server handle for a previously synchronized local mirror.
func OpenMSSQLMirrorCandidate(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	return OpenMSSQLMirrorCandidateWithTLS(databaseURL, maxOpen, maxIdle, maxLifetime, maxIdleTime, RemoteTLSOptions{})
}

// OpenMSSQLMirrorCandidateWithTLS creates a lazy SQL Server primary handle with configured TLS files.
func OpenMSSQLMirrorCandidateWithTLS(databaseURL string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration, tlsOptions RemoteTLSOptions) (*DB, error) {
	connectionString, _, err := normalizeMSSQLConnectionString(databaseURL)
	if err != nil {
		return nil, err
	}
	conn, err := openMSSQL(connectionString, tlsOptions)
	if err != nil {
		return nil, fmt.Errorf("configure SQL Server connection: %s", redactMSSQLDriverError(err.Error(), connectionString, nil))
	}
	configureRemotePool(conn, maxOpen, maxIdle, maxLifetime, maxIdleTime)
	db := newRemoteDB(conn, false)
	db.conn.mssql = true
	return db, nil
}

func openPostgres(databaseURL string, configuredTLS ...RemoteTLSOptions) (*sql.DB, error) {
	var tlsOptions RemoteTLSOptions
	if len(configuredTLS) > 0 {
		tlsOptions = configuredTLS[0]
	}
	url, err := postgresURLWithTLS(databaseURL, tlsOptions)
	if err != nil {
		return nil, err
	}
	return sql.Open("pgx", url)
}

func openMSSQL(connectionString string, tlsOptions RemoteTLSOptions) (*sql.DB, error) {
	if strings.TrimSpace(tlsOptions.Mode) == "" && tlsOptions.CAFile == "" && tlsOptions.CertFile == "" && tlsOptions.KeyFile == "" {
		return sql.Open("sqlserver", connectionString)
	}
	parsed, err := msdsn.Parse(connectionString)
	if err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(tlsOptions.Mode))
	if mode == "disable" && (tlsOptions.CAFile != "" || tlsOptions.CertFile != "" || tlsOptions.KeyFile != "") {
		return nil, fmt.Errorf("database TLS files cannot be used when db.sslmode is disable")
	}
	switch mode {
	case "disable":
		parsed.Encryption = msdsn.EncryptionDisabled
	case "prefer":
		parsed.Encryption = msdsn.EncryptionOff
		parsed.TrustServerCertificate = true
	case "require":
		parsed.Encryption = msdsn.EncryptionRequired
		parsed.TrustServerCertificate = tlsOptions.CAFile == ""
	case "":
		if tlsOptions.CAFile != "" || tlsOptions.CertFile != "" || tlsOptions.KeyFile != "" {
			parsed.Encryption = msdsn.EncryptionRequired
			if tlsOptions.CAFile != "" {
				parsed.TrustServerCertificate = false
			}
		}
	case "verify-ca", "verify-full":
		parsed.Encryption = msdsn.EncryptionRequired
		parsed.TrustServerCertificate = false
	default:
		return nil, fmt.Errorf("unsupported database TLS mode %q", tlsOptions.Mode)
	}
	if mode == "disable" {
		return sql.OpenDB(mssqldriver.NewConnectorConfig(parsed)), nil
	}
	tlsConfig, err := tlsOptions.tlsConfig()
	if err != nil {
		return nil, err
	}
	if tlsConfig != nil {
		if mode == "verify-ca" {
			tlsConfig.InsecureSkipVerify = true // #nosec G402 -- VerifyConnection enforces chain validation without hostname validation.
			tlsConfig.VerifyConnection = func(state tls.ConnectionState) error { return verifyRemoteCertificateChain(state, tlsConfig.RootCAs) }
		}
		parsed.TLSConfig = tlsConfig
	}
	return sql.OpenDB(mssqldriver.NewConnectorConfig(parsed)), nil
}

func configureRemotePool(conn *sql.DB, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) {
	if maxOpen <= 0 {
		maxOpen = 25
	}
	if maxIdle < 0 {
		maxIdle = 5
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	conn.SetMaxOpenConns(maxOpen)
	conn.SetMaxIdleConns(maxIdle)
	conn.SetConnMaxLifetime(maxLifetime)
	conn.SetConnMaxIdleTime(maxIdleTime)
}

func newRemoteDB(conn *sql.DB, postgres bool) *DB {
	db := &DB{conn: &instrumentedSQLDB{DB: conn, writeDB: conn, remote: true, postgres: postgres}, rateTable: "rate_limits", hotTokens: make(map[string]int64), hotRates: make(map[string]RateLimitCounter), hotStop: make(chan struct{}), hotDone: make(chan struct{})}
	go db.flushHotCountersLoop()
	return db
}

func redactPostgresCredential(message string, parsed *url.URL) string {
	if parsed != nil && parsed.User != nil {
		message = strings.ReplaceAll(message, parsed.User.String()+"@", "xxxxx@")
		if password, ok := parsed.User.Password(); ok && password != "" {
			message = strings.ReplaceAll(message, password, "xxxxx")
		}
	}
	return message
}

// OpenRemoteMirrorCandidate opens the configured remote handle without requiring an initial connection.
// Callers must configure a previously synchronized local mirror before exposing the returned database.
func OpenRemoteMirrorCandidate(databaseURL, token string, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) (*DB, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "libsql" && parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" {
		return nil, fmt.Errorf("remote database URL must use libsql://, https://, or an allowed private http:// host")
	}
	if parsed.Scheme == "http" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := validatePrivateHTTPHost(ctx, parsed.Hostname()); err != nil {
			return nil, err
		}
	}
	if maxOpen <= 0 {
		maxOpen = 25
	}
	if maxIdle < 0 {
		maxIdle = 5
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	conn, err := openRemoteLibSQL(parsed.String(), token)
	if err != nil {
		return nil, fmt.Errorf("open remote libSQL database: %s", redactRemoteCredential(err.Error(), parsed, token))
	}
	conn.SetMaxOpenConns(maxOpen)
	conn.SetMaxIdleConns(maxIdle)
	conn.SetConnMaxLifetime(maxLifetime)
	conn.SetConnMaxIdleTime(maxIdleTime)
	db := &DB{conn: &instrumentedSQLDB{DB: conn, writeDB: conn, remote: true}, rateTable: "rate_limits", hotTokens: make(map[string]int64), hotRates: make(map[string]RateLimitCounter), hotStop: make(chan struct{}), hotDone: make(chan struct{})}
	go db.flushHotCountersLoop()
	return db, nil
}

// IsConnectionError reports whether an error is a classified remote connection failure.
func IsConnectionError(err error) bool {
	var remoteErr remoteConnectionFailure
	if errors.As(err, &remoteErr) {
		return remoteErr.connection
	}
	return isDatabaseConnectionError(err)
}

type remoteConnectionFailure struct {
	cause      error
	message    string
	connection bool
}

func (err remoteConnectionFailure) Error() string { return err.message }

func (err remoteConnectionFailure) Unwrap() error { return err.cause }

func openRemoteLibSQL(databaseURL, token string) (*sql.DB, error) {
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("remote libSQL auth token is required in db.token (secrets.yml)")
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid remote libSQL URL")
	}
	for key := range parsed.Query() {
		switch strings.ToLower(key) {
		case "authtoken", "auth_token", "jwt":
			return nil, fmt.Errorf("remote libSQL URL must not contain token query parameters; use db.token")
		case "tls":
			return nil, fmt.Errorf("remote libSQL URL must not contain a tls query parameter")
		}
	}
	connector, err := libsql.NewConnector(parsed.String(), libsql.WithAuthToken(token))
	if err != nil {
		return nil, fmt.Errorf("configure remote libSQL connection")
	}
	return sql.OpenDB(connector), nil
}

func validatePrivateHTTPHost(ctx context.Context, hostname string) error {
	if address, err := netip.ParseAddr(hostname); err == nil {
		if address.IsLoopback() || address.IsPrivate() {
			return nil
		}
		return fmt.Errorf("plain HTTP libSQL URLs require a loopback or private host")
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", hostname)
	if err != nil || len(addresses) == 0 {
		return fmt.Errorf("plain HTTP libSQL host must resolve only to private addresses")
	}
	for _, address := range addresses {
		if !address.IsLoopback() && !address.IsPrivate() {
			return fmt.Errorf("plain HTTP libSQL host must resolve only to private addresses")
		}
	}
	return nil
}

func redactRemoteCredential(message string, parsed *url.URL, token string) string {
	if token != "" {
		message = strings.ReplaceAll(message, token, "[REDACTED]")
	}
	if parsed != nil {
		if parsed.User != nil {
			if username := parsed.User.Username(); username != "" {
				message = strings.ReplaceAll(message, username, "[REDACTED]")
			}
			if password, ok := parsed.User.Password(); ok && password != "" {
				message = strings.ReplaceAll(message, password, "[REDACTED]")
			}
		}
		if value := parsed.Query().Get("authToken"); value != "" {
			message = strings.ReplaceAll(message, value, "[REDACTED]")
		}
		for key, values := range parsed.Query() {
			if strings.Contains(strings.ToLower(key), "token") || strings.Contains(strings.ToLower(key), "password") || strings.EqualFold(key, "pwd") {
				for _, value := range values {
					if value != "" {
						message = strings.ReplaceAll(message, value, "[REDACTED]")
					}
				}
			}
		}
		for _, part := range strings.Split(parsed.RawQuery, "&") {
			if strings.HasPrefix(part, "authToken=") {
				message = strings.ReplaceAll(message, strings.TrimPrefix(part, "authToken="), "[REDACTED]")
			}
		}
	}
	return message
}

func sqliteDSN(path string, readOnly bool) string {
	var dsn string
	if path == ":memory:" {
		dsn = "file:zipcodes-shared-memory?mode=memory&cache=shared"
	} else {
		dsn = (&url.URL{Scheme: "file", Path: path}).String()
	}
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	dsn += separator + "_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	if readOnly {
		dsn += "&_pragma=query_only(1)"
	} else {
		dsn += "&_txlock=immediate"
	}
	return dsn
}

// createSchema creates the database tables
func (db *DB) createSchema() error {
	schema := `
	CREATE TABLE IF NOT EXISTS dataset_metadata (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS rate_limits (
		key TEXT PRIMARY KEY,
		identity_key TEXT NOT NULL DEFAULT '',
		count INTEGER NOT NULL DEFAULT 1,
		prev_count INTEGER NOT NULL DEFAULT 0,
		window_start INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
		updated_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
		bucket_tokens REAL NOT NULL DEFAULT -1,
		bucket_updated_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE IF NOT EXISTS rate_limit_identity_groups (
		identity_key TEXT PRIMARY KEY,
		last_seen INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_rate_limit_identity_groups_lru ON rate_limit_identity_groups(last_seen);
	CREATE TABLE IF NOT EXISTS rate_limit_identity_evictions (
		identity_key TEXT PRIMARY KEY,
		evicted_at INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS rate_limit_identity_state (
		id INTEGER PRIMARY KEY CHECK(id = 1),
		eviction_watermark INTEGER NOT NULL DEFAULT 0,
		identity_count INTEGER NOT NULL DEFAULT 0
	);
	INSERT INTO rate_limit_identity_state(id, eviction_watermark, identity_count) VALUES(1, 0, 0) ON CONFLICT(id) DO NOTHING;

	CREATE TABLE IF NOT EXISTS ip_blocks (
		ip TEXT PRIMARY KEY,
		reason TEXT NOT NULL,
		blocked_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		offense_count INTEGER NOT NULL DEFAULT 1,
		auto_blocked INTEGER NOT NULL DEFAULT 1
	);
	CREATE INDEX IF NOT EXISTS idx_ip_blocks_expiry ON ip_blocks(expires_at);

	CREATE TABLE IF NOT EXISTS audit_log (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
		level TEXT NOT NULL DEFAULT 'info',
		category TEXT NOT NULL,
		action TEXT NOT NULL,
		source TEXT,
		actor_ip TEXT,
		target_type TEXT,
		target_id TEXT,
		details TEXT,
		success INTEGER NOT NULL DEFAULT 1
	);

	CREATE TABLE IF NOT EXISTS audit_outbox (
		id TEXT PRIMARY KEY,
		event_json TEXT NOT NULL,
		created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
	);
	CREATE INDEX IF NOT EXISTS idx_audit_timestamp ON audit_log(timestamp);
	CREATE INDEX IF NOT EXISTS idx_audit_category ON audit_log(category);
	CREATE INDEX IF NOT EXISTS idx_audit_actor_ip ON audit_log(actor_ip);
	CREATE INDEX IF NOT EXISTS idx_audit_target ON audit_log(target_type, target_id);

	CREATE TABLE IF NOT EXISTS scheduler_tasks (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 1,
		schedule TEXT NOT NULL,
		last_run INTEGER,
		next_run INTEGER,
		last_status TEXT,
		last_error TEXT,
		run_count INTEGER NOT NULL DEFAULT 0,
		fail_count INTEGER NOT NULL DEFAULT 0,
		locked_by TEXT,
		locked_at INTEGER
	);
	CREATE TABLE IF NOT EXISTS scheduler_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		task_id TEXT NOT NULL,
		started_at INTEGER NOT NULL,
		finished_at INTEGER,
		status TEXT NOT NULL,
		error TEXT,
		duration_ms INTEGER
	);
	CREATE TABLE IF NOT EXISTS update_check_state (
		id TEXT PRIMARY KEY,
		channel TEXT NOT NULL,
		current_version TEXT NOT NULL,
		latest_version TEXT NOT NULL,
		available INTEGER NOT NULL,
		checked_at INTEGER NOT NULL
	);

	CREATE TABLE IF NOT EXISTS backups (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		filename TEXT NOT NULL UNIQUE,
		filepath TEXT NOT NULL,
		size_bytes INTEGER NOT NULL,
		type TEXT NOT NULL DEFAULT 'auto',
		created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
		checksum TEXT,
		notes TEXT
	);
	CREATE INDEX IF NOT EXISTS idx_backups_created ON backups(created_at);

	CREATE TABLE IF NOT EXISTS app_secrets (
		name TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS owners (
		id TEXT PRIMARY KEY,
		created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
		last_seen_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now'))
	);

	CREATE TABLE IF NOT EXISTS api_tokens (
		id TEXT PRIMARY KEY,
		owner_id TEXT NOT NULL REFERENCES owners(id) ON DELETE CASCADE,
		kind TEXT NOT NULL CHECK (kind IN ('primary', 'linked')),
		name TEXT,
		scope TEXT NOT NULL DEFAULT 'read-write' CHECK (scope IN ('read', 'read-write', 'global')),
		token_hash TEXT NOT NULL UNIQUE,
		token_prefix TEXT NOT NULL,
		token_last4 TEXT NOT NULL,
		token_enc TEXT NOT NULL,
		created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
		rotated_at INTEGER,
		expires_at INTEGER,
		last_used_at INTEGER,
		revoked_at INTEGER,
		revoked_reason TEXT
	);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_api_tokens_primary ON api_tokens(owner_id) WHERE kind = 'primary' AND revoked_at IS NULL;
	CREATE UNIQUE INDEX IF NOT EXISTS idx_api_tokens_linked_name ON api_tokens(owner_id, name) WHERE kind = 'linked';
	CREATE INDEX IF NOT EXISTS idx_api_tokens_hash ON api_tokens(token_hash);
	CREATE INDEX IF NOT EXISTS idx_api_tokens_prefix ON api_tokens(token_prefix);
	CREATE INDEX IF NOT EXISTS idx_api_tokens_owner ON api_tokens(owner_id);
	CREATE INDEX IF NOT EXISTS idx_api_tokens_active ON api_tokens(revoked_at) WHERE revoked_at IS NULL;

	CREATE TABLE IF NOT EXISTS security_reports (
		tracking_id TEXT PRIMARY KEY,
		id_window INTEGER NOT NULL,
		severity TEXT NOT NULL,
		component TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'received',
		body_enc BLOB NOT NULL,
		body_alg TEXT NOT NULL,
		contact_enc BLOB,
		researcher_language TEXT NOT NULL DEFAULT 'en',
		credit_pref TEXT NOT NULL DEFAULT 'no',
		credit_name TEXT,
		researcher_comment TEXT NOT NULL DEFAULT '',
		disclosure_date TEXT,
		cve_requested INTEGER NOT NULL DEFAULT 0,
		token_hash TEXT NOT NULL,
		token_last_used TEXT,
		created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		closed_at TEXT
	);
	CREATE INDEX IF NOT EXISTS idx_security_reports_status ON security_reports(status, created_at);

	CREATE TABLE IF NOT EXISTS security_pgp_key_metadata (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		fingerprint VARCHAR(40) NOT NULL,
		created_at TIMESTAMP NOT NULL,
		expires_at TIMESTAMP,
		last_rotated_at TIMESTAMP,
		keyservers_published TEXT NOT NULL DEFAULT '[]',
		revoked BOOLEAN NOT NULL DEFAULT FALSE
	);

	CREATE TABLE IF NOT EXISTS security_thanks (
		tracking_id TEXT PRIMARY KEY,
		credit TEXT NOT NULL,
		severity TEXT NOT NULL,
		disclosed_on TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS captcha_challenges (
		id TEXT PRIMARY KEY,
		answer_hash TEXT NOT NULL,
		expires_at INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_captcha_challenges_expires ON captcha_challenges(expires_at);

	CREATE TABLE IF NOT EXISTS zipcodes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		state TEXT NOT NULL,
		city TEXT NOT NULL,
		county TEXT,
		zip_code INTEGER NOT NULL UNIQUE,
		latitude TEXT,
		longitude TEXT,
		state_full TEXT NOT NULL DEFAULT '',
		timezone TEXT NOT NULL DEFAULT '',
		area_codes TEXT NOT NULL DEFAULT '[]',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);

	CREATE INDEX IF NOT EXISTS idx_zip_code ON zipcodes(zip_code);
	CREATE INDEX IF NOT EXISTS idx_city ON zipcodes(city);
	CREATE INDEX IF NOT EXISTS idx_state ON zipcodes(state);
	CREATE INDEX IF NOT EXISTS idx_state_city ON zipcodes(state, city);
	CREATE INDEX IF NOT EXISTS idx_zipcodes_latitude_numeric ON zipcodes(CAST(latitude AS REAL));
	CREATE INDEX IF NOT EXISTS idx_zipcodes_longitude_numeric ON zipcodes(CAST(longitude AS REAL));
	`

	ctx, cancel := context.WithTimeout(context.Background(), migrationDatabaseOperationTimeout)
	defer cancel()
	ctx = withDatabaseQueryTimeout(ctx, migrationDatabaseOperationTimeout)
	if err := db.migrateRateLimitSchema(ctx); err != nil {
		return err
	}
	if db.rateTable == "" {
		db.rateTable = "rate_limits"
	}
	for _, statement := range strings.Split(schema, ";") {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		if _, err := db.conn.ExecContext(ctx, statement); err != nil {
			if db.conn.mysql && mysqlDuplicateIndex(err) {
				continue
			}
			return schemaMigrationError(statement, err)
		}
		if db.conn.mysql && strings.HasPrefix(strings.ToUpper(statement), "CREATE TABLE IF NOT EXISTS API_TOKENS") {
			if err := db.ensureMySQLAPITokenIndexColumns(ctx); err != nil {
				return fmt.Errorf("add MySQL API token index columns: %w", err)
			}
		}
		if db.conn.mysql && strings.HasPrefix(strings.ToUpper(statement), "CREATE TABLE IF NOT EXISTS ZIPCODES") {
			if err := db.ensureMySQLZipcodeIndexColumns(ctx); err != nil {
				return fmt.Errorf("add MySQL ZIP index columns: %w", err)
			}
		}
		if db.conn.mssql && strings.HasPrefix(strings.ToUpper(statement), "CREATE TABLE IF NOT EXISTS ZIPCODES") {
			if err := db.ensureMSSQLZipcodeIndexColumns(ctx); err != nil {
				return fmt.Errorf("add SQL Server ZIP index columns: %w", err)
			}
		}
	}
	if err := db.ensureRateLimitBucketColumns(ctx); err != nil {
		return fmt.Errorf("migrate rate-limit token-bucket columns: %w", err)
	}
	if err := db.ensureRateLimitIdentityColumns(ctx); err != nil {
		return fmt.Errorf("migrate rate-limit identity columns: %w", err)
	}
	if _, err := db.conn.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_rate_limit_identity_key ON `+db.rateLimitTable()+`(identity_key)`); err != nil {
		if !db.conn.mysql || !mysqlDuplicateIndex(err) {
			return fmt.Errorf("create rate-limit identity index: %w", err)
		}
	}
	rateIndex := "idx_rate_limits_window"
	if db.rateTable == "rate_limit_counters" {
		rateIndex = "idx_rate_limit_counters_window"
	}
	if _, err := db.conn.ExecContext(ctx, fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(window_start)`, rateIndex, db.rateTable)); err != nil {
		if !db.conn.mysql || !mysqlDuplicateIndex(err) {
			return fmt.Errorf("create rate-limit window index: %w", err)
		}
	}
	for _, statement := range []string{
		`ALTER TABLE zipcodes ADD COLUMN state_full TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE zipcodes ADD COLUMN timezone TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE zipcodes ADD COLUMN area_codes TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE audit_log ADD COLUMN source TEXT`,
		`ALTER TABLE security_reports ADD COLUMN researcher_language TEXT NOT NULL DEFAULT 'en'`,
	} {
		if _, err := db.conn.ExecContext(ctx, statement); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") && !isPostgresDuplicateColumn(err) && !mysqlDuplicateColumn(err) && !mssqlDuplicateColumn(err) {
			return schemaMigrationError(statement, err)
		}
	}
	if err := db.migrateAPITokenIDs(ctx); err != nil {
		return err
	}
	if err := db.migrateAPITokenScopes(ctx); err != nil {
		return err
	}
	return db.migrateSchedulerTables(ctx)
}

func (db *DB) ensureMySQLAPITokenIndexColumns(ctx context.Context) error {
	statements := []string{
		`ALTER TABLE srv_api_tokens ADD COLUMN primary_owner_id VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'primary' AND revoked_at IS NULL THEN owner_id ELSE NULL END) STORED`,
		`ALTER TABLE srv_api_tokens ADD COLUMN linked_owner_id VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'linked' THEN owner_id ELSE NULL END) STORED`,
		`ALTER TABLE srv_api_tokens ADD COLUMN linked_name VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'linked' THEN name ELSE NULL END) STORED`,
	}
	for _, statement := range statements {
		if _, err := db.conn.ExecContext(ctx, statement); err != nil && !mysqlDuplicateColumn(err) {
			return err
		}
	}
	return nil
}

func (db *DB) ensureMySQLZipcodeIndexColumns(ctx context.Context) error {
	statements := []string{
		`ALTER TABLE srv_zipcodes ADD COLUMN latitude_numeric DECIMAL(20,8) GENERATED ALWAYS AS (CAST(latitude AS DECIMAL(20,8))) STORED`,
		`ALTER TABLE srv_zipcodes ADD COLUMN longitude_numeric DECIMAL(20,8) GENERATED ALWAYS AS (CAST(longitude AS DECIMAL(20,8))) STORED`,
	}
	for _, statement := range statements {
		if _, err := db.conn.ExecContext(ctx, statement); err != nil && !mysqlDuplicateColumn(err) {
			return err
		}
	}
	return nil
}

func (db *DB) ensureMSSQLZipcodeIndexColumns(ctx context.Context) error {
	statements := []string{
		`IF COL_LENGTH(N'dbo.srv_zipcodes', N'latitude_numeric') IS NULL ALTER TABLE dbo.srv_zipcodes ADD latitude_numeric AS (TRY_CONVERT(DECIMAL(20,8), latitude)) PERSISTED`,
		`IF COL_LENGTH(N'dbo.srv_zipcodes', N'longitude_numeric') IS NULL ALTER TABLE dbo.srv_zipcodes ADD longitude_numeric AS (TRY_CONVERT(DECIMAL(20,8), longitude)) PERSISTED`,
	}
	for _, statement := range statements {
		if _, err := db.conn.ExecContext(ctx, statement); err != nil && !mssqlDuplicateColumn(err) {
			return err
		}
	}
	return nil
}

func mssqlDuplicateColumn(err error) bool {
	var driverErr mssqldriver.Error
	return errors.As(err, &driverErr) && driverErr.Number == 2705
}

func schemaMigrationError(statement string, err error) error {
	fields := strings.Fields(statement)
	table := "unknown"
	if len(fields) >= 3 {
		command := strings.ToUpper(fields[0])
		object := strings.ToUpper(fields[1])
		switch {
		case command == "ALTER" && object == "TABLE":
			table = fields[2]
		case command == "INSERT" && object == "INTO":
			table = fields[2]
		case command == "UPDATE":
			table = fields[1]
		case command == "CREATE" && object == "TABLE":
			index := 2
			if len(fields) > 4 && strings.EqualFold(fields[2], "IF") && strings.EqualFold(fields[3], "NOT") && strings.EqualFold(fields[4], "EXISTS") {
				index = 5
			}
			if index < len(fields) {
				table = fields[index]
			}
		case command == "CREATE" && object == "INDEX":
			for index, field := range fields {
				if strings.EqualFold(field, "ON") && index+1 < len(fields) {
					table = fields[index+1]
					break
				}
			}
		}
	}
	if parenthesis := strings.IndexByte(table, '('); parenthesis >= 0 {
		table = table[:parenthesis]
	}
	table = strings.Trim(table, "`\"'[](),")
	return fmt.Errorf("database schema migration failed for table %s, statement %q: %w", table, strings.TrimSpace(statement), err)
}

func (db *DB) migrateSchedulerTables(ctx context.Context) error {
	readColumns := func(table string) (map[string]bool, error) {
		rows, err := db.conn.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		columns := make(map[string]bool)
		for rows.Next() {
			var cid, notNull, primary int
			var name, typ string
			var defaultValue any
			if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &primary); err != nil {
				return nil, err
			}
			columns[name] = true
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return columns, nil
	}
	addColumn := func(table string, columns map[string]bool, name, definition string) error {
		if columns[name] {
			return nil
		}
		if _, err := db.conn.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+name+` `+definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", table, name, err)
		}
		columns[name] = true
		return nil
	}
	renameColumn := func(table string, columns map[string]bool, oldName, newName string) error {
		if columns[oldName] && !columns[newName] {
			statement := `ALTER TABLE ` + table + ` RENAME COLUMN ` + oldName + ` TO ` + newName
			if db.conn.mssql {
				statement = `EXEC sp_rename N'dbo.` + databaseObjectName(table, true) + "." + oldName + `', N'` + newName + `', 'COLUMN'`
			}
			if _, err := db.conn.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("rename %s.%s to %s: %w", table, oldName, newName, err)
			}
			delete(columns, oldName)
			columns[newName] = true
		}
		return nil
	}

	columns, err := readColumns("scheduler_tasks")
	if err != nil {
		return err
	}
	for _, rename := range [][2]string{{"task_id", "id"}, {"task_name", "name"}} {
		if err := renameColumn("scheduler_tasks", columns, rename[0], rename[1]); err != nil {
			return err
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"id", "TEXT"},
		{"name", "TEXT NOT NULL DEFAULT ''"},
		{"enabled", "INTEGER NOT NULL DEFAULT 1"},
		{"schedule", "TEXT NOT NULL DEFAULT '@every 24h'"},
		{"last_run", "INTEGER"},
		{"next_run", "INTEGER"},
		{"last_status", "TEXT"},
		{"last_error", "TEXT"},
		{"run_count", "INTEGER NOT NULL DEFAULT 0"},
		{"fail_count", "INTEGER NOT NULL DEFAULT 0"},
		{"locked_by", "TEXT"},
		{"locked_at", "INTEGER"},
	} {
		if err := addColumn("scheduler_tasks", columns, column.name, column.definition); err != nil {
			return err
		}
	}
	if columns["interval_seconds"] {
		if _, err := db.conn.ExecContext(ctx, `UPDATE scheduler_tasks SET schedule='@every ' || interval_seconds || 's' WHERE schedule='' AND interval_seconds > 0`); err != nil {
			return fmt.Errorf("preserve legacy scheduler interval: %w", err)
		}
	}
	if _, err := db.conn.ExecContext(ctx, `UPDATE scheduler_tasks SET id=name WHERE id IS NULL OR id=''`); err != nil {
		return fmt.Errorf("populate canonical scheduler task ids: %w", err)
	}
	if _, err := db.conn.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_scheduler_tasks_id ON scheduler_tasks(id)`); err != nil {
		return fmt.Errorf("index scheduler task ids: %w", err)
	}

	historyColumns, err := readColumns("scheduler_history")
	if err != nil {
		return err
	}
	db.schedulerHistoryHasName = historyColumns["name"]
	historyIDRows, err := db.conn.QueryContext(ctx, `PRAGMA table_info(scheduler_history)`)
	if err != nil {
		return err
	}
	for historyIDRows.Next() {
		var position, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := historyIDRows.Scan(&position, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = historyIDRows.Close()
			return err
		}
		if name == "id" && primaryKey != 0 && (strings.EqualFold(columnType, "TEXT") || db.conn.mysql && strings.EqualFold(columnType, "varchar") || db.conn.mssql && strings.EqualFold(columnType, "nvarchar")) {
			db.schedulerHistoryTextID = true
		}
		if name == "error" && notNull != 0 {
			db.schedulerHistoryErrorRequired = true
		}
	}
	if err := historyIDRows.Err(); err != nil {
		_ = historyIDRows.Close()
		return err
	}
	if err := historyIDRows.Close(); err != nil {
		return err
	}
	if err := renameColumn("scheduler_history", historyColumns, "ran_at", "started_at"); err != nil {
		return err
	}
	for _, column := range []struct{ name, definition string }{
		{"id", "INTEGER"},
		{"task_id", "TEXT NOT NULL DEFAULT ''"},
		{"started_at", "INTEGER NOT NULL DEFAULT 0"},
		{"finished_at", "INTEGER"},
		{"status", "TEXT NOT NULL DEFAULT 'interrupted'"},
		{"error", "TEXT"},
		{"duration_ms", "INTEGER"},
	} {
		if db.conn.mssql && column.name == "id" {
			column.definition = "BIGINT IDENTITY(1,1)"
		}
		if err := addColumn("scheduler_history", historyColumns, column.name, column.definition); err != nil {
			return err
		}
	}
	if db.conn.postgres {
		query := `WITH missing AS (SELECT ctid, row_number() OVER (ORDER BY started_at, task_id) + (SELECT COALESCE(MAX(id), 0) FROM scheduler_history) AS generated_id FROM scheduler_history WHERE id IS NULL) UPDATE scheduler_history AS history SET id=missing.generated_id FROM missing WHERE history.ctid=missing.ctid`
		if db.schedulerHistoryTextID {
			query = `UPDATE scheduler_history SET id='legacy-' || md5(ctid::text || clock_timestamp()::text) WHERE id IS NULL OR id=''`
		}
		if _, err := db.conn.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("populate scheduler history ids: %w", err)
		}
	} else if db.conn.mysql {
		if db.schedulerHistoryTextID {
			if _, err := db.conn.ExecContext(ctx, `UPDATE scheduler_history SET id=CONCAT('legacy-', UUID()) WHERE id IS NULL OR id=''`); err != nil {
				return fmt.Errorf("populate scheduler history ids: %w", err)
			}
		}
	} else if db.conn.mssql {
		if db.schedulerHistoryTextID {
			if _, err := db.conn.ExecContext(ctx, `UPDATE scheduler_history SET id=CONCAT('legacy-', CONVERT(varchar(36), NEWID())) WHERE id IS NULL OR id=''`); err != nil {
				return fmt.Errorf("populate scheduler history ids: %w", err)
			}
		}
	} else if _, err := db.conn.ExecContext(ctx, `UPDATE scheduler_history SET id=rowid WHERE id IS NULL`); err != nil {
		return fmt.Errorf("populate scheduler history ids: %w", err)
	}
	if historyColumns["name"] {
		if _, err := db.conn.ExecContext(ctx, `UPDATE scheduler_history SET task_id=name WHERE task_id=''`); err != nil {
			return fmt.Errorf("preserve legacy scheduler history task names: %w", err)
		}
	}
	if _, err := db.conn.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_scheduler_history_id ON scheduler_history(id)`); err != nil {
		return fmt.Errorf("index scheduler history ids: %w", err)
	}
	if _, err := db.conn.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_scheduler_history_task ON scheduler_history(task_id)`); err != nil {
		return err
	}
	_, err = db.conn.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_scheduler_history_started ON scheduler_history(started_at)`)
	return err
}

// migrateAPITokenIDs preserves legacy integer keys and adds opaque public UUIDs.
func (db *DB) migrateAPITokenIDs(ctx context.Context) error {
	rows, err := db.conn.QueryContext(ctx, `PRAGMA table_info(api_tokens)`)
	if err != nil {
		return err
	}
	idType := ""
	idIsPrimaryKey := false
	for rows.Next() {
		var position, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&position, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "id" {
			idType = strings.ToUpper(columnType)
			idIsPrimaryKey = primaryKey != 0
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if idType == "TEXT" || (db.conn.mysql || db.conn.mssql) && idType == "VARCHAR" {
		return nil
	}
	if idType == "" {
		return fmt.Errorf("api_tokens schema has no id column")
	}
	if !strings.Contains(idType, "INT") || !idIsPrimaryKey {
		return fmt.Errorf("api_tokens id must be TEXT or an integer primary key, got %q", idType)
	}
	columns, err := db.conn.QueryContext(ctx, `PRAGMA table_info(api_tokens)`)
	if err != nil {
		return err
	}
	hasPublicID := false
	for columns.Next() {
		var position, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := columns.Scan(&position, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = columns.Close()
			return err
		}
		hasPublicID = hasPublicID || name == "public_id"
	}
	if err := columns.Err(); err != nil {
		_ = columns.Close()
		return err
	}
	if err := columns.Close(); err != nil {
		return err
	}
	if !hasPublicID {
		if _, err := db.conn.ExecContext(ctx, `ALTER TABLE api_tokens ADD COLUMN public_id TEXT`); err != nil {
			return fmt.Errorf("add api_tokens.public_id: %w", err)
		}
	}
	db.legacyTokenIDs = true
	rows, err = db.conn.QueryContext(ctx, `SELECT id FROM api_tokens WHERE public_id IS NULL OR public_id='' ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read legacy token identifiers: %w", err)
	}
	type publicIDAssignment struct {
		internalID int64
		publicID   string
	}
	assignments := make([]publicIDAssignment, 0)
	for rows.Next() {
		var internalID int64
		if err := rows.Scan(&internalID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read legacy token key: %w", err)
		}
		publicID, err := NewAPITokenID()
		if err != nil {
			_ = rows.Close()
			return err
		}
		assignments = append(assignments, publicIDAssignment{internalID: internalID, publicID: publicID})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read legacy token keys: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := db.conn.Transaction(ctx, 5*time.Minute, func(tx *instrumentedTx) error {
		for _, assignment := range assignments {
			if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET public_id=? WHERE id=? AND (public_id IS NULL OR public_id='')`, assignment.publicID, assignment.internalID); err != nil {
				return fmt.Errorf("assign public token identifier: %w", err)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := db.conn.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_api_tokens_public_id ON api_tokens(public_id)`); err != nil {
		return fmt.Errorf("index api_tokens.public_id: %w", err)
	}
	return nil
}

func (db *DB) migrateAPITokenScopes(ctx context.Context) error {
	rows, err := db.conn.QueryContext(ctx, `PRAGMA table_info(api_tokens)`)
	if err != nil {
		return err
	}
	hasScope := false
	for rows.Next() {
		var position, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&position, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return err
		}
		hasScope = hasScope || name == "scope"
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !hasScope {
		if _, err := db.conn.ExecContext(ctx, `ALTER TABLE api_tokens ADD COLUMN scope TEXT NOT NULL DEFAULT 'read-write' CHECK (scope IN ('read', 'read-write', 'global'))`); err != nil {
			return err
		}
	}
	if _, err := db.conn.ExecContext(ctx, `UPDATE api_tokens SET scope='global' WHERE kind='primary' AND (scope IS NULL OR scope<>'global')`); err != nil {
		return err
	}
	_, err = db.conn.ExecContext(ctx, `UPDATE api_tokens SET scope='read-write' WHERE kind='linked' AND (scope IS NULL OR scope NOT IN ('read','read-write'))`)
	return err
}

// LoadFromJSON loads zipcode data from embedded JSON bytes
func (db *DB) LoadFromJSON(data []byte) error {
	// Parse JSON
	var zipcodes []Zipcode
	if err := json.Unmarshal(data, &zipcodes); err != nil {
		return fmt.Errorf("failed to parse JSON: %w", err)
	}
	if len(zipcodes) == 0 {
		return fmt.Errorf("refusing to replace ZIP data with an empty dataset")
	}
	seenCodes := make(map[int]struct{}, len(zipcodes))
	for index := range zipcodes {
		code := zipcodes[index].Zip
		if code == "" {
			code = fmt.Sprintf("%05d", zipcodes[index].ZipCode)
		}
		if len(code) != 5 {
			return fmt.Errorf("invalid ZIP code at dataset index %d", index)
		}
		for _, digit := range code {
			if digit < '0' || digit > '9' {
				return fmt.Errorf("invalid ZIP code at dataset index %d", index)
			}
		}
		codeValue, err := strconv.Atoi(code)
		if err != nil || codeValue <= 0 || (zipcodes[index].ZipCode != 0 && zipcodes[index].ZipCode != codeValue) {
			return fmt.Errorf("invalid ZIP code at dataset index %d", index)
		}
		if _, exists := seenCodes[codeValue]; exists {
			return fmt.Errorf("duplicate ZIP code at dataset index %d", index)
		}
		seenCodes[codeValue] = struct{}{}
		zipcodes[index].ZipCode = codeValue
	}
	digest := sha256.Sum256(data)
	datasetHash := hex.EncodeToString(digest[:])
	var loadedHash string
	readCtx, readCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer readCancel()
	if err := db.conn.QueryRowContext(readCtx, "SELECT value FROM dataset_metadata WHERE key = ?", "zipcodes_sha256").Scan(&loadedHash); err == nil && loadedHash == datasetHash {
		return nil
	}

	// Bound the complete static data import transaction.
	const datasetLoadTimeout = 5 * time.Minute
	loadCtx, loadCancel := context.WithTimeout(context.Background(), datasetLoadTimeout)
	defer loadCancel()
	loadCtx = withDatabaseQueryTimeout(loadCtx, datasetLoadTimeout)
	err := db.Transaction(loadCtx, datasetLoadTimeout, func(tx *instrumentedTx) error {
		if _, err := tx.Exec(`CREATE TEMP TABLE current_dataset_zipcodes (zip_code INTEGER PRIMARY KEY)`); err != nil {
			return fmt.Errorf("failed to stage dataset revision: %w", err)
		}
		stageStmt, err := tx.Prepare(`INSERT OR IGNORE INTO current_dataset_zipcodes(zip_code) VALUES(?)`)
		if err != nil {
			return fmt.Errorf("failed to prepare dataset staging: %w", err)
		}
		defer func() { _ = stageStmt.Close() }()

		// Prepare statement
		stmt, err := tx.Prepare(`
		INSERT INTO zipcodes (state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(zip_code) DO UPDATE SET state=excluded.state, city=excluded.city,
		county=excluded.county, latitude=excluded.latitude, longitude=excluded.longitude,
		state_full=excluded.state_full, timezone=excluded.timezone, area_codes=excluded.area_codes
	`)
		if err != nil {
			return fmt.Errorf("failed to prepare statement: %w", err)
		}
		defer func() { _ = stmt.Close() }()

		// Insert data
		for i, zc := range zipcodes {
			if _, err := stageStmt.Exec(zc.ZipCode); err != nil {
				return fmt.Errorf("failed to stage ZIP at dataset index %d: %w", i, err)
			}
			if zc.AreaCodes == nil {
				zc.AreaCodes = []string{}
			}
			areaCodes, err := json.Marshal(zc.AreaCodes)
			if err != nil {
				return fmt.Errorf("failed to encode area codes at index %d: %w", i, err)
			}
			_, err = stmt.Exec(zc.State, zc.City, zc.County, zc.ZipCode, zc.GetLatitudeString(), zc.GetLongitudeString(), zc.StateFull, zc.Timezone, string(areaCodes))
			if err != nil {
				return fmt.Errorf("failed to insert zipcode at index %d: %w", i, err)
			}

			if (i+1)%10000 == 0 {
				fmt.Printf("Loaded %d zipcodes...\n", i+1)
			}
		}

		if _, err := tx.Exec(`DELETE FROM zipcodes
		WHERE NOT EXISTS (SELECT 1 FROM current_dataset_zipcodes WHERE current_dataset_zipcodes.zip_code = zipcodes.zip_code)`); err != nil {
			return fmt.Errorf("failed to remove records absent from the current dataset: %w", err)
		}
		if _, err := tx.Exec(`DROP TABLE current_dataset_zipcodes`); err != nil {
			return fmt.Errorf("failed to finish dataset staging: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO dataset_metadata(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, "zipcodes_sha256", datasetHash); err != nil {
			return fmt.Errorf("failed to record dataset revision: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	fmt.Printf("Successfully loaded %d zipcodes\n", len(zipcodes))
	return nil
}

// SearchByZipCode finds a zipcode by its code
func (db *DB) SearchByZipCode(zipCode int) (*Zipcode, error) {
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var zc Zipcode
	var lat, lon, areaCodes string
	err := db.conn.QueryRowContext(queryCtx, `
		SELECT state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes
		FROM zipcodes WHERE zip_code = ?
	`, zipCode).Scan(&zc.State, &zc.City, &zc.County, &zc.ZipCode, &lat, &lon, &zc.StateFull, &zc.Timezone, &areaCodes)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	zc.Latitude = lat
	zc.Longitude = lon
	zc.Zip = fmt.Sprintf("%05d", zc.ZipCode)
	_ = json.Unmarshal([]byte(areaCodes), &zc.AreaCodes)
	return &zc, nil
}

// SearchByCity finds zipcodes by city name
func (db *DB) SearchByCity(city string) ([]Zipcode, error) {
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.conn.QueryContext(queryCtx, `
		SELECT state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes
		FROM zipcodes WHERE LOWER(city) = LOWER(?)
		ORDER BY state, zip_code
	`, city)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return db.scanZipcodes(rows)
}

// SearchByState finds zipcodes by state
func (db *DB) SearchByState(state string) ([]Zipcode, error) {
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.conn.QueryContext(queryCtx, `
		SELECT state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes
		FROM zipcodes WHERE UPPER(state) = UPPER(?)
		ORDER BY city, zip_code
	`, state)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return db.scanZipcodes(rows)
}

// SearchByStateAndCity finds zipcodes by state and city
func (db *DB) SearchByStateAndCity(state, city string) ([]Zipcode, error) {
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.conn.QueryContext(queryCtx, `
		SELECT state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes
		FROM zipcodes WHERE UPPER(state) = UPPER(?) AND LOWER(city) = LOWER(?)
		ORDER BY zip_code
	`, state, city)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return db.scanZipcodes(rows)
}

// SearchByPrefix finds zipcodes by prefix (e.g., "94" matches 94000-94999)
func (db *DB) SearchByPrefix(prefix string) ([]Zipcode, error) {
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.conn.QueryContext(queryCtx, `
		SELECT state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes
		FROM zipcodes WHERE printf('%05d', zip_code) LIKE ?
		ORDER BY zip_code
	`, prefix+"%")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return db.scanZipcodes(rows)
}

// AutoComplete provides autocomplete suggestions
func (db *DB) AutoComplete(query string, limit int) ([]string, error) {
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if limit <= 0 {
		limit = 10
	}

	query = strings.TrimSpace(query)
	if query == "" {
		return []string{}, nil
	}

	rows, err := db.conn.QueryContext(queryCtx, `
		SELECT DISTINCT city || ', ' || state as suggestion
		FROM zipcodes
		WHERE LOWER(city) LIKE LOWER(?) OR UPPER(state) LIKE UPPER(?)
		ORDER BY city
		LIMIT ?
	`, query+"%", query+"%", limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var suggestions []string
	for rows.Next() {
		var suggestion string
		if err := rows.Scan(&suggestion); err != nil {
			return nil, err
		}
		suggestions = append(suggestions, suggestion)
	}

	return suggestions, nil
}

// GetStats returns database statistics
func (db *DB) GetStats() (map[string]interface{}, error) {
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return db.GetStatsContext(queryCtx)
}

// GetStatsContext reads dataset counters using the caller's deadline.
func (db *DB) GetStatsContext(queryCtx context.Context) (map[string]interface{}, error) {
	stats := make(map[string]interface{})

	// Total zipcodes
	var total int
	err := db.conn.QueryRowContext(queryCtx, "SELECT COUNT(*) FROM zipcodes").Scan(&total)
	if err != nil {
		return nil, err
	}
	stats["total_zipcodes"] = total

	// Total states
	var states int
	err = db.conn.QueryRowContext(queryCtx, "SELECT COUNT(DISTINCT state) FROM zipcodes").Scan(&states)
	if err != nil {
		return nil, err
	}
	stats["total_states"] = states

	// Total cities
	var cities int
	err = db.conn.QueryRowContext(queryCtx, "SELECT COUNT(DISTINCT city) FROM zipcodes").Scan(&cities)
	if err != nil {
		return nil, err
	}
	stats["total_cities"] = cities

	return stats, nil
}

// scanZipcodes is a helper to scan multiple zipcode rows
func (db *DB) scanZipcodes(rows *sql.Rows) ([]Zipcode, error) {
	var zipcodes []Zipcode
	for rows.Next() {
		var zc Zipcode
		var lat, lon, areaCodes string
		if err := rows.Scan(&zc.State, &zc.City, &zc.County, &zc.ZipCode, &lat, &lon, &zc.StateFull, &zc.Timezone, &areaCodes); err != nil {
			return nil, err
		}
		zc.Latitude = lat
		zc.Longitude = lon
		zc.Zip = fmt.Sprintf("%05d", zc.ZipCode)
		_ = json.Unmarshal([]byte(areaCodes), &zc.AreaCodes)
		zipcodes = append(zipcodes, zc)
	}
	return zipcodes, rows.Err()
}

// GetRandom returns a random zipcode
func (db *DB) GetRandom() (*Zipcode, error) {
	queryCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var zc Zipcode
	var lat, lon, areaCodes string
	err := db.conn.QueryRowContext(queryCtx, `
		SELECT state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes
		FROM zipcodes ORDER BY RANDOM() LIMIT 1
	`).Scan(&zc.State, &zc.City, &zc.County, &zc.ZipCode, &lat, &lon, &zc.StateFull, &zc.Timezone, &areaCodes)
	if err != nil {
		return nil, err
	}

	zc.Latitude = lat
	zc.Longitude = lon
	zc.Zip = fmt.Sprintf("%05d", zc.ZipCode)
	_ = json.Unmarshal([]byte(areaCodes), &zc.AreaCodes)
	return &zc, nil
}

// Close closes the database connection
func (db *DB) Close() error {
	db.closeOnce.Do(func() {
		if db.hotStop != nil {
			close(db.hotStop)
			<-db.hotDone
		}
		db.closeErr = db.conn.Close()
	})
	return db.closeErr
}

// Write runs the supplied database-only work in a retryable immediate transaction.
func (db *DB) Write(ctx context.Context, fn func(*instrumentedTx) error) error {
	return db.conn.Transaction(ctx, 10*time.Second, fn)
}

// SetRuntimeFailureNotifier reports database write failures that cannot be
// served by a healthy local mirror.
func (db *DB) SetRuntimeFailureNotifier(notify func(error)) {
	if db != nil && db.conn != nil {
		db.conn.setRuntimeFailureNotifier(notify)
	}
}

// ProbeWrite checks that the configured database can commit a durable write probe.
func (db *DB) ProbeWrite(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	value := time.Now().UTC().Format(time.RFC3339Nano)
	return db.Write(ctx, func(tx *instrumentedTx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO dataset_metadata (key, value) VALUES ('maintenance_probe', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, value)
		return err
	})
}

// SecurityReport stores encrypted vulnerability report material and public-safe metadata.
type SecurityReport struct {
	TrackingID         string
	IDWindow           int64
	Severity           string
	Component          string
	Status             string
	BodyEncrypted      []byte
	BodyAlgorithm      string
	ContactEncrypted   []byte
	ResearcherLanguage string
	CreditPreference   string
	CreditName         *string
	CVERequested       bool
	TokenHash          string
	CreatedAt          time.Time
}

// CreateSecurityReport persists encrypted report data; plaintext is never accepted here.
func (db *DB) CreateSecurityReport(ctx context.Context, report SecurityReport) error {
	if report.TrackingID == "" || report.BodyAlgorithm == "" || len(report.BodyEncrypted) == 0 || report.TokenHash == "" {
		return fmt.Errorf("security report is missing required encrypted fields")
	}
	if report.Status == "" {
		report.Status = "received"
	}
	if language := i18n.FromAcceptLanguage(report.ResearcherLanguage); language != "" {
		report.ResearcherLanguage = language
	} else {
		report.ResearcherLanguage = "en"
	}
	if report.CreditPreference == "" {
		report.CreditPreference = "no"
	}
	created := report.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	timestamp := created.UTC().Format(time.RFC3339Nano)
	_, err := db.conn.ExecContext(ctx, `INSERT INTO security_reports
		(tracking_id,id_window,severity,component,status,body_enc,body_alg,contact_enc,researcher_language,credit_pref,credit_name,cve_requested,token_hash,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, report.TrackingID, report.IDWindow, report.Severity, report.Component, report.Status,
		report.BodyEncrypted, report.BodyAlgorithm, nullableBytes(report.ContactEncrypted), report.ResearcherLanguage, report.CreditPreference,
		report.CreditName, report.CVERequested, report.TokenHash, timestamp, timestamp)
	return err
}

// SecurityReportStatus returns only fields allowed on the researcher status page.
func (db *DB) SecurityReportStatus(ctx context.Context, trackingID string) (status, comment string, disclosureDate sql.NullString, err error) {
	err = db.conn.QueryRowContext(ctx, `SELECT status,researcher_comment,disclosure_date FROM security_reports WHERE tracking_id=?`, trackingID).Scan(&status, &comment, &disclosureDate)
	return
}

// IssueCaptchaChallenge stores only a SHA-256 answer hash and an expiry timestamp.
func (db *DB) IssueCaptchaChallenge(ctx context.Context, id, answer string, expiresAt time.Time) error {
	if id == "" || answer == "" || !expiresAt.After(time.Now()) {
		return fmt.Errorf("invalid captcha challenge")
	}
	hash := sha256.Sum256([]byte(strings.TrimSpace(answer)))
	_, err := db.conn.ExecContext(ctx, `INSERT INTO captcha_challenges(id,answer_hash,expires_at) VALUES(?,?,?)`, id, hex.EncodeToString(hash[:]), expiresAt.UTC().Unix())
	return err
}

// ConsumeCaptchaChallenge atomically deletes a challenge and accepts only its unexpired answer.
func (db *DB) ConsumeCaptchaChallenge(ctx context.Context, id, answer string, now time.Time) (bool, error) {
	if id == "" {
		return false, nil
	}
	answerHash := sha256.Sum256([]byte(strings.TrimSpace(answer)))
	provided := hex.EncodeToString(answerHash[:])
	valid := false
	err := db.Write(ctx, func(tx *instrumentedTx) error {
		var stored string
		var expires int64
		lookupErr := tx.QueryRowContext(ctx, `SELECT answer_hash,expires_at FROM captcha_challenges WHERE id=?`, id).Scan(&stored, &expires)
		if lookupErr != nil && lookupErr != sql.ErrNoRows {
			return lookupErr
		}
		if lookupErr == sql.ErrNoRows {
			stored = strings.Repeat("0", sha256.Size*2)
		}
		valid = subtle.ConstantTimeCompare([]byte(stored), []byte(provided)) == 1 && lookupErr == nil && expires > now.UTC().Unix()
		_, deleteErr := tx.ExecContext(ctx, `DELETE FROM captcha_challenges WHERE id=?`, id)
		return deleteErr
	})
	return valid, err
}

// CleanupExpiredCaptchaChallenges removes one-use challenges that have expired.
func (db *DB) CleanupExpiredCaptchaChallenges(ctx context.Context, now time.Time) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result, err := db.conn.ExecContext(ctx, `DELETE FROM captcha_challenges WHERE expires_at <= ?`, now.UTC().Unix())
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func nullableBytes(value []byte) any {
	if len(value) == 0 {
		return nil
	}
	return value
}

// Transaction runs database-only work with per-statement metrics and a bounded lifetime.
func (db *DB) Transaction(ctx context.Context, timeout time.Duration, fn func(*instrumentedTx) error) error {
	return db.conn.Transaction(ctx, timeout, fn)
}

// RecordRateLimitHit records abuse-control events with the real client address.
func (db *DB) RecordRateLimitHit(class, actorIP string) error {
	return db.RecordAuditEvent("security", "rate_limit_hit", actorIP, "rate_limit", class, map[string]any{"class": class}, false)
}

// ConsumeRateLimit records a request in the persistent sliding-window store.
func (db *DB) ConsumeRateLimit(clientKey, class string, limit int, window time.Duration, now time.Time) (time.Duration, error) {
	return db.consumeWeightedRateLimit(clientKey, class, limit, window, now, true)
}

// CheckRateLimit reports whether the active sliding window has reached its limit without consuming a slot.
func (db *DB) CheckRateLimit(clientKey, class string, limit int, window time.Duration, now time.Time) (time.Duration, error) {
	return db.consumeWeightedRateLimit(clientKey, class, limit, window, now, false)
}

func (db *DB) loadRateLimitEvents() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return db.cleanupRateLimitCounters(ctx)
}

// ScheduledTaskState stores the persisted timing for a background task.
type ScheduledTaskState struct {
	Name       string
	Interval   time.Duration
	Schedule   string
	LastRun    time.Time
	LastStatus string
	LastError  string
	NextRun    time.Time
	RunCount   int
	FailCount  int
	Enabled    bool
}

// GetScheduledTask returns a persisted task state, if one exists.
func (db *DB) GetScheduledTask(name string) (ScheduledTaskState, bool, error) {
	var state ScheduledTaskState
	var lastRun, nextRun sql.NullInt64
	var lastStatus, lastError sql.NullString
	var enabled int
	var schedule string
	err := db.conn.QueryRow(`SELECT schedule, last_run, last_status, last_error, next_run, run_count, fail_count, enabled FROM scheduler_tasks WHERE id = ?`, name).Scan(&schedule, &lastRun, &lastStatus, &lastError, &nextRun, &state.RunCount, &state.FailCount, &enabled)
	if err == sql.ErrNoRows {
		return state, false, nil
	}
	if err != nil {
		return state, false, err
	}
	state.Interval = parsePersistedScheduleInterval(schedule)
	state.Name = name
	state.Schedule = schedule
	if lastRun.Valid {
		state.LastRun = time.Unix(lastRun.Int64, 0)
	}
	state.LastStatus = lastStatus.String
	state.LastError = lastError.String
	if nextRun.Valid {
		state.NextRun = time.Unix(nextRun.Int64, 0)
	}
	state.Enabled = enabled != 0
	return state, true, nil
}

// RecoverInterruptedScheduledTasks marks only abandoned runs as interrupted without counting a failure.
func (db *DB) RecoverInterruptedScheduledTasks(now time.Time, owner string, leaseFor func(string) time.Duration, cliAlive func(int) bool) (map[string]time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	interrupted := make(map[string]time.Time)
	err := db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,next_run,locked_by,locked_at,last_status FROM scheduler_tasks
			WHERE last_status IN ('running','interrupted') OR (last_status IS NOT NULL AND last_status NOT IN ('success','failed','running','skipped','interrupted'))
			ORDER BY id`)
		if err != nil {
			return err
		}
		type staleRun struct {
			name     string
			nextRun  sql.NullInt64
			lockedBy sql.NullString
			lockedAt sql.NullInt64
			status   string
		}
		var candidates []staleRun
		for rows.Next() {
			var run staleRun
			if err := rows.Scan(&run.name, &run.nextRun, &run.lockedBy, &run.lockedAt, &run.status); err != nil {
				_ = rows.Close()
				return err
			}
			candidates = append(candidates, run)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, run := range candidates {
			holder := run.lockedBy.String
			stale := !run.lockedBy.Valid
			if holder == owner && owner != "" {
				stale = true
			} else if run.lockedBy.Valid {
				lease := 10 * time.Minute
				if leaseFor != nil {
					if configured := leaseFor(run.name); configured > 0 {
						lease = configured
					}
				}
				stale = !run.lockedAt.Valid || run.lockedAt.Int64 < now.Add(-lease).Unix()
				if strings.HasPrefix(holder, "cli:") && cliAlive != nil {
					pid, err := strconv.Atoi(strings.TrimPrefix(holder, "cli:"))
					if err == nil && pid > 0 && !cliAlive(pid) {
						stale = true
					}
				}
				if strings.HasPrefix(holder, "node:") && cliAlive != nil {
					ownerHost := schedulerNodeHost(owner)
					holderHost := schedulerNodeHost(holder)
					if ownerHost != "" && holderHost == ownerHost {
						pid, err := strconv.Atoi(holder[strings.LastIndex(holder, ":")+1:])
						if err == nil && pid > 0 && !cliAlive(pid) {
							stale = true
						}
					}
				}
			}
			if !stale {
				continue
			}
			scheduled := now
			if run.nextRun.Valid {
				scheduled = time.Unix(run.nextRun.Int64, 0)
			}
			result, err := tx.ExecContext(ctx, `UPDATE scheduler_tasks SET last_status='interrupted',next_run=COALESCE(next_run,?),locked_by=NULL,locked_at=NULL WHERE id=? AND last_status=? AND ((locked_by IS NULL AND ? = '') OR locked_by=?)`, now.Unix(), run.name, run.status, holder, holder)
			if err != nil {
				return err
			}
			updated, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if updated == 0 {
				continue
			}
			if run.status == "running" {
				if err := interruptScheduledHistoryTx(ctx, tx, run.name, now); err != nil {
					return err
				}
			}
			interrupted[run.name] = scheduled
		}
		return nil
	})
	return interrupted, err
}

func schedulerNodeHost(owner string) string {
	if !strings.HasPrefix(owner, "node:") {
		return ""
	}
	separator := strings.LastIndex(owner, ":")
	if separator <= len("node:") || separator == len(owner)-1 {
		return ""
	}
	if _, err := strconv.Atoi(owner[separator+1:]); err != nil {
		return ""
	}
	return owner[len("node:"):separator]
}

func interruptScheduledHistoryTx(ctx context.Context, tx *instrumentedTx, name string, at time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE scheduler_history SET status='interrupted',finished_at=?,duration_ms=MAX(0,?-started_at) WHERE id=(SELECT id FROM scheduler_history WHERE task_id=? AND status='running' AND finished_at IS NULL ORDER BY started_at DESC,id DESC LIMIT 1)`, at.Unix(), at.Unix(), name)
	return err
}

func (db *DB) insertScheduledHistory(ctx context.Context, tx *instrumentedTx, taskID string, startedAt time.Time, finishedAt *time.Time, status string, message string, durationMS int64) error {
	var errorValue = nullableString(message)
	if message == "" && db.schedulerHistoryErrorRequired {
		errorValue = ""
	}
	if db.schedulerHistoryTextID && db.schedulerHistoryHasName {
		id, err := NewAPITokenID()
		if err != nil {
			return fmt.Errorf("generate scheduler history ID: %w", err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO scheduler_history(id,name,task_id,started_at,finished_at,status,error,duration_ms) VALUES(?,?,?,?,?,?,?,?)`, id, taskID, taskID, startedAt.Unix(), nullableTimeUnix(finishedAt), status, errorValue, durationMS)
		return err
	}
	if db.schedulerHistoryTextID {
		id, err := NewAPITokenID()
		if err != nil {
			return fmt.Errorf("generate scheduler history ID: %w", err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO scheduler_history(id,task_id,started_at,finished_at,status,error,duration_ms) VALUES(?,?,?,?,?,?,?)`, id, taskID, startedAt.Unix(), nullableTimeUnix(finishedAt), status, errorValue, durationMS)
		return err
	}
	if db.schedulerHistoryHasName {
		_, err := tx.ExecContext(ctx, `INSERT INTO scheduler_history(name,task_id,started_at,finished_at,status,error,duration_ms) VALUES(?,?,?,?,?,?,?)`, taskID, taskID, startedAt.Unix(), nullableTimeUnix(finishedAt), status, errorValue, durationMS)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO scheduler_history(task_id,started_at,finished_at,status,error,duration_ms) VALUES(?,?,?,?,?,?)`, taskID, startedAt.Unix(), nullableTimeUnix(finishedAt), status, errorValue, durationMS)
	return err
}

func nullableTimeUnix(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.Unix()
}

// ConsecutiveScheduledTaskFailures returns the bounded retry streak from persisted run history.
func (db *DB) ConsecutiveScheduledTaskFailures(name string, max int) (int, error) {
	if max < 1 {
		return 0, nil
	}
	rows, err := db.conn.Query(`SELECT status FROM scheduler_history WHERE task_id=? ORDER BY started_at DESC,id DESC LIMIT ?`, name, max+1)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	count := 0
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			return count, err
		}
		if status == "success" {
			break
		}
		if status == "failed" {
			count++
			if count == max {
				break
			}
		}
	}
	return count, rows.Err()
}

// ListScheduledTasks returns persisted task rows in stable ID order.
func (db *DB) ListScheduledTasks() ([]ScheduledTaskState, error) {
	rows, err := db.conn.Query(`SELECT id,schedule,last_run,last_status,last_error,next_run,run_count,fail_count,enabled FROM scheduler_tasks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var tasks []ScheduledTaskState
	for rows.Next() {
		var state ScheduledTaskState
		var lastRun, nextRun sql.NullInt64
		var status, message sql.NullString
		var enabled int
		if err := rows.Scan(&state.Name, &state.Schedule, &lastRun, &status, &message, &nextRun, &state.RunCount, &state.FailCount, &enabled); err != nil {
			return nil, err
		}
		state.Interval = parsePersistedScheduleInterval(state.Schedule)
		state.LastStatus, state.LastError, state.Enabled = status.String, message.String, enabled != 0
		if lastRun.Valid {
			state.LastRun = time.Unix(lastRun.Int64, 0)
		}
		if nextRun.Valid {
			state.NextRun = time.Unix(nextRun.Int64, 0)
		}
		tasks = append(tasks, state)
	}
	return tasks, rows.Err()
}

type ScheduledTaskRun struct {
	StartedAt  time.Time
	FinishedAt time.Time
	Status     string
	Error      string
	Duration   time.Duration
}

// ListScheduledTaskHistory returns recent executions newest first.
func (db *DB) ListScheduledTaskHistory(name string, limit int) ([]ScheduledTaskRun, error) {
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	rows, err := db.conn.Query(`SELECT started_at,finished_at,status,error,duration_ms FROM scheduler_history WHERE task_id=? ORDER BY started_at DESC,id DESC LIMIT ?`, name, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var history []ScheduledTaskRun
	for rows.Next() {
		var run ScheduledTaskRun
		var started int64
		var finished sql.NullInt64
		var message sql.NullString
		var duration sql.NullInt64
		if err := rows.Scan(&started, &finished, &run.Status, &message, &duration); err != nil {
			return nil, err
		}
		run.StartedAt = time.Unix(started, 0)
		if finished.Valid {
			run.FinishedAt = time.Unix(finished.Int64, 0)
		}
		run.Error = message.String
		if duration.Valid {
			run.Duration = time.Duration(duration.Int64) * time.Millisecond
		}
		history = append(history, run)
	}
	return history, rows.Err()
}

func parsePersistedScheduleInterval(schedule string) time.Duration {
	if strings.HasPrefix(schedule, "@every ") {
		if duration, err := time.ParseDuration(strings.TrimPrefix(schedule, "@every ")); err == nil {
			return duration
		}
	}
	return time.Duration(0)
}

// SaveScheduledTask persists a task's next scheduled run.
func (db *DB) SaveScheduledTask(name string, interval time.Duration, nextRun time.Time, enabled bool) error {
	return db.SaveScheduledTaskWithSchedule(name, "@every "+interval.String(), nextRun, enabled)
}

func (db *DB) SaveScheduledTaskWithSchedule(name, schedule string, nextRun time.Time, enabled bool) error {
	return db.SaveScheduledTaskWithScheduleContext(context.Background(), name, schedule, nextRun, enabled)
}

// SaveScheduledTaskWithScheduleContext persists a schedule within a bounded caller context.
func (db *DB) SaveScheduledTaskWithScheduleContext(parent context.Context, name, schedule string, nextRun time.Time, enabled bool) error {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	enabledValue := 0
	if enabled {
		enabledValue = 1
	}
	_, err := db.conn.ExecContext(ctx, `INSERT INTO scheduler_tasks(id, name, schedule, next_run, enabled) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, schedule=excluded.schedule, next_run=excluded.next_run, enabled=excluded.enabled`, name, name, schedule, nextRun.Unix(), enabledValue)
	return err
}

// BeginScheduledTaskRun atomically leases a task and persists its running state.
func (db *DB) BeginScheduledTaskRun(name, owner string, started time.Time, lease time.Duration) (bool, error) {
	return db.BeginScheduledTaskRunContext(context.Background(), name, owner, started, lease)
}

// BeginScheduledTaskRunContext atomically leases a task under the caller's deadline.
func (db *DB) BeginScheduledTaskRunContext(parent context.Context, name, owner string, started time.Time, lease time.Duration) (bool, error) {
	if strings.TrimSpace(owner) == "" {
		return false, fmt.Errorf("scheduled task lock owner is required")
	}
	if lease < 10*time.Minute {
		lease = 10 * time.Minute
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	acquired := false
	err := db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		var previousStatus sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT last_status FROM scheduler_tasks WHERE id=?`, name).Scan(&previousStatus); err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("scheduled task %q is not persisted", name)
			}
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE scheduler_tasks SET locked_by=?,locked_at=? WHERE id=? AND (locked_by IS NULL OR locked_at < ? - ?)`, owner, started.Unix(), name, started.Unix(), int64(lease/time.Second))
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if updated != 1 {
			return nil
		}
		if previousStatus.Valid && previousStatus.String == "running" {
			if err := interruptScheduledHistoryTx(ctx, tx, name, started); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE scheduler_tasks SET last_run=?,last_status='running' WHERE id=? AND locked_by=?`, started.Unix(), name, owner); err != nil {
			return err
		}
		if err := db.insertScheduledHistory(ctx, tx, name, started, nil, "running", "", 0); err != nil {
			return err
		}
		acquired = true
		return nil
	})
	return acquired, err
}

// RecordScheduledTaskRun stores a bounded execution history record.
func (db *DB) RecordScheduledTaskRun(name string, started, finished time.Time, runErr error) error {
	return db.RecordScheduledTaskRunContext(context.Background(), name, started, finished, runErr)
}

// RecordScheduledTaskRunContext stores a bounded execution history record under the caller's context.
func (db *DB) RecordScheduledTaskRunContext(parent context.Context, name string, started, finished time.Time, runErr error) error {
	if parent == nil {
		parent = context.Background()
	}
	status, message := "success", ""
	if runErr != nil {
		status, message = "failed", runErr.Error()
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	duration := finished.Sub(started).Milliseconds()
	wasRecorded := false
	if err := db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		var lockHolder, lastStatus sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT locked_by,last_status FROM scheduler_tasks WHERE id=?`, name).Scan(&lockHolder, &lastStatus); err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("scheduled task %q is not persisted", name)
			}
			return err
		}
		if lockHolder.Valid || lastStatus.String == "running" || lastStatus.String == "interrupted" {
			return nil
		}
		result, err := tx.ExecContext(ctx, `UPDATE scheduler_history SET finished_at=?,status=?,error=?,duration_ms=? WHERE id=(SELECT id FROM scheduler_history WHERE task_id=? AND status='running' AND finished_at IS NULL ORDER BY started_at DESC,id DESC LIMIT 1)`, finished.Unix(), status, nullableString(message), duration, name)
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if updated == 0 {
			if err := db.insertScheduledHistory(ctx, tx, name, started, &finished, status, message, duration); err != nil {
				return err
			}
		}
		succeeded, failed := 1, 0
		if runErr != nil {
			succeeded, failed = 0, 1
		}
		result, err = tx.ExecContext(ctx, `UPDATE scheduler_tasks SET last_run=?,last_status=?,last_error=?,run_count=run_count+?,fail_count=fail_count+? WHERE id=?`, finished.Unix(), status, nullableString(message), succeeded, failed, name)
		if err != nil {
			return err
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return err
		}
		if updated == 0 {
			return fmt.Errorf("scheduled task %q is not persisted", name)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM scheduler_history WHERE id IN (SELECT id FROM (SELECT id,ROW_NUMBER() OVER (PARTITION BY task_id ORDER BY started_at DESC,id DESC) AS run_rank FROM scheduler_history) WHERE run_rank>100)`)
		wasRecorded = true
		if err != nil {
			return err
		}
		if runErr != nil {
			return stageAuditOutbox(ctx, tx, scheduledTaskAuditEvent(name, status, duration, runErr))
		}
		return nil
	}); err != nil {
		return err
	}
	if !wasRecorded || runErr == nil {
		return nil
	}
	return db.FlushAuditOutbox(ctx)
}

// CompleteScheduledTaskRun closes an open run and releases its lock only for its owner.
func (db *DB) CompleteScheduledTaskRun(name, owner string, started, finished time.Time, runErr error) error {
	status, message := "success", ""
	if runErr != nil {
		status, message = "failed", runErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	completed := false
	if err := db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		result, err := tx.ExecContext(ctx, `UPDATE scheduler_tasks SET last_run=?,last_status=?,last_error=?,run_count=run_count+?,fail_count=fail_count+?,locked_by=NULL,locked_at=NULL WHERE id=? AND locked_by=? AND last_status='running'`, finished.Unix(), status, nullableString(message), succeededRun(runErr), failedRun(runErr), name, owner)
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		if err != nil || updated == 0 {
			return err
		}
		result, err = tx.ExecContext(ctx, `UPDATE scheduler_history SET finished_at=?,status=?,error=?,duration_ms=? WHERE id=(SELECT id FROM scheduler_history WHERE task_id=? AND started_at=? AND status='running' AND finished_at IS NULL ORDER BY id DESC LIMIT 1)`, finished.Unix(), status, nullableString(message), finished.Sub(started).Milliseconds(), name, started.Unix())
		if err != nil {
			return err
		}
		updated, err = result.RowsAffected()
		if err != nil {
			return err
		}
		if updated == 0 {
			return fmt.Errorf("scheduled task %q has no open history row", name)
		}
		completed = true
		_, err = tx.ExecContext(ctx, `DELETE FROM scheduler_history WHERE id IN (SELECT id FROM (SELECT id,ROW_NUMBER() OVER (PARTITION BY task_id ORDER BY started_at DESC,id DESC) AS run_rank FROM scheduler_history) WHERE run_rank>100)`)
		if err != nil {
			return err
		}
		if runErr != nil {
			return stageAuditOutbox(ctx, tx, scheduledTaskAuditEvent(name, status, finished.Sub(started).Milliseconds(), runErr))
		}
		return nil
	}); err != nil {
		return err
	}
	if !completed || runErr == nil {
		return nil
	}
	return db.FlushAuditOutbox(ctx)
}

func scheduledTaskAuditEvent(name, status string, durationMS int64, runErr error) logging.AuditEvent {
	action := "scheduler.task_succeeded"
	if runErr != nil {
		action = "scheduler.task_failed"
	}
	return logging.AuditEvent{
		Event: action, Category: "scheduler", ActorType: "system", TargetType: "task", TargetID: name,
		Details: map[string]any{"status": status, "duration_ms": durationMS}, Success: runErr == nil,
	}
}

func succeededRun(runErr error) int {
	if runErr == nil {
		return 1
	}
	return 0
}

func failedRun(runErr error) int {
	if runErr != nil {
		return 1
	}
	return 0
}

// InterruptScheduledTaskRuns releases owned runs that outlast graceful shutdown.
func (db *DB) InterruptScheduledTaskRuns(owner string, names []string, at time.Time) error {
	if owner == "" {
		return fmt.Errorf("scheduled task lock owner is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		for _, name := range names {
			result, err := tx.ExecContext(ctx, `UPDATE scheduler_tasks SET last_status='interrupted',locked_by=NULL,locked_at=NULL WHERE id=? AND last_status='running' AND locked_by=?`, name, owner)
			if err != nil {
				return err
			}
			updated, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if updated == 0 {
				continue
			}
			if err := interruptScheduledHistoryTx(ctx, tx, name, at); err != nil {
				return err
			}
		}
		return nil
	})
}
