package api

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOnlyLongPlaylistsAreCompressed(t *testing.T) {
	long := strings.Repeat("#EXTINF:10.000,\nsegment.ts?d=folder&n=1.mp4\n", 2000)
	for _, c := range []struct {
		body, accepts string
		packed        bool
	}{{long, "gzip, deflate, br", true}, {long, "", false}, {"#EXTM3U\n", "gzip", false}} {
		r := httptest.NewRequest(http.MethodGet, "/hls/media.m3u8", nil)
		r.Header.Set("Accept-Encoding", c.accepts)
		w := httptest.NewRecorder()
		writePlaylist(w, r, []byte(c.body))
		if got := w.Header().Get("Content-Encoding") == "gzip"; got != c.packed {
			t.Fatalf("%d bytes for %q: packed %v", len(c.body), c.accepts, got)
		}
		if !c.packed {
			if w.Body.String() != c.body {
				t.Fatal("the playlist changed")
			}
			continue
		}
		if w.Body.Len() > len(c.body)/20 {
			t.Fatalf("%d bytes became %d", len(c.body), w.Body.Len())
		}
		reader, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		if plain, err := io.ReadAll(reader); err != nil || string(plain) != c.body {
			t.Fatalf("the playlist changed: %v", err)
		}
	}
}

func TestASegmentOfAPastBroadcastPlaysThroughItsSharedLink(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"123", "900"} {
		_, body := e.get(t, "/v1/videos/"+id, true)
		var vb videoBody
		if err := json.Unmarshal([]byte(body), &vb); err != nil {
			t.Fatal(err)
		}
		_, master := e.get(t, vb.HLSURL, false)
		_, variant := e.get(t, "/hls/"+firstURI(master), false)
		segment := firstURI(variant)
		if !strings.Contains(segment, "&n=") {
			t.Fatalf("segment link %s", segment)
		}
		if code, data := e.get(t, "/hls/"+segment, false); code != http.StatusOK || data == "" {
			t.Fatalf("segment of %s: %d, %d bytes", id, code, len(data))
		}
		folder, _, _ := strings.Cut(segment, "&n=")
		if code, _ := e.get(t, "/hls/"+folder+"&n=../secret.ts", false); code != http.StatusForbidden {
			t.Fatalf("a name left its folder: %d", code)
		}
	}
}
