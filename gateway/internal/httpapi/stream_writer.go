package httpapi

import (
	"net/http"

	contractinference "token-exchange/gateway/internal/contracts/inference"
)

// streamWriter adapts http.ResponseWriter to the HTTP-independent
// contractinference.StreamSink. Start commits the 200/SSE headers once and
// flushes; Write and Flush pass raw SSE bytes through without buffering.
type streamWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	started bool
}

var _ contractinference.StreamSink = (*streamWriter)(nil)

func newStreamWriter(w http.ResponseWriter, flusher http.Flusher) *streamWriter {
	return &streamWriter{w: w, flusher: flusher}
}

func (s *streamWriter) Start() {
	s.started = true
	s.w.Header().Set("Content-Type", "text/event-stream")
	s.w.Header().Set("Cache-Control", "no-cache")
	s.w.Header().Set("Connection", "keep-alive")
	s.w.WriteHeader(http.StatusOK)
	s.flusher.Flush()
}

func (s *streamWriter) Write(p []byte) (int, error) {
	return s.w.Write(p)
}

func (s *streamWriter) Flush() {
	s.flusher.Flush()
}
