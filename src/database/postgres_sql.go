package database

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	postgresPragmaTableInfo = regexp.MustCompile(`(?i)^\s*PRAGMA\s+table_info\(([A-Za-z_][A-Za-z0-9_]*)\)\s*$`)
	postgresAutoIncrement   = regexp.MustCompile(`(?i)INTEGER\s+PRIMARY\s+KEY\s+AUTOINCREMENT`)
	postgresIntegerType     = regexp.MustCompile(`(?i)\bINTEGER\b`)
	postgresBlobType        = regexp.MustCompile(`(?i)\bBLOB\b`)
	postgresDateTimeType    = regexp.MustCompile(`(?i)\bDATETIME\b`)
	postgresEpochNow        = regexp.MustCompile(`(?i)strftime\('%s',\s*'now'\)`)
	postgresEpochNowTight   = regexp.MustCompile(`(?i)strftime\('%s','now'\)`)
	postgresZipFormat       = regexp.MustCompile(`(?i)printf\('%05d',\s*([A-Za-z_][A-Za-z0-9_.]*)\)`)
	postgresScalarMax       = regexp.MustCompile(`(?i)MAX\(\s*([A-Za-z_][A-Za-z0-9_.]*|[0-9]+)\s*,\s*(\$[0-9]+)\s*\)`)
)

func rewritePostgresSQL(query string) string {
	if match := postgresPragmaTableInfo.FindStringSubmatch(query); len(match) == 2 {
		table := databaseObjectName(match[1], true)
		query = `SELECT c.ordinal_position - 1, c.column_name, c.data_type, CASE WHEN c.is_nullable = 'NO' THEN 1 ELSE 0 END, c.column_default, CASE WHEN EXISTS (SELECT 1 FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON kcu.constraint_catalog = tc.constraint_catalog AND kcu.constraint_schema = tc.constraint_schema AND kcu.constraint_name = tc.constraint_name WHERE tc.constraint_type = 'PRIMARY KEY' AND tc.table_schema = c.table_schema AND tc.table_name = c.table_name AND kcu.column_name = c.column_name) THEN 1 ELSE 0 END FROM information_schema.columns c WHERE c.table_schema = current_schema() AND c.table_name = '` + table + `' ORDER BY c.ordinal_position`
	}
	query = postgresAutoIncrement.ReplaceAllString(query, "BIGSERIAL PRIMARY KEY")
	query = postgresIntegerType.ReplaceAllString(query, "BIGINT")
	query = postgresBlobType.ReplaceAllString(query, "BYTEA")
	query = postgresDateTimeType.ReplaceAllString(query, "TIMESTAMP")
	query = postgresEpochNow.ReplaceAllString(query, "CAST(EXTRACT(EPOCH FROM CURRENT_TIMESTAMP) AS BIGINT)")
	query = postgresEpochNowTight.ReplaceAllString(query, "CAST(EXTRACT(EPOCH FROM CURRENT_TIMESTAMP) AS BIGINT)")
	query = postgresZipFormat.ReplaceAllString(query, "LPAD(CAST(zip_code AS TEXT), 5, '0')")
	query = regexp.MustCompile(`(?i)INSERT\s+OR\s+IGNORE\s+INTO`).ReplaceAllString(query, "INSERT INTO")
	query = rewriteQuestionPlaceholders(query)
	query = postgresScalarMax.ReplaceAllString(query, "GREATEST($1, $2)")
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "INSERT INTO") && strings.Contains(strings.ToUpper(query), "VALUES") && !strings.Contains(strings.ToUpper(query), "ON CONFLICT") {
		query = strings.TrimSpace(query) + " ON CONFLICT DO NOTHING"
	}
	query = regexp.MustCompile(`(?i)MAX\(0,\s*\$([0-9]+)-started_at\)`).ReplaceAllString(query, `GREATEST(0, $1-started_at)`)
	return query
}

func rewriteQuestionPlaceholders(query string) string {
	var result strings.Builder
	result.Grow(len(query) + 8)
	position := 0
	quote := byte(0)
	lineComment, blockComment := false, false
	for index := 0; index < len(query); index++ {
		current := query[index]
		if lineComment {
			result.WriteByte(current)
			if current == '\n' {
				lineComment = false
			}
			continue
		}
		if blockComment {
			result.WriteByte(current)
			if current == '*' && index+1 < len(query) && query[index+1] == '/' {
				result.WriteByte('/')
				index++
				blockComment = false
			}
			continue
		}
		if quote != 0 {
			result.WriteByte(current)
			if current == quote {
				if index+1 < len(query) && query[index+1] == quote {
					result.WriteByte(query[index+1])
					index++
				} else {
					quote = 0
				}
			}
			continue
		}
		if current == '-' && index+1 < len(query) && query[index+1] == '-' {
			result.WriteString("--")
			index++
			lineComment = true
			continue
		}
		if current == '/' && index+1 < len(query) && query[index+1] == '*' {
			result.WriteString("/*")
			index++
			blockComment = true
			continue
		}
		if current == '\'' || current == '"' || current == '`' {
			quote = current
			result.WriteByte(current)
			continue
		}
		if current == '?' {
			position++
			result.WriteByte('$')
			result.WriteString(strconvItoa(position))
			continue
		}
		result.WriteByte(current)
	}
	return result.String()
}

func isPostgresDuplicateColumn(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42701"
}

func strconvItoa(value int) string {
	return strconv.Itoa(value)
}
