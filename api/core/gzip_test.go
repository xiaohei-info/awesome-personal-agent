package core

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func gzipServe(h http.HandlerFunc, accept string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/v1/x", nil)
	if accept != "" {
		r.Header.Set("Accept-Encoding", accept)
	}
	withGzip(h).ServeHTTP(w, r)
	return w
}

func TestGzipCompressesLargeBodiesOnly(t *testing.T) {
	big := strings.Repeat(`{"k":"value"},`, 500)
	h := func(w http.ResponseWriter, r *http.Request) { WriteJSON(w, 201, big) }
	w := gzipServe(h, "br, gzip;q=0.8")
	if w.Code != 201 || w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Content-Length") != "" {
		t.Fatalf("large: %d %v", w.Code, w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := json.NewDecoder(zr).Decode(&got); err != nil || got != big {
		t.Fatalf("round trip lost the body")
	}
	if !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("Vary missing: %v", w.Header())
	}
	// Small bodies, clients without gzip, and gzip;q=0 get the identity body.
	for _, c := range []struct {
		body, accept string
	}{{"small", "gzip"}, {big, ""}, {big, "gzip;q=0"}, {big, "deflate"}} {
		w := gzipServe(func(w http.ResponseWriter, r *http.Request) { WriteJSON(w, 200, c.body) }, c.accept)
		var got string
		if json.Unmarshal(w.Body.Bytes(), &got); w.Header().Get("Content-Encoding") != "" || got != c.body {
			t.Fatalf("%q/%q: compressed or lost: %v", c.body[:5], c.accept, w.Header())
		}
	}
	// Already-encoded bodies and errors written with a status keep their status and are not re-encoded.
	w = gzipServe(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(404)
		w.Write([]byte(big))
	}, "gzip")
	if w.Code != 404 || w.Header().Get("Content-Encoding") != "" || w.Body.String() != big {
		t.Fatalf("png: %d %v", w.Code, w.Header())
	}
}

// A streaming response must reach the client as each event is flushed, not when the handler returns.
func TestGzipDoesNotBufferStreams(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(withGzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: one\n\n"))
		w.(http.Flusher).Flush()
		<-release
		w.Write([]byte("data: " + strings.Repeat("x", 4096) + "\n\n"))
	})))
	defer srv.Close()
	defer close(release)
	req, _ := http.NewRequest("GET", srv.URL, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	tr := &http.Transport{DisableCompression: true}
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("stream was compressed: %v", resp.Header)
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "data: one\n" {
		t.Fatalf("first event not delivered before the handler returned: %q %v", line, err)
	}
}
