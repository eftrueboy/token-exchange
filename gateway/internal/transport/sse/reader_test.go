package sse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestReadRawBytesPreserved(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"lf newline", "data: {\"choices\":[]}\n"},
		{"crlf newline", "data: {\"choices\":[]}\r\n"},
		{"comment", ": keep-alive\n"},
		{"blank line", "\n"},
		{"whitespace line", "   \r\n"},
		{"event field", "event: message\n"},
		{"id field", "id: 42\n"},
		{"leading spaces", "  data: {\"choices\":[]}  \n"},
		{"invalid utf8 bytes", "data: \xff\xfe\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, err := NewReader(strings.NewReader(tc.raw)).Read()
			if err != nil {
				t.Fatalf("Read() error = %v, want nil", err)
			}
			if string(line.Raw) != tc.raw {
				t.Fatalf("Raw = %q, want %q", line.Raw, tc.raw)
			}
			if line.HasUsage || line.Done || len(line.Usage) != 0 {
				t.Fatalf("unexpected protocol flags: %+v", line)
			}
		})
	}
}

func TestReadUsage(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantRaw  string
		hasUsage bool
	}{
		{
			name:     "usage object with original formatting",
			raw:      "data: {\"usage\": {\"prompt_tokens\": 12, \"completion_tokens\": 3}}\n",
			wantRaw:  `{"prompt_tokens": 12, "completion_tokens": 3}`,
			hasUsage: true,
		},
		{
			name:     "usage alongside other fields",
			raw:      "data: {\"id\":\"1\",\"choices\":[],\"usage\":{\"prompt_tokens\":7}}\r\n",
			wantRaw:  `{"prompt_tokens":7}`,
			hasUsage: true,
		},
		{
			name:     "empty usage object",
			raw:      "data: {\"usage\":{}}\n",
			wantRaw:  `{}`,
			hasUsage: true,
		},
		{
			name:     "null usage is not a usage fact",
			raw:      "data: {\"usage\":null}\n",
			hasUsage: false,
		},
		{
			name:     "no usage field",
			raw:      "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n",
			hasUsage: false,
		},
		{
			name:     "usage in a non-data line is ignored",
			raw:      ": {\"usage\":{\"prompt_tokens\":1}}\n",
			hasUsage: false,
		},
		{
			name:     "usage in a json array is ignored",
			raw:      "data: [{\"usage\":{\"prompt_tokens\":1}}]\n",
			hasUsage: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, err := NewReader(strings.NewReader(tc.raw)).Read()
			if err != nil {
				t.Fatalf("Read() error = %v, want nil", err)
			}
			if string(line.Raw) != tc.raw {
				t.Fatalf("Raw = %q, want %q", line.Raw, tc.raw)
			}
			if line.HasUsage != tc.hasUsage {
				t.Fatalf("HasUsage = %v, want %v", line.HasUsage, tc.hasUsage)
			}
			if tc.hasUsage {
				if string(line.Usage) != tc.wantRaw {
					t.Fatalf("Usage = %s, want %s", line.Usage, tc.wantRaw)
				}
				if !json.Valid(line.Usage) {
					t.Fatalf("Usage is not valid JSON: %s", line.Usage)
				}
			} else if len(line.Usage) != 0 {
				t.Fatalf("Usage = %s, want empty", line.Usage)
			}
			if line.Done {
				t.Fatal("Done = true, want false")
			}
		})
	}
}

func TestReadDone(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		done bool
	}{
		{"done marker", "data: [DONE]\n", true},
		{"done marker crlf", "data: [DONE]\r\n", true},
		{"done marker extra spaces", "  data:  [DONE]  \n", true},
		{"non-data done", ": [DONE]\n", false},
		{"done with suffix", "data: [DONE] extra\n", false},
		{"json mimicking done", "data: {\"done\":true}\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line, err := NewReader(strings.NewReader(tc.raw)).Read()
			if err != nil {
				t.Fatalf("Read() error = %v, want nil", err)
			}
			if string(line.Raw) != tc.raw {
				t.Fatalf("Raw = %q, want %q", line.Raw, tc.raw)
			}
			if line.Done != tc.done {
				t.Fatalf("Done = %v, want %v", line.Done, tc.done)
			}
			if line.HasUsage || len(line.Usage) != 0 {
				t.Fatalf("unexpected usage on DONE line: %+v", line)
			}
		})
	}
}

func TestReadInvalidJSONReturnedVerbatim(t *testing.T) {
	cases := []string{
		"data: not-json\n",
		"data: {bad json}\n",
		"data: {\"usage\":}\n",
		"data: {\"usage\": {\"prompt_tokens\": 1} garbage}\n",
		"data: {\n",
		"{\"usage\":{\"prompt_tokens\":1}}\n",
		"data: \n",
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			line, err := NewReader(strings.NewReader(raw)).Read()
			if err != nil {
				t.Fatalf("Read() error = %v, want nil", err)
			}
			if string(line.Raw) != raw {
				t.Fatalf("Raw = %q, want %q", line.Raw, raw)
			}
			if line.HasUsage || line.Done || len(line.Usage) != 0 {
				t.Fatalf("unexpected protocol flags: %+v", line)
			}
		})
	}
}

func TestReadSequence(t *testing.T) {
	stream := ": open\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n"
	r := NewReader(strings.NewReader(stream))

	var got []Line
	for {
		line, err := r.Read()
		if len(line.Raw) > 0 {
			got = append(got, line)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Read() error = %v", err)
		}
	}

	wantRaw := []string{
		": open\n",
		"\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n",
		"\n",
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n",
		"\n",
		"data: [DONE]\n",
		"\n",
	}
	if len(got) != len(wantRaw) {
		t.Fatalf("got %d lines, want %d", len(got), len(wantRaw))
	}
	for i, line := range got {
		if string(line.Raw) != wantRaw[i] {
			t.Fatalf("line %d Raw = %q, want %q", i, line.Raw, wantRaw[i])
		}
	}
	if !got[4].HasUsage || string(got[4].Usage) != `{"prompt_tokens":1,"completion_tokens":2}` {
		t.Fatalf("usage line = %+v", got[4])
	}
	if !got[6].Done {
		t.Fatalf("done line = %+v, want Done=true", got[6])
	}
}

func TestReadFinalLineWithoutNewlineReturnsEOF(t *testing.T) {
	cases := []struct {
		name        string
		stream      string
		prefixLines []string
		wantRaw     string
		wantUse     string
		hasUsage    bool
		done        bool
	}{
		{
			name:     "single usage line without newline",
			stream:   `data: {"usage":{"prompt_tokens":3}}`,
			wantRaw:  `data: {"usage":{"prompt_tokens":3}}`,
			wantUse:  `{"prompt_tokens":3}`,
			hasUsage: true,
		},
		{
			name:    "single done line without newline",
			stream:  "data: [DONE]",
			wantRaw: "data: [DONE]",
			done:    true,
		},
		{
			name:        "comment after normal line without newline",
			stream:      "data: {\"choices\":[]}\n: trailing comment",
			prefixLines: []string{"data: {\"choices\":[]}\n"},
			wantRaw:     ": trailing comment",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewReader(strings.NewReader(tc.stream))
			for _, want := range tc.prefixLines {
				prefix, err := r.Read()
				if err != nil {
					t.Fatalf("prefix Read() error = %v, want nil", err)
				}
				if string(prefix.Raw) != want {
					t.Fatalf("prefix Raw = %q, want %q", prefix.Raw, want)
				}
			}
			line, err := r.Read()
			if !errors.Is(err, io.EOF) {
				t.Fatalf("Read() error = %v, want io.EOF", err)
			}
			if string(line.Raw) != tc.wantRaw {
				t.Fatalf("Raw = %q, want %q", line.Raw, tc.wantRaw)
			}
			if line.HasUsage != tc.hasUsage || string(line.Usage) != tc.wantUse || line.Done != tc.done {
				t.Fatalf("line = %+v, want usage=%q/%v done=%v", line, tc.wantUse, tc.hasUsage, tc.done)
			}

			next, err := r.Read()
			if !errors.Is(err, io.EOF) || len(next.Raw) != 0 {
				t.Fatalf("second Read() = (%q, %v), want empty line and io.EOF", next.Raw, err)
			}
		})
	}
}

func TestReadEmptyStream(t *testing.T) {
	line, err := NewReader(strings.NewReader("")).Read()
	if !errors.Is(err, io.EOF) {
		t.Fatalf("Read() error = %v, want io.EOF", err)
	}
	if len(line.Raw) != 0 || line.HasUsage || line.Done || len(line.Usage) != 0 {
		t.Fatalf("line = %+v, want zero Line", line)
	}
}

func TestReadLongLine(t *testing.T) {
	content := strings.Repeat("x", 128*1024) // exceeds bufio.Scanner's 64 KiB token limit
	raw := "data: {\"choices\":[{\"delta\":{\"content\":\"" + content + "\"}}],\"usage\":{\"prompt_tokens\":42}}\n"

	line, err := NewReader(strings.NewReader(raw)).Read()
	if err != nil {
		t.Fatalf("Read() error = %v, want nil", err)
	}
	if !bytes.Equal(line.Raw, []byte(raw)) {
		t.Fatalf("Raw length = %d, want %d; exact match = %v", len(line.Raw), len(raw), bytes.Equal(line.Raw, []byte(raw)))
	}
	if !line.HasUsage || string(line.Usage) != `{"prompt_tokens":42}` {
		t.Fatalf("usage = %q, HasUsage = %v", line.Usage, line.HasUsage)
	}
	if line.Done {
		t.Fatal("Done = true, want false")
	}
}

type errReader struct {
	data []byte
	err  error
	sent bool
}

func (r *errReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, r.data), nil
	}
	return 0, r.err
}

type errWithDataReader struct {
	data []byte
	err  error
	sent bool
}

func (r *errWithDataReader) Read(p []byte) (int, error) {
	if r.sent {
		return 0, r.err
	}
	r.sent = true
	return copy(p, r.data), r.err
}

func TestReadErrorPropagation(t *testing.T) {
	sentinel := errors.New("upstream connection reset")

	t.Run("error on empty stream", func(t *testing.T) {
		line, err := NewReader(&errReader{err: sentinel}).Read()
		if !errors.Is(err, sentinel) {
			t.Fatalf("Read() error = %v, want %v", err, sentinel)
		}
		if len(line.Raw) != 0 || line.HasUsage || line.Done {
			t.Fatalf("line = %+v, want zero Line", line)
		}
	})

	t.Run("error after complete lines", func(t *testing.T) {
		first := "data: {\"usage\":{\"prompt_tokens\":5}}\n"
		r := NewReader(&errReader{data: []byte(first), err: sentinel})

		line, err := r.Read()
		if err != nil {
			t.Fatalf("first Read() error = %v, want nil", err)
		}
		if string(line.Raw) != first || !line.HasUsage || string(line.Usage) != `{"prompt_tokens":5}` {
			t.Fatalf("first line = %+v", line)
		}

		line, err = r.Read()
		if !errors.Is(err, sentinel) {
			t.Fatalf("second Read() error = %v, want %v", err, sentinel)
		}
		if len(line.Raw) != 0 {
			t.Fatalf("second line Raw = %q, want empty", line.Raw)
		}
	})

	t.Run("partial line returned with error", func(t *testing.T) {
		partial := "data: {\"usage\":{\"prompt_tokens\":8}}"
		line, err := NewReader(&errWithDataReader{data: []byte(partial), err: io.ErrUnexpectedEOF}).Read()
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Read() error = %v, want io.ErrUnexpectedEOF", err)
		}
		if string(line.Raw) != partial || !line.HasUsage || string(line.Usage) != `{"prompt_tokens":8}` {
			t.Fatalf("line = %+v, want raw=%q with usage", line, partial)
		}
	})

	t.Run("wrapped error identity preserved", func(t *testing.T) {
		wrapped := fmt.Errorf("sse read: %w", sentinel)
		line, err := NewReader(&errReader{err: wrapped}).Read()
		if !errors.Is(err, sentinel) {
			t.Fatalf("Read() error = %v, want wrapped %v", err, sentinel)
		}
		if len(line.Raw) != 0 {
			t.Fatalf("line Raw = %q, want empty", line.Raw)
		}
	})
}
