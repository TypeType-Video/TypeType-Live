package live

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TypeType-Video/TypeType-Live/proxy"
)

func linkService(t *testing.T) *Service {
	t.Helper()
	sealer, err := proxy.NewSealer([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return &Service{sealer: sealer, signer: proxy.NewSigner([]byte("k")), segmentMemory: newSegmentMemory(), now: time.Now}
}

func follow(t *testing.T, s *Service, link string) (string, error) {
	t.Helper()
	_, query, _ := strings.Cut(link, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	name := values.Get("n")
	values.Del("n")
	if err := s.signer.Verify(values); err != nil {
		return "", err
	}
	return s.openSegment(values, name)
}

func TestSegmentsOfAFolderShareOneLink(t *testing.T) {
	s := linkService(t)
	for _, ended := range []bool{true, false} {
		link := s.segmentLinks(KindVOD, ended)
		first, second := link("https://a.example/x/chunked/1.mp4"), link("https://a.example/x/chunked/2-muted.mp4")
		if strings.TrimSuffix(first, "1.mp4") != strings.TrimSuffix(second, "2-muted.mp4") {
			t.Fatalf("two links for one folder:\n%s\n%s", first, second)
		}
		for want, got := range map[string]string{"https://a.example/x/chunked/1.mp4": first, "https://a.example/x/chunked/2-muted.mp4": second} {
			if upstream, err := follow(t, s, got); err != nil || upstream != want {
				t.Fatalf("%s opens %q, %v", got, upstream, err)
			}
		}
	}
}

func TestASegmentWithAQueryKeepsItsOwnLink(t *testing.T) {
	s := linkService(t)
	for _, segment := range []string{"https://a.example/x/1.ts?token=a/b", "https://a.example/x/1.ts?t=1"} {
		link := s.segmentLinks(KindVOD, true)(segment)
		if upstream, err := follow(t, s, link); err != nil || upstream != segment {
			t.Fatalf("%s opens %q, %v", link, upstream, err)
		}
	}
	live := s.segmentLinks(KindLive, false)("https://a.example/x/1.ts")
	if strings.Contains(live, "&n=") || !strings.Contains(live, "m=1") {
		t.Fatalf("live link %s", live)
	}
}

func TestASegmentNameCannotLeaveItsFolder(t *testing.T) {
	s := linkService(t)
	link := strings.TrimSuffix(s.segmentLinks(KindVOD, true)("https://a.example/x/1.mp4"), "1.mp4")
	for _, name := range []string{"", ".", "..", "../2.mp4", "%2e%2e%2f2.mp4", "a/b", "1.mp4?x=1", "1.mp4%23", ".env", "@evil.example"} {
		if upstream, err := follow(t, s, link+name); err == nil {
			t.Errorf("%q opens %s", name, upstream)
		}
	}
	if _, err := follow(t, s, strings.Replace(link, "d=", "d=A", 1)+"1.mp4"); err == nil {
		t.Error("a changed folder was accepted")
	}
}
