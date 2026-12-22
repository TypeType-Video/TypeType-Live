package cache

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const mib = 1 << 20

func newShared(maxBytes int64) *Shared {
	return NewShared(SharedConfig{MaxBytes: maxBytes, MaxBody: 8 * mib, Keep: 12 * time.Second, Timeout: 30 * time.Second})
}

func whole(body []byte) func(context.Context) (Source, error) {
	return func(context.Context) (Source, error) {
		return Source{Body: io.NopCloser(bytes.NewReader(body)), Length: int64(len(body))}, nil
	}
}

func read(t *testing.T, s *Stream) ([]byte, error) {
	t.Helper()
	var out []byte
	for {
		data, err := s.Next(t.Context(), int64(len(out)))
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, data...)
	}
}

func TestSharedFetchesOnceForEveryReader(t *testing.T) {
	c := newShared(48 * mib)
	body := bytes.Repeat([]byte("segment "), 90_000)
	var fetches atomic.Int32
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			s := c.Open(t.Context(), "a", func(ctx context.Context) (Source, error) {
				fetches.Add(1)
				return whole(body)(ctx)
			})
			defer s.Close()
			if got, err := read(t, s); err != nil || !bytes.Equal(got, body) {
				t.Errorf("read %d of %d bytes: %v", len(got), len(body), err)
			}
		})
	}
	wg.Wait()
	if fetches.Load() != 1 {
		t.Fatalf("%d fetches, want 1", fetches.Load())
	}
	if used := c.Stats().Bytes; used != int64(len(body)) {
		t.Fatalf("%d bytes counted for a body of %d", used, len(body))
	}
}

func TestSharedHandsOutABodyWhileItComesIn(t *testing.T) {
	c := newShared(48 * mib)
	in, out := io.Pipe()
	s := c.Open(t.Context(), "live", func(context.Context) (Source, error) { return Source{Body: in, Length: -1}, nil })
	defer s.Close()
	_, _ = out.Write([]byte("first"))
	if data, err := s.Next(t.Context(), 0); err != nil || string(data) != "first" {
		t.Fatalf("got %q, %v before the end", data, err)
	}
	if _, known := s.Length(); known {
		t.Fatal("length known before the end")
	}
	_, _ = out.Write([]byte(" second"))
	_ = out.Close()
	if got, err := read(t, s); err != nil || string(got) != "first second" {
		t.Fatalf("got %q, %v", got, err)
	}
	if used := c.Stats().Bytes; used != chunkBytes {
		t.Fatalf("%d bytes counted", used)
	}
}

func TestSharedNeverDropsWhatIsBeingRead(t *testing.T) {
	c := newShared(expectedBytes)
	body := make([]byte, 2*mib)
	first := c.Open(t.Context(), "a", whole(body))
	if _, err := read(t, first); err != nil {
		t.Fatal(err)
	}
	refused := c.Open(t.Context(), "b", whole(body))
	if _, err := refused.Next(t.Context(), 0); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("got %v while everything was in use", err)
	}
	refused.Close()
	first.Close()
	second := c.Open(t.Context(), "b", whole(body))
	defer second.Close()
	if got, err := read(t, second); err != nil || len(got) != len(body) {
		t.Fatalf("read %d bytes, %v, once the first one was free", len(got), err)
	}
	if stats := c.Stats(); stats.Entries != 1 || stats.Bytes != int64(len(body)) {
		t.Fatalf("stats %+v", stats)
	}
}

func TestSharedTellsReadersOfABrokenBodyAndForgetsIt(t *testing.T) {
	c := newShared(48 * mib)
	broken := errors.New("broken")
	in, out := io.Pipe()
	s := c.Open(t.Context(), "a", func(context.Context) (Source, error) { return Source{Body: in, Length: 100}, nil })
	_, _ = out.Write([]byte("half"))
	_ = out.CloseWithError(broken)
	if got, err := read(t, s); !errors.Is(err, broken) || string(got) != "half" {
		t.Fatalf("got %q, %v", got, err)
	}
	s.Close()
	if stats := c.Stats(); stats.Entries != 0 || stats.Bytes != 0 {
		t.Fatalf("stats %+v", stats)
	}
	again := c.Open(t.Context(), "a", whole([]byte("fine")))
	defer again.Close()
	if got, err := read(t, again); err != nil || string(got) != "fine" {
		t.Fatalf("got %q, %v on a second try", got, err)
	}
}

func TestSharedKeepsFetchingAfterItsFirstReaderLeaves(t *testing.T) {
	c := newShared(48 * mib)
	in, out := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	first := c.Open(ctx, "a", func(context.Context) (Source, error) { return Source{Body: in}, nil })
	second := c.Open(t.Context(), "a", nil)
	defer second.Close()
	cancel()
	if _, err := first.Next(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v for a reader that left", err)
	}
	first.Close()
	_, _ = out.Write([]byte("whole"))
	_ = out.Close()
	if got, err := read(t, second); err != nil || string(got) != "whole" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSharedFreesEverythingOnceNobodyWatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newShared(48 * mib)
		idle := c.Open(t.Context(), "idle", whole(make([]byte, mib)))
		if _, err := read(t, idle); err != nil {
			t.Fatal(err)
		}
		idle.Close()
		busy := c.Open(t.Context(), "busy", whole(make([]byte, mib)))
		if _, err := read(t, busy); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if stats := c.Stats(); stats.Entries != 1 || stats.Bytes != mib {
			t.Fatalf("stats %+v while one body is still read", stats)
		}
		busy.Close()
		time.Sleep(15 * time.Second)
		synctest.Wait()
		if stats := c.Stats(); stats.Entries != 0 || stats.Bytes != 0 {
			t.Fatalf("stats %+v once nobody watches", stats)
		}
	})
}
