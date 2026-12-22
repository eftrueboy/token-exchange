// Package sse provides a pure SSE line reader for single-line data: frames.
// It preserves raw bytes verbatim and does not interpret business terminal
// states or write HTTP responses.
package sse

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
)

const dataPrefix = "data:"

// Line is one raw SSE line plus protocol-level facts extracted from it.
// Raw is the exact byte sequence returned by the underlying reader, including
// the trailing newline when present.
type Line struct {
	Raw      []byte
	Usage    json.RawMessage
	HasUsage bool
	Done     bool
}

// Reader reads SSE lines from an io.Reader without a line length limit.
type Reader struct {
	br *bufio.Reader
}

// NewReader returns a Reader over r.
func NewReader(r io.Reader) *Reader {
	return &Reader{br: bufio.NewReader(r)}
}

// Read returns the next line and any underlying read error. When the final
// line has no trailing newline, Read returns that parsed line together with
// io.EOF so the caller can process the line before ending the stream.
func (r *Reader) Read() (Line, error) {
	raw, err := r.br.ReadBytes('\n')
	if len(raw) == 0 {
		return Line{}, err
	}
	return parseLine(raw), err
}

func parseLine(raw []byte) Line {
	line := Line{Raw: raw}
	trimmed := bytes.TrimSpace(raw)
	if !bytes.HasPrefix(trimmed, []byte(dataPrefix)) {
		return line
	}

	payload := bytes.TrimSpace(trimmed[len(dataPrefix):])
	if bytes.Equal(payload, []byte("[DONE]")) {
		line.Done = true
		return line
	}
	if len(payload) == 0 || payload[0] != '{' {
		return line
	}

	var parsed struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return line
	}
	if len(parsed.Usage) > 0 && !bytes.Equal(bytes.TrimSpace(parsed.Usage), []byte("null")) {
		line.Usage = parsed.Usage
		line.HasUsage = true
	}
	return line
}
