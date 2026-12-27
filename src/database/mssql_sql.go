package database

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

func normalizeMSSQLConnectionString(value string) (string, *url.URL, error) {
	value = strings.TrimSpace(value)
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err != nil || (parsed.Scheme != "sqlserver" && parsed.Scheme != "mssql") || parsed.Hostname() == "" {
			return "", nil, errors.New("SQL Server database URL must use sqlserver:// or mssql:// and include a host")
		}
		if parsed.Scheme == "mssql" {
			parsed.Scheme = "sqlserver"
		}
		return parsed.String(), parsed, nil
	}
	properties := make(map[string]string)
	for _, part := range strings.Split(value, ";") {
		key, item, found := strings.Cut(strings.TrimSpace(part), "=")
		if found {
			properties[strings.ToLower(strings.TrimSpace(key))] = strings.Trim(strings.TrimSpace(item), "{}")
		}
	}
	if properties["server"] == "" && properties["data source"] == "" && properties["address"] == "" && properties["addr"] == "" {
		return "", nil, errors.New("SQL Server connection string must include Server or Data Source")
	}
	return value, nil, nil
}

var (
	mssqlPragmaTableInfo = regexp.MustCompile(`(?i)^\s*PRAGMA\s+table_info\(["']?([A-Za-z_][A-Za-z0-9_]*)["']?\)\s*$`)
	mssqlAutoIncrement   = regexp.MustCompile(`(?i)INTEGER\s+PRIMARY\s+KEY\s+AUTOINCREMENT`)
	mssqlIntegerType     = regexp.MustCompile(`(?i)\bINTEGER\b`)
	mssqlBlobType        = regexp.MustCompile(`(?i)\bBLOB\b`)
	mssqlDateTimeType    = regexp.MustCompile(`(?i)\bDATETIME\b`)
	mssqlTimestampType   = regexp.MustCompile(`(?i)\bTIMESTAMP\b`)
	mssqlBooleanType     = regexp.MustCompile(`(?i)\bBOOLEAN\b`)
	mssqlIndexedText     = regexp.MustCompile(`(?i)\b(key|identity_key|ip|id|task_id|filename|name|owner_id|token_hash|token_prefix|tracking_id|category|actor_ip|target_type|target_id|status|created_at|state|city)\s+TEXT\b`)
	mssqlTextType        = regexp.MustCompile(`(?i)\bTEXT\b`)
	mssqlFalse           = regexp.MustCompile(`(?i)(DEFAULT\s+)FALSE\b`)
	mssqlTrue            = regexp.MustCompile(`(?i)(DEFAULT\s+)TRUE\b`)
	mssqlConflictNothing = regexp.MustCompile(`(?is)^\s*INSERT\s+INTO\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(([^)]*)\)\s*VALUES\s*\(([^)]*)\)\s+ON\s+CONFLICT\s*\(([^)]*)\)\s+DO\s+NOTHING\s*;?\s*$`)
	mssqlConflictUpdate  = regexp.MustCompile(`(?is)^\s*INSERT\s+INTO\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(([^)]*)\)\s*VALUES\s*\(([^)]*)\)\s+ON\s+CONFLICT\s*\(([^)]*)\)\s+DO\s+UPDATE\s+SET\s+(.+?)\s*;?\s*$`)
	mssqlIndexIfMissing  = regexp.MustCompile(`(?is)^\s*CREATE\s+(UNIQUE\s+)?INDEX\s+IF\s+NOT\s+EXISTS\s+([A-Za-z_][A-Za-z0-9_]*)\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*(\(.*)$`)
	mssqlQuotedIdent     = regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_]*)"`)
	mssqlKeyIdentifier   = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_.\[\]'\"])key([^A-Za-z0-9_\[\]'\"]|$)`)
	mssqlScalarMax       = regexp.MustCompile(`(?i)MAX\(\s*([A-Za-z_][A-Za-z0-9_.]*|[0-9]+)\s*,\s*(\?)\s*\)`)
	mssqlLimitTail       = regexp.MustCompile(`(?is)^(\s*SELECT\s+)(.+?)\s+LIMIT\s+([0-9]+)\s*;?\s*$`)
	mssqlLatitudeIndex   = regexp.MustCompile(`(?i)CREATE\s+INDEX\s+IF\s+NOT\s+EXISTS\s+idx_zipcodes_latitude_numeric\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(CAST\(latitude\s+AS\s+REAL\)\)`)
	mssqlLongitudeIndex  = regexp.MustCompile(`(?i)CREATE\s+INDEX\s+IF\s+NOT\s+EXISTS\s+idx_zipcodes_longitude_numeric\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(CAST\(longitude\s+AS\s+REAL\)\)`)
	mssqlIgnoreInsert    = regexp.MustCompile(`(?is)^\s*INSERT\s+OR\s+IGNORE\s+INTO\s+security_thanks\s*\(([^)]*)\)\s*VALUES\s*\(([^)]*)\)\s*;?\s*$`)
	mssqlPasswordValue   = regexp.MustCompile(`(?i)((?:password|pwd)\s*=\s*)(?:\{[^}]*\}|[^;]*)`)
)

func rewriteMSSQLSQL(query string) string {
	schemaStatement := regexp.MustCompile(`(?i)^\s*(CREATE\s+TABLE|ALTER\s+TABLE)\b`).MatchString(query)
	if match := mssqlPragmaTableInfo.FindStringSubmatch(query); len(match) == 2 {
		table := databaseObjectName(match[1], true)
		query = `SELECT c.column_id - 1, c.name, TYPE_NAME(c.user_type_id), CASE WHEN c.is_nullable = 0 THEN 1 ELSE 0 END, dc.definition, COALESCE(pk.key_ordinal, 0) FROM sys.columns c LEFT JOIN sys.default_constraints dc ON dc.object_id=c.default_object_id LEFT JOIN (SELECT ic.object_id, ic.column_id, ic.key_ordinal FROM sys.indexes i JOIN sys.index_columns ic ON ic.object_id=i.object_id AND ic.index_id=i.index_id WHERE i.is_primary_key=1) pk ON pk.object_id=c.object_id AND pk.column_id=c.column_id WHERE c.object_id=OBJECT_ID(N'dbo.` + table + `') ORDER BY c.column_id`
	}
	query = mssqlAutoIncrement.ReplaceAllString(query, "BIGINT IDENTITY(1,1) PRIMARY KEY")
	query = mssqlIntegerType.ReplaceAllString(query, "BIGINT")
	query = mssqlBlobType.ReplaceAllString(query, "VARBINARY(MAX)")
	if schemaStatement {
		query = mssqlDateTimeType.ReplaceAllString(query, "DATETIME2")
		query = mssqlTimestampType.ReplaceAllString(query, "DATETIME2")
		query = mssqlBooleanType.ReplaceAllString(query, "BIT")
		query = mssqlIndexedText.ReplaceAllString(query, "$1 VARCHAR(255)")
		query = mssqlTextType.ReplaceAllString(query, "VARCHAR(MAX)")
	}
	query = mssqlFalse.ReplaceAllString(query, "${1}0")
	query = mssqlTrue.ReplaceAllString(query, "${1}1")
	query = regexp.MustCompile(`(?i)strftime\('%s',\s*'now'\)`).ReplaceAllString(query, `DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME())`)
	query = regexp.MustCompile(`(?i)strftime\('%s','now'\)`).ReplaceAllString(query, `DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME())`)
	query = strings.ReplaceAll(query, `||`, `+`)
	query = mssqlScalarMax.ReplaceAllString(query, `CASE WHEN $1 > $2 THEN $1 ELSE $2 END`)
	query = regexp.MustCompile(`(?i)MAX\(0,\s*\?-started_at\)`).ReplaceAllString(query, `GREATEST(0, ?-started_at)`)
	if match := mssqlLimitTail.FindStringSubmatch(query); len(match) == 4 {
		query = match[1] + `TOP (` + match[3] + `) ` + match[2]
	}
	if match := mssqlIgnoreInsert.FindStringSubmatch(query); len(match) == 3 {
		query = mssqlMergeInsert("security_thanks", match[1], match[2], "tracking_id", "")
	}
	query = regexp.MustCompile(`(?i)\bADD\s+COLUMN\b`).ReplaceAllString(query, "ADD")
	if match := mssqlConflictNothing.FindStringSubmatch(query); len(match) == 5 {
		query = mssqlMergeInsert(match[1], match[2], match[3], match[4], "")
	} else if match := mssqlConflictUpdate.FindStringSubmatch(query); len(match) == 6 {
		query = mssqlMergeInsert(match[1], match[2], match[3], match[4], match[5])
	}
	query = mssqlLatitudeIndex.ReplaceAllString(query, "CREATE INDEX IF NOT EXISTS idx_zipcodes_latitude_numeric ON $1(latitude_numeric)")
	query = mssqlLongitudeIndex.ReplaceAllString(query, "CREATE INDEX IF NOT EXISTS idx_zipcodes_longitude_numeric ON $1(longitude_numeric)")
	query = regexp.MustCompile(`(?i)CREATE\s+TABLE\s+IF\s+NOT\s+EXISTS\s+([A-Za-z_][A-Za-z0-9_]*)`).ReplaceAllString(query, `IF OBJECT_ID(N'dbo.$1', N'U') IS NULL CREATE TABLE dbo.$1`)
	if match := mssqlIndexIfMissing.FindStringSubmatch(query); len(match) == 5 {
		unique := ""
		if strings.TrimSpace(match[1]) != "" {
			unique = "UNIQUE "
		}
		query = `IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name=N'` + match[2] + `' AND object_id=OBJECT_ID(N'dbo.` + match[3] + `')) CREATE ` + unique + `INDEX ` + match[2] + ` ON ` + match[3] + ` ` + match[4]
	}
	query = regexp.MustCompile(`\$([0-9]+)`).ReplaceAllString(rewriteQuestionPlaceholders(query), `@p$1`)
	query = mssqlQuotedIdent.ReplaceAllString(query, `[$1]`)
	query = mssqlKeyIdentifier.ReplaceAllString(query, `${1}[key]${2}`)
	query = regexp.MustCompile(`(?i)([A-Za-z_][A-Za-z0-9_]*\.)key\b`).ReplaceAllString(query, `${1}[key]`)
	query = regexp.MustCompile(`(?i)\bPRIMARY\s+\[key\]`).ReplaceAllString(query, "PRIMARY KEY")
	return query
}

func redactMSSQLDriverError(message, connectionString string, parsed *url.URL) string {
	message = redactPostgresCredential(message, parsed)
	if connectionString != "" {
		message = strings.ReplaceAll(message, connectionString, "xxxxx")
	}
	return mssqlPasswordValue.ReplaceAllString(message, `${1}xxxxx`)
}

func mssqlMergeInsert(table, columns, values, keys, updates string) string {
	columnNames := strings.Split(columns, ",")
	keyNames := strings.Split(keys, ",")
	conditions := make([]string, 0, len(keyNames))
	for _, key := range keyNames {
		key = strings.TrimSpace(key)
		conditions = append(conditions, "target."+key+"=source."+key)
	}
	statement := "MERGE " + table + " WITH (HOLDLOCK) AS target USING (VALUES (" + values + ")) AS source (" + columns + ") ON " + strings.Join(conditions, " AND ")
	if updates != "" {
		updates = regexp.MustCompile(`(?i)\bexcluded\.`).ReplaceAllString(updates, "source.")
		for index := range columnNames {
			columnNames[index] = strings.TrimSpace(columnNames[index])
			updates = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_.])`+regexp.QuoteMeta(columnNames[index])+`\b`).ReplaceAllString(updates, "${1}target."+columnNames[index])
		}
		assignments := strings.Split(updates, ",")
		for index, assignment := range assignments {
			parts := strings.SplitN(assignment, "=", 2)
			if len(parts) == 2 {
				left := strings.TrimSpace(parts[0])
				left = strings.TrimPrefix(strings.ToLower(left), "target.")
				assignments[index] = "target." + left + "=" + strings.TrimSpace(parts[1])
			}
		}
		statement += " WHEN MATCHED THEN UPDATE SET " + strings.Join(assignments, ",")
	}
	insertColumns := make([]string, len(columnNames))
	insertValues := make([]string, len(columnNames))
	for index, column := range columnNames {
		insertColumns[index] = column
		insertValues[index] = "source." + column
	}
	return statement + " WHEN NOT MATCHED THEN INSERT (" + strings.Join(insertColumns, ",") + ") VALUES (" + strings.Join(insertValues, ",") + ");"
}
