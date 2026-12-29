package live

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/TypeType-Video/TypeType-Live/cache"
)

// How long a viewer may take to accept a piece of a segment before giving back the memory it holds.
const sendTimeout = 30 * time.Second

func (s *Service) ServeSegment(w http.ResponseWriter, r *http.Request, values url.Values, name string) error {
	upstream, err := s.openSegment(values, name)
	if err != nil {
		return err
	}
	if values.Get("m") != "1" {
		s.metrics.SegmentServed.Add(1)
		return s.relay.Stream(w, r, upstream)
	}
	segment := s.segments.Open(r.Context(), upstream, func(ctx context.Context) (cache.Source, error) {
		s.metrics.SegmentFetches.Add(1)
		body, length, err := s.relay.Open(ctx, upstream)
		if err != nil {
			s.metrics.UpstreamErrors.Add(1)
		}
		return cache.Source{Body: body, Length: length}, err
	})
	defer segment.Close()
	first, err := segment.Next(r.Context(), 0)
	if errors.Is(err, cache.ErrNoRoom) {
		s.metrics.SegmentServed.Add(1)
		return s.relay.Stream(w, r, upstream)
	}
	if err != nil {
		return err
	}
	s.metrics.SegmentServed.Add(1)
	w.Header().Set("Content-Type", segmentType(first))
	if length, known := segment.Length(); known {
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	}
	w.Header().Set("Cache-Control", "private, max-age=30")
	s.sendSegment(w, r, segment, first)
	return nil
}

// sendSegment hands a segment out as it comes in: Twitch writes the newest ones while they are being filmed.
func (s *Service) sendSegment(w http.ResponseWriter, r *http.Request, segment *cache.Stream, data []byte) {
	out := http.NewResponseController(w)
	defer func() { _ = out.SetWriteDeadline(time.Time{}) }()
	sent := int64(0)
	for {
		_ = out.SetWriteDeadline(time.Now().Add(sendTimeout))
		if _, err := w.Write(data); err != nil {
			return
		}
		_ = out.Flush()
		s.metrics.SegmentBytes.Add(uint64(len(data)))
		sent += int64(len(data))
		var err error
		data, err = segment.Next(r.Context(), sent)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

func segmentType(data []byte) string {
	if len(data) > 0 && data[0] == 0x47 {
		return "video/mp2t"
	}
	return "video/mp4"
}
