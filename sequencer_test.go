package ordo

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// testStore wraps a MemoryStore, counts reservations and can intercept them.
type testStore struct {
	MemoryStore
	calls atomic.Int64
	hook  func(ctx context.Context, key string, n int64) (int64, error, bool)
}

func (s *testStore) Reserve(ctx context.Context, key string, n int64) (int64, error) {
	s.calls.Add(1)
	if s.hook != nil {
		if mark, err, ok := s.hook(ctx, key, n); ok {
			return mark, err
		}
	}
	return s.MemoryStore.Reserve(ctx, key, n)
}

func newTestSequencer(t *testing.T, store Store, cfg SequencerConfig) *Sequencer {
	t.Helper()
	s, err := NewSequencer(store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func mustNext(t *testing.T, s *Sequencer, key string) int64 {
	t.Helper()
	seq, err := s.Next(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func TestSequencerConfigValidate(t *testing.T) {
	err := SequencerConfig{Block: -1, MaxKeys: -1}.Validate()
	for _, want := range []string{"invalid sequencer config", "block must not be negative", "max keys must not be negative"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate = %v, want %q", err, want)
		}
	}
	if err := (SequencerConfig{Prefetch: DefaultBlock}).Validate(); err == nil || !strings.Contains(err.Error(), "less than the block of 1000") {
		t.Errorf("prefetch = block: %v", err)
	}
	if err := (SequencerConfig{Block: 10, Prefetch: 9, IdleTimeout: -1, Timeout: -1}).Validate(); err != nil {
		t.Errorf("valid config: %v", err)
	}
	if _, err := NewSequencer(&MemoryStore{}, SequencerConfig{Block: -5}); err == nil {
		t.Error("NewSequencer accepted an invalid config")
	}
	if _, err := NewSequencer(nil, SequencerConfig{}); err == nil {
		t.Error("NewSequencer accepted a nil store")
	}
}

func TestSequencerBlocks(t *testing.T) {
	store := &testStore{}
	s := newTestSequencer(t, store, SequencerConfig{Block: 10, Prefetch: -1})
	for want := int64(1); want <= 25; want++ {
		if got := mustNext(t, s, "room"); got != want {
			t.Fatalf("Next = %d, want %d", got, want)
		}
	}
	if got := mustNext(t, s, "other"); got != 1 {
		t.Errorf("first number of another key = %d, want 1", got)
	}
	if got := store.calls.Load(); got != 4 {
		t.Errorf("%d reservations, want 4", got)
	}
	// A restart resumes after the reserved blocks, skipping the rest of the
	// last one.
	s.Close()
	s = newTestSequencer(t, store, SequencerConfig{Block: 10})
	if got := mustNext(t, s, "room"); got != 31 {
		t.Errorf("after restart Next = %d, want 31", got)
	}
}

func TestSequencerNextN(t *testing.T) {
	s := newTestSequencer(t, &MemoryStore{}, SequencerConfig{Block: 10, Prefetch: -1})
	for _, tc := range []struct{ n, want int64 }{
		{3, 1},   // 1..3
		{7, 4},   // 4..10 fills the block
		{4, 11},  // new block 11..20
		{8, 21},  // 15..20 too few: new block 21..30
		{25, 31}, // larger than a block: block of 25, 31..55
		{1, 56},
	} {
		got, err := s.NextN(t.Context(), "room", tc.n)
		if err != nil || got != tc.want {
			t.Fatalf("NextN(%d) = %d, %v, want %d", tc.n, got, err, tc.want)
		}
	}
	if _, err := s.NextN(t.Context(), "room", 0); err == nil {
		t.Error("NextN(0) succeeded")
	}
}

func TestSequencerPrefetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &testStore{}
		s := newTestSequencer(t, store, SequencerConfig{Block: 10, Prefetch: 3})
		for range 7 {
			mustNext(t, s, "room")
		}
		synctest.Wait()
		if got := store.calls.Load(); got != 2 {
			t.Fatalf("%d reservations after 7 numbers, want 2", got)
		}
		for want := int64(8); want <= 20; want++ {
			if got := mustNext(t, s, "room"); got != want {
				t.Fatalf("Next = %d, want %d", got, want)
			}
		}
		synctest.Wait()
		if got := store.calls.Load(); got != 3 {
			t.Errorf("%d reservations after 20 numbers, want 3", got)
		}
		// A request too large for the spare reserves a block of its size.
		got, err := s.NextN(t.Context(), "room", 15)
		if err != nil || got != 31 {
			t.Errorf("NextN(15) = %d, %v, want 31", got, err)
		}
		// The rest of the old spare, 21..30, is skipped.
		if got := mustNext(t, s, "room"); got != 46 {
			t.Errorf("Next after NextN = %d, want 46", got)
		}
	})
}

func TestSequencerDefaultPrefetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &testStore{}
		s := newTestSequencer(t, store, SequencerConfig{})
		for range DefaultBlock - DefaultBlock/4 - 1 {
			mustNext(t, s, "room")
		}
		synctest.Wait()
		if got := store.calls.Load(); got != 1 {
			t.Fatalf("%d reservations before the threshold, want 1", got)
		}
		mustNext(t, s, "room")
		synctest.Wait()
		if got := store.calls.Load(); got != 2 {
			t.Errorf("%d reservations at the threshold, want 2", got)
		}
	})
}

func TestSequencerSharedReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		store := &testStore{}
		store.hook = func(context.Context, string, int64) (int64, error, bool) {
			<-release
			return 0, nil, false
		}
		s := newTestSequencer(t, store, SequencerConfig{Block: 100, Prefetch: -1})
		const callers = 20
		got := make(chan int64, callers)
		for range callers {
			go func() { got <- mustNext(t, s, "room") }()
		}
		synctest.Wait()
		close(release)
		seen := map[int64]bool{}
		for range callers {
			seen[<-got] = true
		}
		if len(seen) != callers || store.calls.Load() != 1 {
			t.Errorf("%d distinct numbers from %d reservations", len(seen), store.calls.Load())
		}
		for i := int64(1); i <= callers; i++ {
			if !seen[i] {
				t.Errorf("number %d not handed out", i)
			}
		}
	})
}

func TestSequencerCallerCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		store := &testStore{}
		store.hook = func(context.Context, string, int64) (int64, error, bool) {
			<-release
			return 0, nil, false
		}
		s := newTestSequencer(t, store, SequencerConfig{Block: 10, Prefetch: -1})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() {
			_, err := s.Next(ctx, "room")
			done <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled Next = %v", err)
		}
		close(release)
		synctest.Wait()
		// The reservation finished in the background and was kept.
		if got := mustNext(t, s, "room"); got != 1 || store.calls.Load() != 1 {
			t.Errorf("Next = %d after %d reservations, want 1 after 1", got, store.calls.Load())
		}
	})
}

func TestSequencerStoreErrors(t *testing.T) {
	boom := errors.New("database down")
	store := &testStore{}
	store.hook = func(_ context.Context, key string, n int64) (int64, error, bool) {
		switch key {
		case "down":
			return 0, boom, true
		case "truncated":
			return n - 1, nil, true // a block ending below n
		}
		return 0, nil, false
	}
	s := newTestSequencer(t, store, SequencerConfig{Block: 10})
	_, err := s.Next(t.Context(), "down")
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "ordo: reserve") {
		t.Errorf("store error: %v", err)
	}
	if _, err := s.Next(t.Context(), "truncated"); !errors.Is(err, ErrRegressed) {
		t.Errorf("invalid block: %v", err)
	}
	// A store that goes back after a block was installed.
	mustNext(t, s, "reset")
	store.hook = func(_ context.Context, key string, n int64) (int64, error, bool) { return n, nil, true }
	if _, err := s.NextN(t.Context(), "reset", 10); !errors.Is(err, ErrRegressed) {
		t.Errorf("regressed store: %v", err)
	}
}

func TestSequencerTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &testStore{}
		store.hook = func(ctx context.Context, _ string, _ int64) (int64, error, bool) {
			<-ctx.Done()
			return 0, ctx.Err(), true
		}
		s := newTestSequencer(t, store, SequencerConfig{Timeout: time.Second})
		start := time.Now()
		if _, err := s.Next(t.Context(), "room"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Errorf("Next = %v after %v", err, time.Since(start))
		}
	})
}

func TestSequencerMaxKeys(t *testing.T) {
	s := newTestSequencer(t, &MemoryStore{}, SequencerConfig{Block: 10, MaxKeys: 1})
	mustNext(t, s, "a")
	mustNext(t, s, "b")
	if got := s.Len(); got != 1 {
		t.Errorf("Len = %d, want 1", got)
	}
	if got := mustNext(t, s, "a"); got != 11 {
		t.Errorf("Next after eviction = %d, want 11", got)
	}
	s = newTestSequencer(t, &MemoryStore{}, SequencerConfig{MaxKeys: 1000})
	for i := range 5000 {
		mustNext(t, s, fmt.Sprint(i))
	}
	if got := s.Len(); got > 1000 {
		t.Errorf("Len = %d, want at most 1000", got)
	}
}

func TestSequencerIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSequencer(t, &MemoryStore{}, SequencerConfig{Block: 10, IdleTimeout: time.Minute})
		mustNext(t, s, "old")
		time.Sleep(50 * time.Second)
		mustNext(t, s, "recent")
		time.Sleep(20 * time.Second)
		mustNext(t, s, "new") // sweeps the shard: "old" is idle, "recent" is not
		if got := mustNext(t, s, "recent"); got != 2 {
			t.Errorf("recent key Next = %d, want 2", got)
		}
		if got := mustNext(t, s, "old"); got != 11 {
			t.Errorf("idle key Next = %d, want 11", got)
		}
	})
}

func TestSequencerForget(t *testing.T) {
	s := newTestSequencer(t, &MemoryStore{}, SequencerConfig{Block: 10})
	mustNext(t, s, "room")
	s.Forget("room")
	s.Forget("unknown")
	if got := mustNext(t, s, "room"); got != 11 {
		t.Errorf("Next after Forget = %d, want 11", got)
	}
}

func TestSequencerForgetDuringReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		store := &testStore{}
		store.hook = func(context.Context, string, int64) (int64, error, bool) {
			if store.calls.Load() == 1 {
				<-release
			}
			return 0, nil, false
		}
		s := newTestSequencer(t, store, SequencerConfig{Block: 10, Prefetch: -1})
		got := make(chan int64)
		go func() { got <- mustNext(t, s, "room") }()
		synctest.Wait()
		s.Forget("room") // the block in flight was reserved for the old owner
		close(release)
		if n := <-got; n != 11 || store.calls.Load() != 2 {
			t.Errorf("Next = %d after %d reservations, want 11 after 2", n, store.calls.Load())
		}
	})
}

func TestSequencerClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &testStore{}
		store.hook = func(ctx context.Context, key string, _ int64) (int64, error, bool) {
			if key == "slow" {
				<-ctx.Done()
				return 0, ctx.Err(), true
			}
			return 0, nil, false
		}
		s, err := NewSequencer(store, SequencerConfig{Block: 10, Prefetch: 9})
		if err != nil {
			t.Fatal(err)
		}
		mustNext(t, s, "room")
		synctest.Wait()
		done := make(chan error)
		go func() {
			_, err := s.Next(context.Background(), "slow")
			done <- err
		}()
		synctest.Wait()
		s.Close()
		s.Close()
		if err := <-done; !errors.Is(err, ErrClosed) {
			t.Errorf("Next interrupted by Close = %v", err)
		}
		if _, err := s.Next(t.Context(), "room"); !errors.Is(err, ErrClosed) {
			t.Errorf("Next after Close = %v", err)
		}
		if s.Len() != 0 {
			t.Errorf("Len after Close = %d", s.Len())
		}
		// A prefetch requested while closing is skipped.
		seg := &segment{key: "late"}
		s.prefetchBlock(seg)
	})
}

// TestSequencerConcurrent checks that numbers are unique per key and
// increase within each goroutine while keys are evicted and refilled.
func TestSequencerConcurrent(t *testing.T) {
	store := &MemoryStore{}
	s := newTestSequencer(t, store, SequencerConfig{Block: 7, Prefetch: 3, MaxKeys: 2})
	keys := []string{"a", "b", "c", "d"}
	const workers, each = 8, 500
	var mu sync.Mutex
	seen := map[string]map[int64]bool{}
	for _, k := range keys {
		seen[k] = map[int64]bool{}
	}
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			last := map[string]int64{}
			for i := range each {
				key := keys[(w+i)%len(keys)]
				n, err := s.NextN(t.Context(), key, int64(1+i%3))
				if err != nil {
					t.Error(err)
					return
				}
				if n <= last[key] {
					t.Errorf("key %s: %d after %d", key, n, last[key])
				}
				last[key] = n + int64(i%3)
				mu.Lock()
				for j := range int64(1 + i%3) {
					if seen[key][n+j] {
						t.Errorf("key %s: duplicate %d", key, n+j)
					}
					seen[key][n+j] = true
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
}

func TestMemoryStore(t *testing.T) {
	var m MemoryStore
	if got, err := m.Reserve(t.Context(), "k", 5); got != 5 || err != nil {
		t.Errorf("Reserve = %d, %v", got, err)
	}
	if _, err := m.Reserve(t.Context(), "k", 0); err == nil {
		t.Error("Reserve(0) succeeded")
	}
	if _, err := m.Reserve(t.Context(), "k", math.MaxInt64-4); !errors.Is(err, ErrOverflow) {
		t.Errorf("overflow: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.Reserve(ctx, "k", 1); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}
