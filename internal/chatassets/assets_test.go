package chatassets

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TypeType-Video/TypeType-Live/emotes"
	"github.com/TypeType-Video/TypeType-Live/twitch"
)

type fakeTwitch struct {
	badgeCalls atomic.Int64
	hold       chan struct{}
}

func (f *fakeTwitch) Channel(_ context.Context, login string) (twitch.Channel, error) {
	if login == "missing" {
		return twitch.Channel{}, twitch.ErrNotFound
	}
	return twitch.Channel{User: twitch.User{ID: "42", Login: login}}, nil
}

func (f *fakeTwitch) GlobalBadges(context.Context) ([]twitch.Badge, error) {
	return []twitch.Badge{{SetID: "moderator", Version: "1", Title: "Moderator", URL: "https://static-cdn.jtvnw.net/m"}}, nil
}

func (f *fakeTwitch) ChannelBadges(context.Context, string) ([]twitch.Badge, error) {
	if f.hold != nil {
		<-f.hold
	}
	f.badgeCalls.Add(1)
	return []twitch.Badge{{SetID: "subscriber", Version: "3", Title: "3-Month Subscriber", URL: "https://static-cdn.jtvnw.net/s"}}, nil
}

type fakeEmotes struct{ fail bool }

func (f fakeEmotes) Global(context.Context) ([]emotes.Emote, error) {
	return []emotes.Emote{{Name: "KEKW", Provider: "ffz"}}, nil
}

func (f fakeEmotes) Channel(context.Context, string) ([]emotes.Emote, error) {
	list := []emotes.Emote{{Name: "KEKW", Provider: "7tv"}, {Name: "KEKW", Provider: "bttv"}, {Name: "peepoHey", Provider: "7tv"}}
	if f.fail {
		return list[:1], errors.New("bttv down")
	}
	return list, nil
}

func TestChannelAssetsAreCachedAndDeduped(t *testing.T) {
	tw := &fakeTwitch{}
	s := New(tw, fakeEmotes{})
	for range 3 {
		assets, err := s.Channel(context.Background(), "chan")
		if err != nil {
			t.Fatal(err)
		}
		if assets.ChannelID != "42" || len(assets.Emotes) != 2 || assets.Emotes[0].Provider != "7tv" {
			t.Fatalf("assets %+v", assets)
		}
		if assets.Badges["subscriber/3"].Title != "3-Month Subscriber" {
			t.Fatalf("badges %+v", assets.Badges)
		}
	}
	if tw.badgeCalls.Load() != 1 {
		t.Fatalf("badge calls %d", tw.badgeCalls.Load())
	}
}

func TestPartialFailureRetriesSooner(t *testing.T) {
	tw := &fakeTwitch{}
	s := New(tw, fakeEmotes{fail: true})
	now := time.Unix(1000, 0)
	s.Now = func() time.Time { return now }
	if _, err := s.Channel(context.Background(), "chan"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := s.Channel(context.Background(), "chan"); err != nil {
		t.Fatal(err)
	}
	waitForCalls(t, tw, 2)
}

func waitForCalls(t *testing.T, tw *fakeTwitch, want int64) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); tw.badgeCalls.Load() != want; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("badge calls %d, want %d", tw.badgeCalls.Load(), want)
		}
	}
}

func TestExpiredAssetsAreServedWhileNewOnesLoad(t *testing.T) {
	tw, em := &fakeTwitch{}, &fakeEmotes{}
	s := New(tw, em)
	var now atomic.Int64
	s.Now = func() time.Time { return time.Unix(now.Load(), 0) }
	full, err := s.Channel(context.Background(), "chan")
	if err != nil {
		t.Fatal(err)
	}
	em.fail = true
	now.Add(int64(time.Hour / time.Second))
	held := make(chan struct{})
	tw.hold = held
	if got, err := s.Channel(context.Background(), "chan"); err != nil || len(got.Emotes) != len(full.Emotes) {
		t.Fatalf("expired assets were not served at once: %+v, %v", got, err)
	}
	close(held)
	waitForCalls(t, tw, 2)
	for deadline := time.Now().Add(2 * time.Second); !s.fresh("chan"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the assets were not refreshed")
		}
	}
	now.Add(int64(s.RetryTTL/time.Second) / 2)
	if got, _ := s.Channel(context.Background(), "chan"); len(got.Emotes) != len(full.Emotes) {
		t.Fatalf("a source that is down took its emotes away: %+v", got)
	}
	now.Add(int64(24 * time.Hour / time.Second))
	if got, _ := s.Channel(context.Background(), "chan"); len(got.Emotes) != 1 {
		t.Fatalf("assets of the day before were served: %+v", got)
	}
}

func (s *Service) fresh(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Now().Before(s.entries[key].expires)
}

func TestOnlySoManyChannelsAreKept(t *testing.T) {
	s := New(&fakeTwitch{}, fakeEmotes{})
	if _, err := s.Global(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := range 2 * maxEntries {
		if _, err := s.Channel(context.Background(), "chan"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := s.entries[globalKey]; !ok || len(s.entries) > maxEntries {
		t.Fatalf("%d entries kept, global kept %v", len(s.entries), ok)
	}
}

func TestMissingChannelIsAnError(t *testing.T) {
	if _, err := New(&fakeTwitch{}, fakeEmotes{}).Channel(context.Background(), "missing"); !errors.Is(err, twitch.ErrNotFound) {
		t.Fatalf("err %v", err)
	}
}
