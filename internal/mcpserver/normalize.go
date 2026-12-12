package mcpserver

import (
	"encoding/json"
	"strconv"
	"strings"
)

// normalizeCodingArguments accepts known sandbox aliases and scalar type drift
// without weakening validation of unrecognized keys or malformed values.
func normalizeCodingArguments(name string, raw []byte) []byte {
	fields := map[string]string{}
	switch name {
	case "Write":
	case "Read":
		fields = map[string]string{"offset": "int", "limit": "int"}
	case "Edit":
		fields = map[string]string{"replace_all": "bool"}
	case "Bash":
		fields = map[string]string{"timeout": "int", "run_in_background": "bool"}
	case "TaskOutput":
		fields = map[string]string{"timeout": "int", "block": "bool"}
	case "Grep":
		fields = map[string]string{"-A": "int", "-B": "int", "-C": "int", "context": "int", "head_limit": "int", "offset": "int", "-n": "bool", "-i": "bool", "-o": "bool", "multiline": "bool"}
	default:
		return raw
	}
	for _, k := range []string{"max_output_tokens", "cursor", "yield_time_ms", "tail_bytes", "columns", "rows", "tail"} {
		fields[k] = "int"
	}
	for _, k := range []string{"tty", "eof", "interrupt", "list", "from_start", "if_changed"} {
		fields[k] = "bool"
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return raw
	}
	changed := false
	if name == "Write" {
		for alias, canonical := range map[string]string{"TargetFile": "file_path", "Content": "content"} {
			value, ok := object[alias]
			if !ok {
				continue
			}
			if existing, exists := object[canonical]; exists {
				var a, b string
				if json.Unmarshal(existing, &a) != nil || json.Unmarshal(value, &b) != nil || a != b {
					// Leave conflicting aliases for strict schema rejection.
					continue
				}
			} else {
				object[canonical] = value
			}
			delete(object, alias)
			changed = true
		}
		// Sandbox metadata has no equivalent in Write; the tool's existing
		// read-before-overwrite contract still applies.
		for _, key := range []string{"Description", "Overwrite"} {
			if _, ok := object[key]; ok {
				delete(object, key)
				changed = true
			}
		}
	}
	for key, kind := range fields {
		value, ok := object[key]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal(value, &text) != nil {
			continue
		}
		text = strings.TrimSpace(text)
		if kind == "int" {
			n, e := strconv.ParseInt(text, 10, 64)
			if e != nil {
				continue
			}
			object[key] = json.RawMessage(strconv.FormatInt(n, 10))
			changed = true
		} else if text == "true" || text == "false" {
			object[key] = json.RawMessage(text)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return raw
	}
	return encoded
}
