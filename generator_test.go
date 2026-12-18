package ordo

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// bubbleEpoch precedes the clock of a synctest bubble, which starts in 2000.
var bubbleEpoch = time.Date(1990, time.January, 1, 0, 0, 0, 0, time.UTC)

func newTestGenerator(t *testing.T, cfg GeneratorConfig) *Generator {
	t.Helper()
	g, err := NewGenerator(t.Context(), StaticNode(5), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestLayoutDefaults(t *testing.T) {
	var l Layout
	if err := l.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := l.MaxNode(); got != 1023 {
		t.Errorf("MaxNode = %d, want 1023", got)
	}
	if got := l.MaxSeq(); got != 4095 {
		t.Errorf("MaxSeq = %d, want 4095", got)
	}
	if got := l.End(); got.Year() != 2095 {
		t.Errorf("End = %v, want a time in 2095", got)
	}
	custom := Layout{Epoch: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NodeBits: 4, SeqBits: 20}
	if got := custom.MaxNode(); got != 15 {
		t.Errorf("MaxNode = %d, want 15", got)
	}
	if got := custom.End(); got.Year() < 2020+17 {
		t.Errorf("End = %v, want at least 17 years after the epoch", got)
	}
}

func TestLayoutValidate(t *testing.T) {
	for _, tc := range []struct {
		layout Layout
		want   string
	}{
		{Layout{NodeBits: -1}, "node bits must not be negative"},
		{Layout{SeqBits: -2}, "seq bits must not be negative"},
		{Layout{NodeBits: 13, SeqBits: 12}, "must total at most 24, got 25"},
	} {
		err := tc.layout.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Validate(%+v) = %v, want %q", tc.layout, err, tc.want)
		}
	}
	if err := (Layout{NodeBits: 12, SeqBits: 12}).Validate(); err != nil {
		t.Errorf("24 bits: %v", err)
	}
}

func TestLayoutDecomposeFirstAt(t *testing.T) {
	l := Layout{NodeBits: 5, SeqBits: 7}
	at := DefaultEpoch.Add(90 * time.Minute)
	id := l.FirstAt(at) | 17<<7 | 99
	p := l.Decompose(id)
	if !p.Time.Equal(at) || p.Node != 17 || p.Seq != 99 || p.Time.Location() != time.UTC {
		t.Fatalf("Decompose = %+v", p)
	}
	if got := l.FirstAt(DefaultEpoch.Add(-time.Millisecond)); got != 0 {
		t.Errorf("FirstAt before epoch = %d, want 0", got)
	}
	if got := l.FirstAt(l.End().Add(time.Millisecond)); got != math.MaxInt64 {
		t.Errorf("FirstAt after end = %d, want MaxInt64", got)
	}
	if got := l.Decompose(l.FirstAt(l.End())).Time; !got.Equal(l.End()) {
		t.Errorf("Decompose(FirstAt(End)) = %v, want %v", got, l.End())
	}
}

func TestGeneratorConfigValidate(t *testing.T) {
	err := GeneratorConfig{Layout: Layout{NodeBits: -1}, Clock: 7, MaxClockWait: -1}.Validate()
	for _, want := range []string{"invalid generator config", "node bits", "unknown clock policy 7", "max clock wait"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate = %v, want %q", err, want)
		}
	}
	if _, err := NewGenerator(t.Context(), StaticNode(1), GeneratorConfig{Clock: 9}); err == nil {
		t.Error("NewGenerator accepted an invalid config")
	}
}

func TestClockPolicyString(t *testing.T) {
	for p, want := range map[ClockPolicy]string{ClockWait: "wait", ClockFail: "fail", 3: "ClockPolicy(3)"} {
		if got := p.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}

func TestNewGeneratorNodeSource(t *testing.T) {
	ctx := t.Context()
	if _, err := NewGenerator(ctx, nil, GeneratorConfig{}); err == nil {
		t.Error("nil source accepted")
	}
	if _, err := NewGenerator(ctx, StaticNode(1024), GeneratorConfig{}); err == nil || !strings.Contains(err.Error(), "outside [0, 1023]") {
		t.Errorf("node 1024: %v", err)
	}
	if _, err := NewGenerator(ctx, StaticNode(-1), GeneratorConfig{}); err == nil {
		t.Error("node -1 accepted")
	}
	boom := errors.New("lease store down")
	_, err := NewGenerator(ctx, func(context.Context, int64) (Lease, error) { return Lease{}, boom }, GeneratorConfig{})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "acquire node") {
		t.Errorf("failing source: %v", err)
	}
	released := 0
	bad := func(_ context.Context, maxNode int64) (Lease, error) {
		return Lease{Node: maxNode + 1, Release: func(context.Context) error { released++; return boom }}, nil
	}
	_, err = NewGenerator(ctx, bad, GeneratorConfig{})
	if err == nil || !errors.Is(err, boom) || released != 1 {
		t.Errorf("out-of-range lease: err %v, released %d times", err, released)
	}
	g := newTestGenerator(t, GeneratorConfig{Layout: Layout{NodeBits: 3}})
	if g.Node() != 5 || g.Layout().NodeBits != 3 || g.Layout().SeqBits != DefaultSeqBits || !g.Layout().Epoch.Equal(DefaultEpoch) {
		t.Errorf("Node %d, Layout %+v", g.Node(), g.Layout())
	}
}

func TestGeneratorNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newTestGenerator(t, GeneratorConfig{Layout: Layout{Epoch: bubbleEpoch, SeqBits: 2}})
		start := time.Now().Truncate(time.Millisecond)
		var prev int64 = -1
		for i := range 10 {
			id, err := g.Next()
			if err != nil {
				t.Fatal(err)
			}
			if id <= prev {
				t.Fatalf("ID %d after %d", id, prev)
			}
			prev = id
			p := g.Layout().Decompose(id)
			// Four IDs per millisecond: the fifth waits for the next one.
			wantTime := start.Add(time.Duration(i/4) * time.Millisecond)
			if p.Node != 5 || p.Seq != int64(i%4) || !p.Time.Equal(wantTime) {
				t.Fatalf("ID %d = %+v, want seq %d at %v", i, p, i%4, wantTime)
			}
		}
	})
}

func TestGeneratorConcurrent(t *testing.T) {
	g := newTestGenerator(t, GeneratorConfig{})
	const workers, each = 8, 2000
	ids := make([][]int64, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for range each {
				id, err := g.Next()
				if err != nil {
					t.Error(err)
					return
				}
				ids[w] = append(ids[w], id)
			}
		})
	}
	wg.Wait()
	seen := make(map[int64]bool, workers*each)
	for _, list := range ids {
		for i, id := range list {
			if seen[id] {
				t.Fatalf("duplicate ID %d", id)
			}
			seen[id] = true
			if i > 0 && id <= list[i-1] {
				t.Fatalf("ID %d after %d in one goroutine", id, list[i-1])
			}
		}
	}
}

// skewClock returns a clock that reads offset away from the real one.
func skewClock(offset *time.Duration) func() time.Time {
	return func() time.Time { return time.Now().Add(*offset) }
}

func TestGeneratorClockBackward(t *testing.T) {
	t.Run("wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newTestGenerator(t, GeneratorConfig{Layout: Layout{Epoch: bubbleEpoch}, MaxClockWait: 50 * time.Millisecond})
			var offset time.Duration
			g.now = skewClock(&offset)
			first, _ := g.Next()
			offset = -30 * time.Millisecond
			before := time.Now()
			second, err := g.Next()
			if err != nil {
				t.Fatal(err)
			}
			if second <= first {
				t.Fatalf("ID %d after %d", second, first)
			}
			if waited := time.Since(before); waited != 30*time.Millisecond {
				t.Errorf("waited %v, want 30ms", waited)
			}
			offset = -time.Second
			if _, err := g.Next(); !errors.Is(err, ErrClockBackward) || !strings.Contains(err.Error(), "backwards") {
				t.Errorf("step beyond MaxClockWait: %v", err)
			}
		})
	})
	t.Run("fail", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newTestGenerator(t, GeneratorConfig{Layout: Layout{Epoch: bubbleEpoch}, Clock: ClockFail})
			var offset time.Duration
			g.now = skewClock(&offset)
			if _, err := g.Next(); err != nil {
				t.Fatal(err)
			}
			offset = -time.Millisecond
			if _, err := g.Next(); !errors.Is(err, ErrClockBackward) {
				t.Errorf("Next = %v, want ErrClockBackward", err)
			}
			time.Sleep(time.Millisecond)
			if _, err := g.Next(); err != nil {
				t.Errorf("after the clock caught up: %v", err)
			}
		})
	})
}

func TestGeneratorWaitDoesNotHoldLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newTestGenerator(t, GeneratorConfig{Layout: Layout{Epoch: bubbleEpoch}, MaxClockWait: 50 * time.Millisecond})
		var offset time.Duration
		g.now = skewClock(&offset)
		if _, err := g.Next(); err != nil {
			t.Fatal(err)
		}
		offset = -30 * time.Millisecond
		errc := make(chan error, 1)
		go func() {
			_, err := g.Next()
			errc <- err
		}()
		synctest.Wait() // Next is waiting out the backward step
		start := time.Now()
		if err := g.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(start); waited != 0 {
			t.Errorf("Close waited %v behind a waiting Next", waited)
		}
		if err := <-errc; !errors.Is(err, ErrClosed) {
			t.Errorf("Next closed during its wait = %v, want ErrClosed", err)
		}
	})
}

func TestGeneratorTimeRange(t *testing.T) {
	g := newTestGenerator(t, GeneratorConfig{Layout: Layout{Epoch: time.Now().Add(time.Hour)}})
	if _, err := g.Next(); !errors.Is(err, ErrTimeRange) {
		t.Errorf("before epoch: %v", err)
	}
	g = newTestGenerator(t, GeneratorConfig{})
	g.now = func() time.Time { return g.Layout().End().Add(time.Millisecond) }
	if _, err := g.Next(); !errors.Is(err, ErrTimeRange) {
		t.Errorf("after end: %v", err)
	}
}

func TestGeneratorLease(t *testing.T) {
	done := make(chan struct{})
	released := 0
	boom := errors.New("release failed")
	src := func(context.Context, int64) (Lease, error) {
		return Lease{Node: 9, Done: done, Release: func(context.Context) error { released++; return boom }}, nil
	}
	g, err := NewGenerator(t.Context(), src, GeneratorConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Next(); err != nil {
		t.Fatal(err)
	}
	close(done)
	if _, err := g.Next(); !errors.Is(err, ErrNodeLost) {
		t.Errorf("after the lease ended: %v", err)
	}
	if err := g.Close(t.Context()); !errors.Is(err, boom) {
		t.Errorf("Close = %v, want the release error", err)
	}
	if err := g.Close(t.Context()); err != nil || released != 1 {
		t.Errorf("second Close = %v, released %d times", err, released)
	}
	if _, err := g.Next(); !errors.Is(err, ErrClosed) {
		t.Errorf("after Close: %v", err)
	}
	static := newTestGenerator(t, GeneratorConfig{})
	if err := static.Close(t.Context()); err != nil {
		t.Errorf("Close without Release = %v", err)
	}
}
