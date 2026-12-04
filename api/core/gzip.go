package core

import (
	"bufio"
	"compress/gzip"
	"net"
	"net/http"
	"strings"
	"sync"
)

// gzipMinSize is the smallest response body worth compressing; smaller bodies are sent as they are.
const gzipMinSize = 1024

var gzipPool = sync.Pool{New: func() any { w, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression); return w }}

// acceptsGzip reports whether the request's Accept-Encoding allows gzip (a "gzip" token without q=0).
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		q := strings.ReplaceAll(strings.TrimSpace(params), " ", "")
		return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
	}
	return false
}

// withGzip compresses response bodies larger than gzipMinSize for clients that accept gzip. The decision is
// made once the first gzipMinSize bytes are buffered, so small responses are not compressed. Streaming
// responses (text/event-stream), bodies that are already encoded or compressed, range requests and HEAD
// pass through untouched, and Flush always reaches the client: a handler that flushes before it has
// written gzipMinSize bytes gets an uncompressed, unbuffered stream.
func withGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		if r.Method == http.MethodHead || r.Header.Get("Range") != "" || !acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{rw: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}

type gzipWriter struct {
	rw      http.ResponseWriter
	status  int
	buf     []byte
	decided bool         // compress or pass through has been chosen and the header has been written
	gz      *gzip.Writer // non-nil when compressing
}

func (g *gzipWriter) Header() http.Header { return g.rw.Header() }

func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.rw }

func (g *gzipWriter) WriteHeader(code int) {
	if g.decided || g.status != 0 {
		return
	}
	if code < 200 || code == http.StatusNoContent || code == http.StatusNotModified {
		g.rw.WriteHeader(code) // informational and body-less responses are never compressed
		if code >= 200 {
			g.status, g.decided = code, true
		}
		return
	}
	g.status = code
}

func (g *gzipWriter) Write(p []byte) (int, error) {
	if g.status == 0 {
		g.WriteHeader(http.StatusOK)
	}
	if g.decided {
		if g.gz != nil {
			return g.gz.Write(p)
		}
		return g.rw.Write(p)
	}
	g.buf = append(g.buf, p...)
	if len(g.buf) >= gzipMinSize {
		if err := g.decide(compressible(g.rw.Header())); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// compressible reports whether a response with header h may be gzipped.
func compressible(h http.Header) bool {
	if h.Get("Content-Encoding") != "" {
		return false
	}
	ct := strings.ToLower(h.Get("Content-Type"))
	switch {
	case strings.HasPrefix(ct, "text/event-stream"):
		return false
	case strings.HasPrefix(ct, "image/") && !strings.HasPrefix(ct, "image/svg"),
		strings.HasPrefix(ct, "video/"), strings.HasPrefix(ct, "audio/"), strings.HasPrefix(ct, "font/woff"),
		strings.Contains(ct, "zip"), strings.Contains(ct, "compressed"), strings.HasPrefix(ct, "application/pdf"):
		return false
	}
	return true
}

// decide writes the header (compressed or not) and the buffered bytes.
func (g *gzipWriter) decide(compress bool) error {
	g.decided = true
	if g.status == 0 {
		g.status = http.StatusOK
	}
	h := g.rw.Header()
	if compress {
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		h.Del("Accept-Ranges")
		if et := h.Get("ETag"); et != "" && !strings.HasPrefix(et, "W/") {
			h.Set("ETag", "W/"+et) // the bytes differ from the identity representation
		}
		g.gz = gzipPool.Get().(*gzip.Writer)
		g.gz.Reset(g.rw)
	}
	g.rw.WriteHeader(g.status)
	buf := g.buf
	g.buf = nil
	if len(buf) == 0 {
		return nil
	}
	var err error
	if g.gz != nil {
		_, err = g.gz.Write(buf)
	} else {
		_, err = g.rw.Write(buf)
	}
	return err
}

// Flush sends what has been written so far. Before the size threshold is reached this commits to an
// uncompressed response, so streams are never held back by the buffer.
func (g *gzipWriter) Flush() {
	if !g.decided {
		g.decide(false)
	}
	if g.gz != nil {
		g.gz.Flush()
	}
	if f, ok := g.rw.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack hands the connection over when the underlying writer allows it (nothing has been buffered then).
func (g *gzipWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(g.rw).Hijack()
}

func (g *gzipWriter) close() {
	if !g.decided {
		if g.status == 0 && len(g.buf) == 0 {
			return // nothing written: net/http writes its own default header
		}
		g.decide(false) // under the threshold: plain
	}
	if g.gz != nil {
		g.gz.Close()
		g.gz.Reset(nil)
		gzipPool.Put(g.gz)
		g.gz = nil
	}
}
