package database

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

var (
	mysqlPragmaTableInfo  = regexp.MustCompile(`(?i)^\s*PRAGMA\s+table_info\(["']?([A-Za-z_][A-Za-z0-9_]*)["']?\)\s*$`)
	mysqlAutoIncrement    = regexp.MustCompile(`(?i)INTEGER\s+PRIMARY\s+KEY\s+AUTOINCREMENT`)
	mysqlDateTimeType     = regexp.MustCompile(`(?i)(\s|,)TIMESTAMP(\s*(?:\(\s*\d+\s*\))?\s*(?:NOT\s+NULL|NULL|DEFAULT\b|,|\)|$))`)
	mysqlTextTimestamp    = regexp.MustCompile(`(?i)\b(created_at|updated_at)\s+TEXT(\s+NOT\s+NULL)?\s+DEFAULT\s+CURRENT_TIMESTAMP`)
	mysqlIndexedText      = regexp.MustCompile(`(?i)\b(key|identity_key|ip|id|task_id|filename|name|owner_id|token_hash|token_prefix|tracking_id|category|actor_ip|target_type|target_id|status|created_at|state|city)\s+TEXT\b`)
	mysqlKeyDeclaration   = regexp.MustCompile(`(?i)(^|[,(])(\s*)key(\s+)(TEXT|VARCHAR|INTEGER|BIGINT)\b`)
	mysqlKeyListEntry     = regexp.MustCompile(`(?i)([,(])(\s*)key(\s*)([,)=])`)
	mysqlKeyComparison    = regexp.MustCompile(`(?i)\bkey(\s*=)`)
	mysqlIntegerType      = regexp.MustCompile(`(?i)\bINTEGER\b`)
	mysqlBlobType         = regexp.MustCompile(`(?i)\bBLOB\b`)
	mysqlEpochNow         = regexp.MustCompile(`(?i)strftime\('%s',\s*'now'\)`)
	mysqlEpochNowTight    = regexp.MustCompile(`(?i)strftime\('%s','now'\)`)
	mysqlZipFormat        = regexp.MustCompile(`(?i)printf\('%05d',\s*([A-Za-z_][A-Za-z0-9_.]*)\)`)
	mysqlScalarMax        = regexp.MustCompile(`(?i)MAX\(\s*([A-Za-z_][A-Za-z0-9_.]*|[0-9]+)\s*,\s*(\?)\s*\)`)
	mysqlDurationMax      = regexp.MustCompile(`(?i)MAX\(0,\s*\?-started_at\)`)
	mysqlQuotedIdentifier = regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_]*)"`)
	mysqlConflictNothing  = regexp.MustCompile(`(?is)^(INSERT\s+INTO\s+.+?)\s+ON\s+CONFLICT\s*\([^)]*\)\s+DO\s+NOTHING\s*;?\s*$`)
	mysqlConflictUpdate   = regexp.MustCompile(`(?i)\s+ON\s+CONFLICT\s*\([^)]*\)\s+DO\s+UPDATE\s+SET\s+`)
	mysqlExcludedColumn   = regexp.MustCompile(`(?i)excluded\.([A-Za-z_][A-Za-z0-9_]*)`)
	mysqlPrimaryPartial   = regexp.MustCompile(`(?i)CREATE\s+UNIQUE\s+INDEX\s+IF\s+NOT\s+EXISTS\s+idx_api_tokens_primary\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(owner_id\)\s+WHERE\s+kind\s*=\s*'primary'\s+AND\s+revoked_at\s+IS\s+NULL`)
	mysqlLinkedPartial    = regexp.MustCompile(`(?i)CREATE\s+UNIQUE\s+INDEX\s+IF\s+NOT\s+EXISTS\s+idx_api_tokens_linked_name\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(owner_id,\s*name\)\s+WHERE\s+kind\s*=\s*'linked'`)
	mysqlActivePartial    = regexp.MustCompile(`(?i)(CREATE\s+INDEX\s+IF\s+NOT\s+EXISTS\s+idx_api_tokens_active\s+ON\s+[A-Za-z_][A-Za-z0-9_]*\s*\(revoked_at\))\s+WHERE\s+revoked_at\s+IS\s+NULL`)
	mysqlLatitudeIndex    = regexp.MustCompile(`(?i)CREATE\s+INDEX\s+IF\s+NOT\s+EXISTS\s+idx_zipcodes_latitude_numeric\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(CAST\(latitude\s+AS\s+REAL\)\)`)
	mysqlLongitudeIndex   = regexp.MustCompile(`(?i)CREATE\s+INDEX\s+IF\s+NOT\s+EXISTS\s+idx_zipcodes_longitude_numeric\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(CAST\(longitude\s+AS\s+REAL\)\)`)
)

func rewriteMySQLSQL(query string) string {
	if match := mysqlPragmaTableInfo.FindStringSubmatch(query); len(match) == 2 {
		table := databaseObjectName(match[1], true)
		query = `SELECT ordinal_position - 1, column_name, data_type, CASE WHEN is_nullable = 'NO' THEN 1 ELSE 0 END, column_default, CASE WHEN column_key = 'PRI' THEN 1 ELSE 0 END FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = '` + table + `' AND extra NOT LIKE '%GENERATED%' ORDER BY ordinal_position`
	}
	query = mysqlAutoIncrement.ReplaceAllString(query, "BIGINT PRIMARY KEY AUTO_INCREMENT")
	query = mysqlDateTimeType.ReplaceAllString(query, "${1}DATETIME${2}")
	query = mysqlTextTimestamp.ReplaceAllString(query, "$1 DATETIME$2 DEFAULT CURRENT_TIMESTAMP")
	query = mysqlIndexedText.ReplaceAllString(query, "$1 VARCHAR(255)")
	query = mysqlKeyDeclaration.ReplaceAllString(query, "$1$2`key`$3$4")
	query = mysqlKeyListEntry.ReplaceAllString(query, "$1$2`key`$3$4")
	query = mysqlKeyComparison.ReplaceAllString(query, "`key`$1")
	query = mysqlIntegerType.ReplaceAllString(query, "BIGINT")
	query = mysqlBlobType.ReplaceAllString(query, "LONGBLOB")
	query = mysqlEpochNow.ReplaceAllString(query, "UNIX_TIMESTAMP()")
	query = mysqlEpochNowTight.ReplaceAllString(query, "UNIX_TIMESTAMP()")
	query = mysqlZipFormat.ReplaceAllString(query, "LPAD(CAST($1 AS CHAR), 5, '0')")
	query = mysqlScalarMax.ReplaceAllString(query, "GREATEST($1, $2)")
	query = mysqlDurationMax.ReplaceAllString(query, "GREATEST(0, ?-started_at)")
	query = regexp.MustCompile(`(?i)INSERT\s+OR\s+IGNORE\s+INTO`).ReplaceAllString(query, "INSERT IGNORE INTO")
	if match := mysqlConflictNothing.FindStringSubmatch(query); len(match) == 2 {
		query = regexp.MustCompile(`(?i)^INSERT\s+INTO`).ReplaceAllString(match[1], "INSERT IGNORE INTO")
	} else if mysqlConflictUpdate.MatchString(query) {
		query = mysqlConflictUpdate.ReplaceAllString(query, " ON DUPLICATE KEY UPDATE ")
		query = mysqlExcludedColumn.ReplaceAllString(query, "VALUES($1)")
	}
	query = mysqlPrimaryPartial.ReplaceAllString(query, "CREATE UNIQUE INDEX idx_api_tokens_primary ON $1 (primary_owner_id)")
	query = mysqlLinkedPartial.ReplaceAllString(query, "CREATE UNIQUE INDEX idx_api_tokens_linked_name ON $1 (linked_owner_id, linked_name)")
	query = mysqlActivePartial.ReplaceAllString(query, "$1")
	query = mysqlLatitudeIndex.ReplaceAllString(query, "CREATE INDEX idx_zipcodes_latitude_numeric ON $1(latitude_numeric)")
	query = mysqlLongitudeIndex.ReplaceAllString(query, "CREATE INDEX idx_zipcodes_longitude_numeric ON $1(longitude_numeric)")
	query = regexp.MustCompile(`(?i)\bAS\s+REAL\b`).ReplaceAllString(query, "AS DECIMAL(20,8)")
	query = regexp.MustCompile(`(?i)CREATE\s+(UNIQUE\s+)?INDEX\s+IF\s+NOT\s+EXISTS`).ReplaceAllString(query, "CREATE ${1}INDEX")
	query = mysqlQuotedIdentifier.ReplaceAllString(query, "`$1`")
	return query
}

func mysqlDuplicateColumn(err error) bool {
	var driverErr *mysqldriver.MySQLError
	return errors.As(err, &driverErr) && driverErr.Number == 1060
}

func mysqlDuplicateIndex(err error) bool {
	var driverErr *mysqldriver.MySQLError
	return errors.As(err, &driverErr) && driverErr.Number == 1061
}

func mysqlDSNFromURL(value string, configuredTLS ...RemoteTLSOptions) (string, *url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "mysql" && parsed.Scheme != "mariadb") || parsed.Hostname() == "" || parsed.User == nil || parsed.Path == "" || parsed.Path == "/" {
		return "", nil, fmt.Errorf("MySQL database URL must use mysql:// or mariadb:// and include a user, host, and database")
	}
	config := mysqldriver.NewConfig()
	config.User = parsed.User.Username()
	config.Passwd, _ = parsed.User.Password()
	config.Net = "tcp"
	port := parsed.Port()
	if port == "" {
		port = "3306"
	}
	config.Addr = net.JoinHostPort(parsed.Hostname(), port)
	config.DBName = parsed.Path[1:]
	config.Params = make(map[string]string)
	query := parsed.Query()
	if password := query.Get("password"); password != "" {
		config.Passwd = password
		query.Del("password")
	}
	if password := query.Get("pwd"); password != "" {
		config.Passwd = password
		query.Del("pwd")
	}
	if tlsMode, found := mysqlURLTLSMode(query); found {
		if tlsMode == "" {
			return "", nil, fmt.Errorf("unsupported MySQL TLS mode")
		}
		config.TLSConfig = tlsMode
	}
	if len(configuredTLS) > 0 {
		options := configuredTLS[0]
		mode := strings.ToLower(strings.TrimSpace(options.Mode))
		if mode != "" && mode != "disable" && mode != "prefer" && mode != "require" && mode != "verify-ca" && mode != "verify-full" {
			return "", nil, fmt.Errorf("unsupported database TLS mode %q", options.Mode)
		}
		if mode == "disable" && (options.CAFile != "" || options.CertFile != "" || options.KeyFile != "") {
			return "", nil, fmt.Errorf("database TLS files cannot be used when db.sslmode is disable")
		}
		if mode != "" || options.CAFile != "" || options.CertFile != "" || options.KeyFile != "" {
			if mode == "disable" {
				config.TLS = nil
				config.TLSConfig = "false"
			} else {
				tlsConfig, err := options.tlsConfig()
				if err != nil {
					return "", nil, err
				}
				if tlsConfig == nil && (mode == "require" || mode == "prefer") {
					tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} // #nosec G402 -- db.sslmode explicitly requests encryption without certificate verification.
				}
				config.AllowFallbackToPlaintext = mode == "prefer"
				config.TLS = nil
				config.TLSConfig = registerMySQLTLSConfig(options, tlsConfig)
			}
		}
	}
	for key, values := range query {
		if len(values) == 0 {
			continue
		}
		value := values[len(values)-1]
		switch key {
		case "timeout", "connect_timeout":
			if duration, parseErr := mysqlURLDuration(value); parseErr == nil {
				config.Timeout = duration
			} else {
				return "", nil, fmt.Errorf("invalid MySQL connection timeout")
			}
		case "readTimeout":
			if duration, parseErr := mysqlURLDuration(value); parseErr == nil {
				config.ReadTimeout = duration
			} else {
				return "", nil, fmt.Errorf("invalid MySQL read timeout")
			}
		case "writeTimeout":
			if duration, parseErr := mysqlURLDuration(value); parseErr == nil {
				config.WriteTimeout = duration
			} else {
				return "", nil, fmt.Errorf("invalid MySQL write timeout")
			}
		case "ssl", "tls", "sslmode":
			continue
		default:
			config.Params[key] = value
		}
	}
	return config.FormatDSN(), parsed, nil
}

func registerMySQLTLSConfig(options RemoteTLSOptions, tlsConfig *tls.Config) string {
	fingerprint := sha256.Sum256([]byte(strings.Join([]string{options.Mode, options.CAFile, options.CertFile, options.KeyFile}, "\x00")))
	name := "zipcodes-" + hex.EncodeToString(fingerprint[:8])
	if err := mysqldriver.RegisterTLSConfig(name, tlsConfig); err != nil {
		return name
	}
	return name
}

func mysqlURLTLSMode(query url.Values) (string, bool) {
	if mode := query.Get("sslmode"); mode != "" {
		switch mode {
		case "disable":
			return "false", true
		case "prefer":
			return "preferred", true
		case "require":
			return "skip-verify", true
		case "verify-ca", "verify-full":
			return "true", true
		default:
			return "", true
		}
	}
	if mode := query.Get("tls"); mode != "" {
		return mode, true
	}
	if mode := query.Get("ssl"); mode != "" {
		switch mode {
		case "optional", "preferred":
			return "preferred", true
		case "required":
			return "skip-verify", true
		case "disabled":
			return "false", true
		default:
			return mode, true
		}
	}
	return "", false
}

func mysqlURLDuration(value string) (time.Duration, error) {
	if duration, err := time.ParseDuration(value); err == nil {
		return duration, nil
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil || seconds <= 0 {
		return 0, fmt.Errorf("invalid duration")
	}
	return time.Duration(seconds * float64(time.Second)), nil
}
