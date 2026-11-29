package router

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// extractAddROD returns the raw JSON argument of addROD("key", <value>).
// The router emits one call per key, with the value spanning multiple lines.
func extractAddROD(src, key string) (string, bool) {
	needle := `addROD("` + key + `"`
	i := strings.Index(src, needle)
	if i < 0 {
		return "", false
	}
	j := strings.IndexByte(src[i:], ',')
	if j < 0 {
		return "", false
	}
	start := i + j + 1
	// Skip whitespace to the first { or [.
	for start < len(src) && (src[start] == ' ' || src[start] == '\n' || src[start] == '\r' || src[start] == '\t') {
		start++
	}
	if start >= len(src) {
		return "", false
	}
	switch src[start] {
	case '{', '[':
		end, ok := balancedEnd(src, start)
		if !ok {
			return "", false
		}
		return src[start : end+1], true
	case '"', '\'':
		quote := src[start]
		end := start + 1
		for end < len(src) {
			if src[end] == '\\' {
				end += 2
				continue
			}
			if src[end] == quote {
				break
			}
			end++
		}
		if end >= len(src) {
			return "", false
		}
		// A quoted value usually holds JSON itself.
		inner := src[start+1 : end]
		inner = strings.ReplaceAll(inner, `\"`, `"`)
		inner = strings.ReplaceAll(inner, `\/`, `/`)
		return inner, true
	}
	return "", false
}

// balancedEnd finds the index of the closing brace/bracket matching the one at start.
func balancedEnd(src string, start int) (int, bool) {
	open := src[start]
	var close byte = '}'
	if open == '[' {
		close = ']'
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(src); i++ {
		ch := src[i]
		if inString {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

// parseKnownDevices extracts known_device_list.known_devices from cgi_owl.js.
func parseKnownDevices(src string) ([]map[string]any, error) {
	raw, ok := extractAddROD(src, "known_device_list")
	if !ok {
		return nil, fmt.Errorf("known_device_list not found")
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil, fmt.Errorf("decode known_device_list: %w", err)
	}
	list, _ := payload["known_devices"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// parseStations extracts dump_toplogy_station_info.stations (router typo kept).
func parseStations(src string) ([]map[string]any, error) {
	for _, key := range []string{"dump_toplogy_station_info", "dump_topology_station_info"} {
		raw, ok := extractAddROD(src, key)
		if !ok {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return nil, fmt.Errorf("decode %s: %w", key, err)
		}
		list, _ := payload["stations"].([]any)
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("station info not found")
}

func strOf(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			return strings.TrimSpace(t)
		case float64:
			return strconv.FormatFloat(t, 'f', -1, 64)
		case bool:
			if t {
				return "1"
			}
			return "0"
		}
	}
	return ""
}

func intOf(m map[string]any, keys ...string) int {
	s := strOf(m, keys...)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int(f)
	}
	return 0
}

func boolOf(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case bool:
			return t
		case string:
			s := strings.TrimSpace(strings.ToLower(t))
			return s == "1" || s == "true" || s == "yes" || s == "up"
		case float64:
			return t != 0
		}
	}
	return false
}

func unixOf(m map[string]any, keys ...string) time.Time {
	for _, k := range keys {
		s := strOf(m, k)
		if s == "" || s == "0" {
			continue
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			if n > 1e12 {
				n /= 1000
			}
			return time.Unix(n, 0)
		}
		for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006/01/02 15:04:05"} {
			if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}
