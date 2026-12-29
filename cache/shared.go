package cache

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

const (
	chunkBytes = 256 << 10
	// What a body is taken to weigh until its source tells.
	expectedBytes = 3 << 20
)

var (
	// ErrNoRoom means every byte is in use: that reader has to be served without keeping anything.
	ErrNoRoom   = errors.New("cache: no room")
	errTooLarge = errors.New("cache: body too large")
)

// Source is a body to share; its length is zero or less when unknown.
type Source struct {
	Body   io.ReadCloser
	Length int64
}

type SharedConfig struct {
	// MaxBytes bounds everything held: the bodies kept, and those still coming in or going out.
	MaxBytes int64
	// MaxBody is the largest body accepted.
	MaxBody int64
	// Keep is how long a body stays once complete, Timeout how long it may take to come in.
	Keep, Timeout time.Duration
}

// Shared fetches a body once for everyone asking for it, and hands it out while it comes in.
type Shared struct {
	cfg SharedConfig
	now func() time.Time

	mu       sync.Mutex
	used     int64
	order    *list.List
	items    map[string]*Stream
	sweeping bool
	hits     uint64
	misses   uint64
}

func NewShared(cfg SharedConfig) *Shared {
	return &Shared{cfg: cfg, now: time.Now, order: list.New(), items: make(map[string]*Stream)}
}

// Stream is one body, read by any number of readers at their own pace.
type Stream struct {
	owner    *Shared
	key      string
	el       *list.Element
	readers  int
	reserved int64
	length   int64
	chunks   [][]byte
	size     int64
	done     bool
	err      error
	changed  chan struct{}
	expires  time.Time
}

// Open joins the body under key, fetching it when nobody has. The fetch goes on when its first reader leaves. Close
// must follow.
func (c *Shared) Open(ctx context.Context, key string, fetch func(context.Context) (Source, error)) *Stream {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.items[key]; ok {
		c.hits++
		s.readers++
		c.order.MoveToFront(s.el)
		return s
	}
	c.misses++
	s := &Stream{owner: c, key: key, readers: 1, changed: make(chan struct{})}
	if !c.reserve(s, expectedBytes) {
		s.done, s.err = true, ErrNoRoom
		close(s.changed)
		return s
	}
	s.el = c.order.PushFront(s)
	c.items[key] = s
	go c.fill(context.WithoutCancel(ctx), s, fetch)
	return s
}

func (c *Shared) fill(ctx context.Context, s *Stream, fetch func(context.Context) (Source, error)) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	src, err := fetch(ctx)
	if err != nil {
		c.finish(s, err)
		return
	}
	defer src.Body.Close()
	if src.Length > c.cfg.MaxBody {
		c.finish(s, errTooLarge)
		return
	}
	c.announce(s, src.Length)
	for s.length == 0 || s.size < s.length {
		buf, err := c.space(s)
		if err != nil {
			c.finish(s, err)
			return
		}
		n, err := src.Body.Read(buf)
		c.publish(s, n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			c.finish(s, err)
			return
		}
	}
	if s.size < s.length {
		c.finish(s, io.ErrUnexpectedEOF)
		return
	}
	c.finish(s, nil)
}

// announce gives back the room a body will not need.
func (c *Shared) announce(s *Stream, length int64) {
	if length <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s.length = length
	if length < s.reserved {
		c.used += length - s.reserved
		s.reserved = length
	}
}

// space returns where the next bytes go. Only the fetch grows a body, so it reads the size without the lock.
func (c *Shared) space(s *Stream) ([]byte, error) {
	held := int64(0)
	for _, chunk := range s.chunks {
		held += int64(len(chunk))
	}
	if s.size < held {
		last := s.chunks[len(s.chunks)-1]
		return last[int64(len(last))-(held-s.size):], nil
	}
	next := int64(chunkBytes)
	if s.length > 0 {
		next = min(next, s.length-s.size)
	}
	if held+next > c.cfg.MaxBody {
		return nil, errTooLarge
	}
	chunk := make([]byte, next)
	c.mu.Lock()
	defer c.mu.Unlock()
	if held+next > s.reserved {
		c.evict(next)
		c.used += next
		s.reserved += next
	}
	s.chunks = append(s.chunks, chunk)
	return chunk, nil
}

func (c *Shared) publish(s *Stream, n int) {
	if n == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s.size += int64(n)
	s.wake()
}

func (c *Shared) finish(s *Stream, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s.done, s.err = true, err
	if err != nil {
		c.drop(s)
	} else {
		held := int64(0)
		for _, chunk := range s.chunks {
			held += int64(len(chunk))
		}
		c.used += held - s.reserved
		s.reserved, s.length = held, s.size
		s.expires = c.now().Add(c.cfg.Keep)
		c.sweepLater()
	}
	s.wake()
}

func (s *Stream) wake() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// reserve makes room for a new body, or tells that there is none.
func (c *Shared) reserve(s *Stream, need int64) bool {
	c.evict(need)
	if c.used+need > c.cfg.MaxBytes {
		return false
	}
	c.used += need
	s.reserved = need
	return true
}

// evict drops the bodies nobody reads, oldest first, until need fits.
func (c *Shared) evict(need int64) {
	for el := c.order.Back(); el != nil && c.used+need > c.cfg.MaxBytes; {
		s := el.Value.(*Stream)
		el = el.Prev()
		if s.done && s.readers == 0 {
			c.drop(s)
		}
	}
}

func (c *Shared) drop(s *Stream) {
	if c.items[s.key] != s {
		return
	}
	delete(c.items, s.key)
	c.order.Remove(s.el)
	c.used -= s.reserved
}

// sweepLater frees the bodies once nobody watches any more, when no new one comes to push them out.
func (c *Shared) sweepLater() {
	if c.sweeping {
		return
	}
	c.sweeping = true
	time.AfterFunc(c.cfg.Keep, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.sweeping = false
		now := c.now()
		for _, s := range c.items {
			if s.done && s.readers == 0 && !now.Before(s.expires) {
				c.drop(s)
			}
		}
		if len(c.items) > 0 {
			c.sweepLater()
		}
	})
}

func (c *Shared) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{Entries: len(c.items), Bytes: c.used, Hits: c.hits, Misses: c.misses}
}

// Next returns the bytes from offset on, waiting for them, and io.EOF past the last one.
func (s *Stream) Next(ctx context.Context, offset int64) ([]byte, error) {
	for {
		s.owner.mu.Lock()
		data := s.from(offset)
		done, err, changed := s.done, s.err, s.changed
		s.owner.mu.Unlock()
		switch {
		case len(data) > 0:
			return data, nil
		case err != nil:
			return nil, err
		case done:
			return nil, io.EOF
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, fmt.Errorf("cache: %w", ctx.Err())
		}
	}
}

func (s *Stream) from(offset int64) []byte {
	start := int64(0)
	for _, chunk := range s.chunks {
		end := start + int64(len(chunk))
		if offset < end {
			return chunk[offset-start : max(min(end, s.size)-start, offset-start)]
		}
		start = end
	}
	return nil
}

// Length is the size of the whole body, once known.
func (s *Stream) Length() (int64, bool) {
	s.owner.mu.Lock()
	defer s.owner.mu.Unlock()
	return s.length, s.length > 0
}

func (s *Stream) Close() {
	s.owner.mu.Lock()
	defer s.owner.mu.Unlock()
	s.readers--
}
