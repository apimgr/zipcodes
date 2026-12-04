package graphql

import (
	"fmt"
	"strconv"
)

func parseCoordinate(value interface{}) (interface{}, error) {
	if value == nil {
		return nil, nil
	}
	if number, ok := value.(float64); ok {
		return number, nil
	}
	return strconv.ParseFloat(fmt.Sprint(value), 64)
}

func isDigits(value string) bool {
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}
