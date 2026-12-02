package glossary

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Aliases are independent lookup surfaces, not a phrase or an AND condition.
type Aliases []string

func (a Aliases) MarshalJSON() ([]byte, error) {
	if len(a) == 0 {
		return []byte("[]"), nil
	}
	return json.Marshal([]string(a))
}

func SplitAliases(cell string) Aliases {
	return normalizeAliases(strings.Split(cell, ","))
}

func normalizeAliases(values []string) Aliases {
	out := Aliases{}
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

// Historical corpus/database documents used a scalar. Read both formats while
// all new JSON payloads store explicit arrays.
func (a *Aliases) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '"' {
		var scalar string
		if err := json.Unmarshal(data, &scalar); err != nil {
			return err
		}
		*a = SplitAliases(scalar)
		return nil
	}
	var rawValues []json.RawMessage
	if err := json.Unmarshal(data, &rawValues); err != nil {
		return err
	}
	values := make([]string, 0, len(rawValues))
	for _, raw := range rawValues {
		if len(raw) == 0 || raw[0] != '"' {
			return fmt.Errorf("slang aliases must be strings")
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		values = append(values, value)
	}
	*a = normalizeAliases(values)
	return nil
}
