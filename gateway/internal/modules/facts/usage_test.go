package facts

import (
	"encoding/json"
	"math"
	"testing"
)

func TestNormalizeUsage(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		source     string
		prompt     *int64
		completion *int64
	}{
		{name: "missing", raw: "", source: "unknown"},
		{name: "null", raw: "null", source: "unknown"},
		{name: "empty object", raw: "{}", source: "unknown"},
		{name: "unrelated fields", raw: `{"total_tokens":10}`, source: "unknown"},
		{name: "complete", raw: `{"prompt_tokens":12,"completion_tokens":3}`, source: "actual", prompt: int64Ptr(12), completion: int64Ptr(3)},
		{name: "partial", raw: `{"prompt_tokens":12}`, source: "actual", prompt: int64Ptr(12)},
		{name: "null token", raw: `{"prompt_tokens":null,"completion_tokens":3}`, source: "actual", completion: int64Ptr(3)},
		{name: "zero", raw: `{"prompt_tokens":0,"completion_tokens":0}`, source: "actual", prompt: int64Ptr(0), completion: int64Ptr(0)},
		{name: "max int64", raw: `{"prompt_tokens":9223372036854775807}`, source: "actual", prompt: int64Ptr(math.MaxInt64)},
		{name: "negative", raw: `{"prompt_tokens":-1}`, source: "invalid"},
		{name: "string", raw: `{"prompt_tokens":"12"}`, source: "invalid"},
		{name: "boolean", raw: `{"prompt_tokens":true}`, source: "invalid"},
		{name: "float", raw: `{"prompt_tokens":1.5}`, source: "invalid"},
		{name: "exponent", raw: `{"prompt_tokens":1e3}`, source: "invalid"},
		{name: "overflow", raw: `{"prompt_tokens":9223372036854775808}`, source: "invalid"},
		{name: "malformed", raw: `{"prompt_tokens":`, source: "invalid"},
		{name: "array", raw: `[]`, source: "invalid"},
		{name: "trailing json", raw: `{} {}`, source: "invalid"},
		{name: "null trailing json", raw: `null {}`, source: "invalid"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeUsage(json.RawMessage(tt.raw))
			if got.Source != tt.source {
				t.Fatalf("source = %q, want %q", got.Source, tt.source)
			}
			assertToken(t, "prompt", got.PromptTokens, tt.prompt)
			assertToken(t, "completion", got.CompletionTokens, tt.completion)
			if !json.Valid(got.Details) {
				t.Fatalf("details are not valid JSON: %s", got.Details)
			}
		})
	}
}

func TestNormalizeUsagePreservesInvalidRawPayload(t *testing.T) {
	raw := `{"prompt_tokens":`
	got := NormalizeUsage(json.RawMessage(raw))
	var details map[string]string
	if err := json.Unmarshal(got.Details, &details); err != nil {
		t.Fatal(err)
	}
	if details["raw_payload"] != raw {
		t.Fatalf("raw payload = %q, want %q", details["raw_payload"], raw)
	}
}

func TestNormalizeUsagePreservesIllegalTokenJSON(t *testing.T) {
	raw := `{"prompt_tokens":-1,"completion_tokens":3}`
	got := NormalizeUsage(json.RawMessage(raw))
	if got.Source != "invalid" {
		t.Fatalf("source = %q, want invalid", got.Source)
	}
	if string(got.Details) != raw {
		t.Fatalf("details = %s, want %s", got.Details, raw)
	}
}

func assertToken(t *testing.T, name string, got, want *int64) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("%s = %d, want nil", name, *got)
		}
		return
	}
	if got == nil || *got != *want {
		t.Fatalf("%s = %v, want %d", name, got, *want)
	}
}

func int64Ptr(value int64) *int64 { return &value }
