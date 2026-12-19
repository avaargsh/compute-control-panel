package httpapi

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxWorkloadListQueryBytes  = 8192
	maxWorkloadListCursorBytes = 4096
)

type workloadListQuery struct {
	Limit  int
	Cursor string
}

// parseWorkloadListQuery validates transport syntax only. A nonempty cursor
// remains untrusted until the list handler verifies its authenticated scope.
// Tenant and project authority must never be taken from query parameters.
func parseWorkloadListQuery(raw string) (workloadListQuery, error) {
	invalid := errors.New("invalid workload list query")
	if len(raw) > maxWorkloadListQueryBytes {
		return workloadListQuery{}, invalid
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return workloadListQuery{}, invalid
	}
	result := workloadListQuery{Limit: 20}
	for key, entries := range values {
		if len(entries) != 1 {
			return workloadListQuery{}, invalid
		}
		value := entries[0]
		switch key {
		case "limit":
			limit, err := strconv.Atoi(value)
			if err != nil || limit < 1 || limit > 100 || strconv.Itoa(limit) != value {
				return workloadListQuery{}, invalid
			}
			result.Limit = limit
		case "cursor":
			if value == "" || len(value) > maxWorkloadListCursorBytes || !utf8.ValidString(value) || strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
				return workloadListQuery{}, invalid
			}
			result.Cursor = value
		default:
			return workloadListQuery{}, invalid
		}
	}
	return result, nil
}
