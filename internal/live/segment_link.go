package live

import (
	"net/url"
	"strings"
	"time"

	"github.com/TypeType-Video/TypeType-Live/proxy"
)

// segmentLinks writes the links of one playlist. A past broadcast has thousands of segments in one folder: they share
// a single sealed and signed link and only differ by their name, so the playlist compresses to almost nothing.
func (s *Service) segmentLinks(kind string, ended bool) func(string) string {
	ttl := vodSegmentTTL
	if kind == KindLive {
		ttl = liveSegmentTTL
	}
	now, fresh := s.now(), func() time.Time { return s.signer.Expiry(ttl) }
	sign := func(values url.Values, memory string) string {
		if ended {
			return "segment.ts?" + s.signer.Sign(values, ttl).Encode()
		}
		expires, _ := s.segmentMemory.remember(memory, 0, ttl, now, fresh)
		return "segment.ts?" + s.signer.SignUntil(values, expires).Encode()
	}
	if kind == KindLive {
		return func(segment string) string {
			return sign(url.Values{"x": {s.sealer.Seal(segment)}, "m": {"1"}}, "1"+segment)
		}
	}
	folders := make(map[string]string)
	return func(segment string) string {
		folder, name, ok := splitSegment(segment)
		if !ok {
			return sign(url.Values{"x": {s.sealer.Seal(segment)}}, segment)
		}
		link, known := folders[folder]
		if !known {
			link = sign(url.Values{"d": {s.sealer.Seal(folder)}}, folder)
			folders[folder] = link
		}
		return link + "&n=" + name
	}
}

// openSegment gives the address behind a segment link. The name is not signed: it can only pick another file of the
// same folder.
func (s *Service) openSegment(values url.Values, name string) (string, error) {
	sealed := values.Get("d")
	if sealed == "" {
		return s.sealer.Open(values.Get("x"))
	}
	if !plainName(name) {
		return "", proxy.ErrSealed
	}
	folder, err := s.sealer.Open(sealed)
	if err != nil {
		return "", err
	}
	return folder + name, nil
}

func splitSegment(segment string) (folder, name string, ok bool) {
	slash := strings.LastIndexByte(segment, '/')
	folder, name = segment[:slash+1], segment[slash+1:]
	return folder, name, plainName(name) && !strings.ContainsAny(folder, "?#")
}

func plainName(name string) bool {
	if name == "" || name[0] == '.' {
		return false
	}
	for _, c := range []byte(name) {
		letter := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
		if !letter && c != '.' && c != '-' && c != '_' {
			return false
		}
	}
	return true
}
