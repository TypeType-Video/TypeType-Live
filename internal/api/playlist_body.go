package api

import (
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

// The playlist of a live is a few links, renewed every two seconds: only the long ones of past broadcasts are
// worth compressing.
const compressFrom = 16 << 10

var packers = sync.Pool{New: func() any {
	packer, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return packer
}}

func writePlaylist(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Content-Type", playlistType)
	w.Header().Set("Cache-Control", "no-cache")
	if len(body) < compressFrom {
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Vary", "Accept-Encoding")
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	packer, _ := packers.Get().(*gzip.Writer)
	defer packers.Put(packer)
	packer.Reset(w)
	_, _ = packer.Write(body)
	_ = packer.Close()
}
