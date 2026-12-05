package mcpserver

import (
	"encoding/json"
	"strconv"
	"strings"
)

// normalizeCodingArguments accepts common scalar type drift without weakening
// validation of unrecognized keys or malformed values.
func normalizeCodingArguments(name string, raw []byte) []byte {
	fields := map[string]string{}
	switch name {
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
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return raw
	}
	changed := false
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
