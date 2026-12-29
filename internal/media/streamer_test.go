package media

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClampMJPEGParams(t *testing.T) {
	w, h, fps, q := ClampMJPEGParams(0, 0, 0, 0)
	if w != 288 || h != 192 || fps != 10 || q != 8 {
		t.Fatalf("unexpected defaults: %d %d %d %d", w, h, fps, q)
	}
	w, h, fps, q = ClampMJPEGParams(50, 40, 1, 2)
	if w != 120 || h != 90 || fps != 2 || q != 4 {
		t.Fatalf("unexpected lower clamp: %d %d %d %d", w, h, fps, q)
	}
	w, h, fps, q = ClampMJPEGParams(1920, 1080, 60, 40)
	if w != 480 || h != 320 || fps != 15 || q != 20 {
		t.Fatalf("unexpected upper clamp: %d %d %d %d", w, h, fps, q)
	}
}

type chunkedReader struct {
	chunks [][]byte
	idx    int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.idx >= len(c.chunks) {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[c.idx])
	c.idx++
	return n, nil
}

func TestWriteMJPEGMultipartCrossChunk(t *testing.T) {
	// Split two JPEG frames across arbitrary chunk boundaries (including splitting SOI/EOI markers).
	frame1 := []byte{0xFF, 0xD8, 0x01, 0x02, 0x03, 0xFF, 0xD9}
	frame2 := []byte{0xFF, 0xD8, 0xAA, 0xBB, 0xFF, 0xD9}
	src := &chunkedReader{chunks: [][]byte{
		{0x00, 0x11, 0xFF},       // leading garbage + split SOI
		{0xD8, 0x01, 0x02},       // rest of SOI + payload
		{0x03, 0xFF},             // split EOI
		{0xD9, 0xFF, 0xD8, 0xAA}, // end frame1 + start frame2
		{0xBB, 0xFF, 0xD9},       // end frame2
	}}

	req := httptest.NewRequest(http.MethodGet, "/stream.mjpeg?id=dQw4w9WgXcQ", nil)
	rec := httptest.NewRecorder()
	wroteAny, err := writeMJPEGMultipart(rec, req, src)
	if err != nil {
		t.Fatalf("writeMJPEGMultipart error: %v", err)
	}
	if !wroteAny {
		t.Fatal("expected wroteAny=true")
	}
	if ct := rec.Header().Get("Content-Type"); ct != "multipart/x-mixed-replace; boundary=frame" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if xab := rec.Header().Get("X-Accel-Buffering"); xab != "no" {
		t.Fatalf("expected X-Accel-Buffering: no, got %q", xab)
	}
	body := rec.Body.Bytes()
	if !bytes.Contains(body, frame1) || !bytes.Contains(body, frame2) {
		t.Fatalf("missing expected JPEG frames in multipart body: %x", body)
	}
	if got := strings.Count(string(body), "--frame\r\n"); got != 2 {
		t.Fatalf("expected 2 multipart frames, got %d", got)
	}
}
