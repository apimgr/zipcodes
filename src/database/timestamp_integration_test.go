package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDatabaseTimestampCompatibility(t *testing.T) {
	tests := []struct {
		name       string
		urlEnv     string
		tokenEnv   string
		integer    string
		timestamp  string
		typeName   string
		open       func(*testing.T) (*sql.DB, error)
		place      func(int) string
		columnType func(context.Context, *sql.DB, string, string) (string, error)
	}{
		{
			name: "sqlite", integer: "INTEGER", timestamp: "TEXT", typeName: "TEXT",
			open: func(t *testing.T) (*sql.DB, error) {
				t.Helper()
				return sql.Open("sqlite", filepath.Join(t.TempDir(), "timestamps.db"))
			},
			place:      questionPlaceholders,
			columnType: sqliteColumnType,
		},
		{
			name: "libsql", urlEnv: "ZIPCODES_TEST_LIBSQL_URL", tokenEnv: "ZIPCODES_TEST_LIBSQL_TOKEN", integer: "INTEGER", timestamp: "TEXT", typeName: "TEXT",
			open: func(t *testing.T) (*sql.DB, error) {
				t.Helper()
				return openRemoteLibSQL(os.Getenv("ZIPCODES_TEST_LIBSQL_URL"), os.Getenv("ZIPCODES_TEST_LIBSQL_TOKEN"))
			},
			place:      questionPlaceholders,
			columnType: sqliteColumnType,
		},
		{
			name: "postgres", urlEnv: "ZIPCODES_TEST_POSTGRES_URL", integer: "BIGINT", timestamp: "TIMESTAMP", typeName: "timestamp without time zone",
			open: func(t *testing.T) (*sql.DB, error) {
				t.Helper()
				return openPostgres(os.Getenv("ZIPCODES_TEST_POSTGRES_URL"))
			},
			place:      numberedPlaceholders("$%d"),
			columnType: informationSchemaColumnType("SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2"),
		},
		{
			name: "mysql", urlEnv: "ZIPCODES_TEST_MYSQL_URL", integer: "BIGINT", timestamp: "DATETIME", typeName: "datetime",
			open: func(t *testing.T) (*sql.DB, error) {
				t.Helper()
				dsn, _, err := mysqlDSNFromURL(os.Getenv("ZIPCODES_TEST_MYSQL_URL"))
				if err != nil {
					return nil, err
				}
				return sql.Open("mysql", dsn)
			},
			place:      questionPlaceholders,
			columnType: informationSchemaColumnType("SELECT data_type FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?"),
		},
		{
			name: "mariadb", urlEnv: "ZIPCODES_TEST_MARIADB_URL", integer: "BIGINT", timestamp: "DATETIME", typeName: "datetime",
			open: func(t *testing.T) (*sql.DB, error) {
				t.Helper()
				dsn, _, err := mysqlDSNFromURL(os.Getenv("ZIPCODES_TEST_MARIADB_URL"))
				if err != nil {
					return nil, err
				}
				return sql.Open("mysql", dsn)
			},
			place:      questionPlaceholders,
			columnType: informationSchemaColumnType("SELECT data_type FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?"),
		},
		{
			name: "mssql", urlEnv: "ZIPCODES_TEST_MSSQL_URL", integer: "BIGINT", timestamp: "DATETIME2", typeName: "datetime2",
			open: func(t *testing.T) (*sql.DB, error) {
				t.Helper()
				connectionString, _, err := normalizeMSSQLConnectionString(os.Getenv("ZIPCODES_TEST_MSSQL_URL"))
				if err != nil {
					return nil, err
				}
				return openMSSQL(connectionString, RemoteTLSOptions{Mode: "disable"})
			},
			place:      numberedPlaceholders("@p%d"),
			columnType: informationSchemaColumnType("SELECT data_type FROM information_schema.columns WHERE table_name = @p1 AND column_name = @p2"),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.urlEnv != "" && strings.TrimSpace(os.Getenv(test.urlEnv)) == "" {
				t.Skipf("%s is not set", test.urlEnv)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			db, err := test.open(t)
			if err != nil {
				t.Fatalf("open database: %v", err)
			}
			defer func() {
				if err := db.Close(); err != nil {
					t.Errorf("close database: %v", err)
				}
			}()
			if err := waitForDatabase(ctx, db); err != nil {
				t.Fatalf("database did not become ready: %v", err)
			}

			table := fmt.Sprintf("zipcodes_timestamp_compat_%x", time.Now().UnixNano())
			create := fmt.Sprintf("CREATE TABLE %s (id %s PRIMARY KEY, epoch_seconds %s NOT NULL, utc_datetime %s NOT NULL)", table, test.integer, test.integer, test.timestamp)
			if _, err := db.ExecContext(ctx, create); err != nil {
				t.Fatalf("create compatibility table: %v", err)
			}
			defer func() {
				if _, err := db.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+table); err != nil {
					t.Errorf("drop compatibility table: %v", err)
				}
			}()

			for _, column := range []struct {
				name string
				want string
			}{{name: "epoch_seconds", want: strings.ToLower(test.integer)}, {name: "utc_datetime", want: strings.ToLower(test.typeName)}} {
				got, err := test.columnType(ctx, db, table, column.name)
				if err != nil {
					t.Fatalf("read %s schema type: %v", column.name, err)
				}
				if strings.ToLower(got) != column.want {
					t.Fatalf("%s schema type = %q, want %q", column.name, got, column.want)
				}
			}

			insert := fmt.Sprintf("INSERT INTO %s (id, epoch_seconds, utc_datetime) VALUES (%s, %s, %s)", table, test.place(1), test.place(2), test.place(3))
			selectRow := fmt.Sprintf("SELECT epoch_seconds, utc_datetime FROM %s WHERE id = %s", table, test.place(1))
			for index, boundary := range timestampBoundaryCases {
				wallTime := time.Unix(boundary.seconds, 0).UTC().Format("2006-01-02 15:04:05")
				if _, err := db.ExecContext(ctx, insert, index+1, boundary.seconds, wallTime); err != nil {
					t.Fatalf("insert Unix timestamp %d: %v", boundary.seconds, err)
				}
				var epoch int64
				var storedTime any
				if err := db.QueryRowContext(ctx, selectRow, index+1).Scan(&epoch, &storedTime); err != nil {
					t.Fatalf("read Unix timestamp %d: %v", boundary.seconds, err)
				}
				if epoch != boundary.seconds {
					t.Fatalf("stored Unix timestamp = %d, want %d", epoch, boundary.seconds)
				}
				if got := databaseWallTime(storedTime); got != wallTime {
					t.Fatalf("stored UTC date/time = %q, want %q", got, wallTime)
				}
			}
		})
	}
}

func TestDatabaseCompatibilityHarnessUsesPostgresTrustAuthentication(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "tests", "database_compatibility.sh"))
	if err != nil {
		t.Fatalf("read database compatibility harness: %v", err)
	}
	contents := string(script)
	if !strings.Contains(contents, "POSTGRES_HOST_AUTH_METHOD=trust") {
		t.Fatal("PostgreSQL compatibility service does not enable trust authentication")
	}
	if strings.Contains(contents, "POSTGRES_PASSWORD=") || !strings.Contains(contents, "postgres://zipcodes_compat@${service_ips[1]}:") {
		t.Fatal("PostgreSQL compatibility connection uses password authentication")
	}
}

var timestampBoundaryCases = []struct {
	seconds int64
}{
	{seconds: 2147483647},
	{seconds: 2147483648},
	{seconds: 2208988800},
	{seconds: 253402300799},
}

func waitForDatabase(ctx context.Context, db *sql.DB) error {
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := db.PingContext(pingCtx)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func sqliteColumnType(ctx context.Context, db *sql.DB, table, column string) (result string, resultErr error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && resultErr == nil {
			resultErr = closeErr
		}
	}()
	for rows.Next() {
		var cid, notNull, primary int
		var name, dataType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primary); err != nil {
			return "", err
		}
		if name == column {
			return dataType, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("column %s was not found", column)
}

func informationSchemaColumnType(query string) func(context.Context, *sql.DB, string, string) (string, error) {
	return func(ctx context.Context, db *sql.DB, table, column string) (string, error) {
		var dataType string
		if err := db.QueryRowContext(ctx, query, table, column).Scan(&dataType); err != nil {
			return "", err
		}
		return dataType, nil
	}
}

func questionPlaceholders(_ int) string {
	return "?"
}

func numberedPlaceholders(format string) func(int) string {
	return func(index int) string {
		return fmt.Sprintf(format, index)
	}
}

func databaseWallTime(value any) string {
	switch timestamp := value.(type) {
	case time.Time:
		return timestamp.Format("2006-01-02 15:04:05")
	case []byte:
		return normalizeDatabaseDateTime(string(timestamp))
	case string:
		return normalizeDatabaseDateTime(timestamp)
	default:
		return fmt.Sprint(value)
	}
}

func normalizeDatabaseDateTime(value string) string {
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04:05.999999999", time.RFC3339Nano} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.Format("2006-01-02 15:04:05")
		}
	}
	return value
}
