package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestABodyCutUpstreamReachesTheReaderAsCut(t *testing.T) {
	relay, upstream := testRelay(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 100_000))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := relay.Stream(w, r, upstream+"/a.ts"); err != nil {
			t.Errorf("stream returned %v once its answer had begun", err)
		}
	}))
	defer front.Close()
	resp, err := http.Get(front.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err == nil {
		t.Fatalf("read %d bytes and no error from a cut body", len(body))
	}
}
