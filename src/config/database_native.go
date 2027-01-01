package config

import (
	"strings"

	"github.com/jackc/pgx/v5"
)

func parseNativePostgresConnection(value string) (*pgx.ConnConfig, bool) {
	if !nativePostgresHasKey(value, "host") {
		return nil, false
	}
	parsed, err := pgx.ParseConfig(value)
	if err != nil || parsed.Host == "" {
		return nil, false
	}
	return parsed, true
}

func nativePostgresHasKey(value, wanted string) bool {
	for position := 0; position < len(value); {
		for position < len(value) && strings.ContainsRune(" \t\r\n", rune(value[position])) {
			position++
		}
		start := position
		for position < len(value) && value[position] != '=' && !strings.ContainsRune(" \t\r\n", rune(value[position])) {
			position++
		}
		name := value[start:position]
		for position < len(value) && strings.ContainsRune(" \t\r\n", rune(value[position])) {
			position++
		}
		if position >= len(value) || value[position] != '=' {
			for position < len(value) && !strings.ContainsRune(" \t\r\n", rune(value[position])) {
				position++
			}
			continue
		}
		position++
		if strings.EqualFold(name, wanted) {
			return true
		}
		for position < len(value) && strings.ContainsRune(" \t\r\n", rune(value[position])) {
			position++
		}
		if position < len(value) && value[position] == '\'' {
			position++
			for position < len(value) {
				if value[position] == '\\' && position+1 < len(value) {
					position += 2
					continue
				}
				if value[position] == '\'' {
					position++
					break
				}
				position++
			}
			continue
		}
		for position < len(value) && !strings.ContainsRune(" \t\r\n", rune(value[position])) {
			if value[position] == '\\' && position+1 < len(value) {
				position += 2
				continue
			}
			position++
		}
	}
	return false
}
