package facts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
)

var tokenIntegerPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// NormalizeUsage classifies a raw upstream usage object without dropping data.
// Missing, null or empty usage becomes an empty object with source "unknown".
// Malformed JSON is preserved under raw_payload with source "invalid". Valid
// JSON whose token values are illegal is preserved as-is with source "invalid".
func NormalizeUsage(raw json.RawMessage) Usage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return Usage{Details: json.RawMessage(`{}`), Source: "unknown"}
	}

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var details map[string]any
	if err := decoder.Decode(&details); err != nil {
		return invalidUsage(trimmed)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return invalidUsage(trimmed)
	}
	if details == nil {
		return Usage{Details: json.RawMessage(`{}`), Source: "unknown"}
	}

	prompt, promptOK, promptErr := normalizeToken(details, "prompt_tokens")
	completion, completionOK, completionErr := normalizeToken(details, "completion_tokens")
	if promptErr != nil || completionErr != nil {
		return Usage{Details: json.RawMessage(trimmed), Source: "invalid"}
	}

	source := "unknown"
	if promptOK || completionOK {
		source = "actual"
	}

	normalized, _ := json.Marshal(details)
	return Usage{Details: normalized, Source: source, PromptTokens: prompt, CompletionTokens: completion}
}

func invalidUsage(raw []byte) Usage {
	preserved, _ := json.Marshal(map[string]string{"raw_payload": string(raw)})
	return Usage{Details: preserved, Source: "invalid"}
}

func normalizeToken(details map[string]any, key string) (*int64, bool, error) {
	value, exists := details[key]
	if !exists || value == nil {
		return nil, false, nil
	}
	number, ok := value.(json.Number)
	if !ok || !tokenIntegerPattern.MatchString(number.String()) {
		return nil, false, fmt.Errorf("%s must be a non-negative int64", key)
	}
	parsed, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil {
		return nil, false, fmt.Errorf("%s must be a non-negative int64: %w", key, err)
	}
	return &parsed, true, nil
}
