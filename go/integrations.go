package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

var integrationHTTP = &http.Client{Timeout: 15 * time.Second}

func valueString(value any, fallback string) string {
	if value == nil {
		return fallback
	}
	switch v := value.(type) {
	case string:
		if v != "" {
			return v
		}
	case json.Number:
		if v != "0" {
			return string(v)
		}
	case int:
		if v != 0 {
			return strconv.Itoa(v)
		}
	}
	return fallback
}
func jsonInteger(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case int:
		return int64(v), true
	}
	return 0, false
}
