package httpapi

import (
	"bytes"
	"errors"
	"net/http"
	"testing"
)

type streamRecorder struct {
	header      http.Header
	body        bytes.Buffer
	status      int
	statusCalls int
	flushes     int
	writeErr    error
}

func newStreamRecorder() *streamRecorder {
	return &streamRecorder{header: make(http.Header)}
}

func (w *streamRecorder) Header() http.Header  { return w.header }
func (w *streamRecorder) WriteHeader(code int) { w.statusCalls++; w.status = code }
func (w *streamRecorder) Flush()               { w.flushes++ }
func (w *streamRecorder) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.body.Write(p)
}

func TestStreamWriterStartCommitsHeadersAndFlushesOnce(t *testing.T) {
	rec := newStreamRecorder()
	sink := newStreamWriter(rec, rec)

	sink.Start()

	if !sink.started {
		t.Fatal("Start did not mark sink as started")
	}
	if rec.statusCalls != 1 || rec.status != http.StatusOK {
		t.Fatalf("WriteHeader calls=%d status=%d, want 1/200", rec.statusCalls, rec.status)
	}
	if rec.flushes != 1 {
		t.Fatalf("Flush calls=%d, want 1", rec.flushes)
	}
	if got := rec.header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if got := rec.header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	if got := rec.header.Get("Connection"); got != "keep-alive" {
		t.Fatalf("Connection = %q, want keep-alive", got)
	}
}

func TestStreamWriterWriteAndFlushPassThrough(t *testing.T) {
	rec := newStreamRecorder()
	sink := newStreamWriter(rec, rec)
	sink.Start()
	beforeFlushes := rec.flushes

	const chunk = "data: {\"choices\":[]}\n\n"
	n, err := sink.Write([]byte(chunk))
	if err != nil || n != len(chunk) {
		t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(chunk))
	}
	sink.Flush()

	if rec.body.String() != chunk {
		t.Fatalf("body = %q, want %q", rec.body.String(), chunk)
	}
	if rec.flushes != beforeFlushes+1 {
		t.Fatalf("Flush calls = %d, want %d", rec.flushes, beforeFlushes+1)
	}
	if rec.statusCalls != 1 {
		t.Fatalf("WriteHeader calls = %d, want 1", rec.statusCalls)
	}
}

func TestStreamWriterWriteReturnsDownstreamError(t *testing.T) {
	wantErr := errors.New("downstream write failed")
	rec := newStreamRecorder()
	rec.writeErr = wantErr
	sink := newStreamWriter(rec, rec)
	sink.Start()

	if _, err := sink.Write([]byte("data: {}\n\n")); !errors.Is(err, wantErr) {
		t.Fatalf("Write error = %v, want %v", err, wantErr)
	}
	if rec.statusCalls != 1 {
		t.Fatalf("WriteHeader calls = %d, want 1", rec.statusCalls)
	}
}
