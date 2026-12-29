package live

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/TypeType-Video/TypeType-Live/hls"
	"github.com/TypeType-Video/TypeType-Live/proxy"
	"github.com/TypeType-Video/TypeType-Live/twitch"
)

// Variant lists Twitch's prefetch segments only when prefetch is set: they come back under another address once
// encoded, which AVPlayer refuses.
func (s *Service) Variant(ctx context.Context, values url.Values, prefetch bool) ([]byte, error) {
	kind, id, key, q := values.Get("t"), values.Get("c"), values.Get("k"), values.Get("q")
	ck := "pl/" + kind + "/" + id + "/" + key + "/" + q
	if !prefetch {
		ck += "/np"
	}
	s.metrics.PlaylistServed.Add(1)
	if body, ok := s.playlists.Get(ck); ok {
		return body, nil
	}
	return s.playlistGroup.Do(ctx, ck, func(ctx context.Context) ([]byte, error) {
		body, ended, err := s.renderVariant(ctx, kind, id, key, q, prefetch)
		if err != nil {
			return nil, err
		}
		s.playlists.Set(ck, body, playlistTTL(kind, ended))
		return body, nil
	})
}

// A past broadcast without an end is still recording: its playlist grows like a live one.
func playlistTTL(kind string, ended bool) time.Duration {
	if kind == KindVOD && ended {
		return vodPlaylistTTL
	}
	return livePlaylistTTL
}

func (s *Service) renderVariant(ctx context.Context, kind, id, key, q string, prefetch bool) ([]byte, bool, error) {
	media, target, err := s.fetchVariant(ctx, kind, id, key, q, twitch.DefaultPlayer)
	if err != nil {
		return nil, false, err
	}
	if kind == KindLive && media.HasAds() {
		s.metrics.AdPlaylists.Add(1)
		if clean, ok := s.adFreeVariant(ctx, kind, id, key, target); ok {
			s.metrics.AdSwaps.Add(1)
			media = clean
		} else {
			s.metrics.AdStripped.Add(1)
			media = media.WithoutAds().WithAdBreakNotice(s.now())
		}
	}
	// Both latency modes of the web player read the prefetch segments: the steady one simply stays further behind.
	if kind == KindLive && prefetch {
		media = media.WithPrefetchSegments()
	}
	if !media.Ended {
		media.Segments = s.steadyDurations(kind, media.Segments)
	}
	var buf bytes.Buffer
	media.Write(&buf, s.segmentLinks(kind, media.Ended))
	return buf.Bytes(), media.Ended, nil
}

// An ended playlist is read once, so only the ones a player refreshes go through the segment memory.
func (s *Service) steadyDurations(kind string, listed []hls.Segment) []hls.Segment {
	ttl, prefix := vodSegmentTTL, ""
	if kind == KindLive {
		ttl, prefix = liveSegmentTTL, "1"
	}
	now, fresh := s.now(), func() time.Time { return s.signer.Expiry(ttl) }
	segments := make([]hls.Segment, len(listed))
	for i, segment := range listed {
		_, segment.Duration = s.segmentMemory.remember(prefix+segment.URI, segment.Duration, ttl, now, fresh)
		segments[i] = segment
	}
	return segments
}

func (s *Service) fetchVariant(ctx context.Context, kind, id, key, q string, player twitch.Player) (hls.Media, hls.Variant, error) {
	for attempt := range 2 {
		st, err := s.masterState(ctx, kind, id, key, player, attempt > 0)
		if err != nil {
			return hls.Media{}, hls.Variant{}, err
		}
		variant, ok := st.master.Find(q)
		if !ok {
			return hls.Media{}, hls.Variant{}, ErrUnknownVariant
		}
		media, err := s.fetchMedia(ctx, variant.URI)
		if err == nil {
			if st.restricted {
				media = media.WithMutedSegments()
			}
			return media, variant, nil
		}
		if !retryable(err) {
			return hls.Media{}, hls.Variant{}, err
		}
	}
	return hls.Media{}, hls.Variant{}, twitch.ErrRestricted
}

func (s *Service) fetchMedia(ctx context.Context, uri string) (hls.Media, error) {
	s.metrics.PlaylistFetches.Add(1)
	body, err := s.relay.Fetch(ctx, uri, maxPlaylistBytes)
	if err != nil {
		s.metrics.UpstreamErrors.Add(1)
		return hls.Media{}, err
	}
	base, _ := url.Parse(uri)
	return hls.ParseMedia(body, base)
}

func (s *Service) adFreeVariant(ctx context.Context, kind, id, key string, target hls.Variant) (hls.Media, bool) {
	for _, player := range s.backupPlayers {
		st, err := s.masterState(ctx, kind, id, key, player, false)
		if err != nil {
			continue
		}
		variant, ok := st.master.Closest(target)
		if !ok {
			continue
		}
		media, err := s.fetchMedia(ctx, variant.URI)
		if err == nil && !media.HasAds() && len(media.Segments) > 0 {
			return media, true
		}
	}
	return hls.Media{}, false
}

func retryable(err error) bool {
	var status *proxy.StatusError
	if errors.As(err, &status) {
		switch status.Status {
		case http.StatusForbidden, http.StatusNotFound, http.StatusGone:
			return true
		}
	}
	return false
}
