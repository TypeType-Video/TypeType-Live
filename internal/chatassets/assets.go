package chatassets

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/TypeType-Video/TypeType-Live/cache"
	"github.com/TypeType-Video/TypeType-Live/emotes"
	"github.com/TypeType-Video/TypeType-Live/twitch"
)

type Badge struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	URL2x string `json:"url2x,omitempty"`
}

type Assets struct {
	ChannelID string           `json:"channelId,omitempty"`
	Badges    map[string]Badge `json:"badges"`
	Emotes    []emotes.Emote   `json:"emotes"`
}

type Twitch interface {
	Channel(ctx context.Context, login string) (twitch.Channel, error)
	GlobalBadges(ctx context.Context) ([]twitch.Badge, error)
	ChannelBadges(ctx context.Context, login string) ([]twitch.Badge, error)
}

type Emotes interface {
	Global(ctx context.Context) ([]emotes.Emote, error)
	Channel(ctx context.Context, channelID string) ([]emotes.Emote, error)
}

type entry struct {
	assets   Assets
	complete bool
	expires  time.Time
}

// loader answers the assets, and whether every source did.
type loader func(context.Context) (assets Assets, complete bool, err error)

type Service struct {
	twitch     Twitch
	emotes     Emotes
	Now        func() time.Time
	GlobalTTL  time.Duration
	ChannelTTL time.Duration
	RetryTTL   time.Duration
	// StaleFor is how long expired assets are still served while new ones load: they hardly change, and a chat
	// without its emotes for two seconds is worse than one with those of an hour ago.
	StaleFor time.Duration

	mu      sync.Mutex
	entries map[string]entry
	group   cache.Group[Assets]
}

const (
	globalKey  = "\x00global"
	maxEntries = 64
)

func New(tw Twitch, em Emotes) *Service {
	return &Service{
		twitch:     tw,
		emotes:     em,
		Now:        time.Now,
		GlobalTTL:  time.Hour,
		ChannelTTL: 10 * time.Minute,
		RetryTTL:   time.Minute,
		StaleFor:   6 * time.Hour,
		entries:    make(map[string]entry),
	}
}

func (s *Service) Global(ctx context.Context) (Assets, error) {
	return s.cached(ctx, globalKey, s.GlobalTTL, func(ctx context.Context) (Assets, bool, error) {
		badges, list, complete := both(ctx, s.twitch.GlobalBadges, s.emotes.Global)
		return build("", badges, list), complete, nil
	})
}

func (s *Service) Channel(ctx context.Context, login string) (Assets, error) {
	return s.cached(ctx, login, s.ChannelTTL, func(ctx context.Context) (Assets, bool, error) {
		var ch twitch.Channel
		var err error
		badges, list, complete := both(ctx,
			func(ctx context.Context) ([]twitch.Badge, error) { return s.twitch.ChannelBadges(ctx, login) },
			func(ctx context.Context) ([]emotes.Emote, error) {
				if ch, err = s.twitch.Channel(ctx, login); err != nil {
					return nil, err
				}
				return s.emotes.Channel(ctx, ch.ID)
			})
		return build(ch.ID, badges, list), complete, err
	})
}

// both asks for the badges and the emotes at the same time.
func both(ctx context.Context, badges func(context.Context) ([]twitch.Badge, error), list func(context.Context) ([]emotes.Emote, error)) ([]twitch.Badge, []emotes.Emote, bool) {
	var b []twitch.Badge
	var badgeErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		b, badgeErr = badges(ctx)
	}()
	e, emoteErr := list(ctx)
	<-done
	err := errors.Join(badgeErr, emoteErr)
	if err != nil {
		slog.Debug("chat assets partial", "error", err)
	}
	return b, e, err == nil
}

func (s *Service) cached(ctx context.Context, key string, ttl time.Duration, load loader) (Assets, error) {
	s.mu.Lock()
	e, ok := s.entries[key]
	s.mu.Unlock()
	now := s.Now()
	if ok && now.Before(e.expires) {
		return e.assets, nil
	}
	if ok && now.Before(e.expires.Add(s.StaleFor)) {
		go func() { _, _ = s.refresh(context.WithoutCancel(ctx), key, ttl, load) }()
		return e.assets, nil
	}
	return s.refresh(ctx, key, ttl, load)
}

// refresh loads the assets once for every caller. When a source is down, the last complete ones stay.
func (s *Service) refresh(ctx context.Context, key string, ttl time.Duration, load loader) (Assets, error) {
	return s.group.Do(ctx, key, func(ctx context.Context) (Assets, error) {
		assets, complete, err := load(ctx)
		if err != nil {
			return Assets{}, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if !complete {
			ttl = s.RetryTTL
			if last, ok := s.entries[key]; ok && last.complete && s.Now().Before(last.expires.Add(s.StaleFor)) {
				assets, complete = last.assets, true
			}
		}
		s.prune()
		s.entries[key] = entry{assets: assets, complete: complete, expires: s.Now().Add(ttl)}
		return assets, nil
	})
}

// prune forgets what is too old to serve and, past maxEntries, what expired first.
func (s *Service) prune() {
	now := s.Now()
	var first string
	for key, e := range s.entries {
		if now.After(e.expires.Add(s.StaleFor)) {
			delete(s.entries, key)
		} else if key != globalKey && (first == "" || e.expires.Before(s.entries[first].expires)) {
			first = key
		}
	}
	if len(s.entries) >= maxEntries {
		delete(s.entries, first)
	}
}

func build(channelID string, badges []twitch.Badge, list []emotes.Emote) Assets {
	out := Assets{ChannelID: channelID, Badges: make(map[string]Badge, len(badges)), Emotes: make([]emotes.Emote, 0, len(list))}
	for _, b := range badges {
		out.Badges[b.SetID+"/"+b.Version] = Badge{Title: b.Title, URL: b.URL, URL2x: b.URL2x}
	}
	seen := make(map[string]bool, len(list))
	for _, e := range list {
		if !seen[e.Name] {
			seen[e.Name] = true
			out.Emotes = append(out.Emotes, e)
		}
	}
	return out
}
