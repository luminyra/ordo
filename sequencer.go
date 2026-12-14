package ordo

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"log/slog"
	"math"
	"math/bits"
	"sync"
	"sync/atomic"
	"time"

	"github.com/luminyra/conc"
	"github.com/luminyra/errs"
)

// Default values used by [SequencerConfig] for fields left at zero.
const (
	DefaultBlock          = 1000
	DefaultMaxKeys        = 100_000
	DefaultIdleTimeout    = 10 * time.Minute
	DefaultReserveTimeout = 5 * time.Second
)

// Store durably reserves blocks of sequence numbers. Each key has a
// high-water mark that starts at zero. Reserve atomically adds n to the mark
// of key and returns the new mark: the caller owns the block
// (mark-n, mark]. The mark must never decrease, including across restarts
// and between processes sharing the store, or sequence numbers repeat.
//
// Reserve maps to an atomic add: an SQL upsert with RETURNING, Redis
// INCRBY, a NATS 2.12 counter, or a compare-and-swap loop on a NATS KV
// revision. It must be safe for concurrent use. n is at least 1.
type Store interface {
	Reserve(ctx context.Context, key string, n int64) (int64, error)
}

// SequencerConfig configures a [Sequencer]. The zero value is valid:
// blocks of 1,000, prefetched when 250 remain, at most about 100,000 cached
// keys, evicted after ten idle minutes, and five seconds per reservation.
type SequencerConfig struct {
	// Block is how many sequence numbers one reservation takes from the
	// store. Larger blocks mean fewer store writes and larger gaps after a
	// restart or eviction. Zero means DefaultBlock. It must not be negative.
	Block int64

	// Prefetch is how many numbers may remain in a key's block before the
	// next block is reserved in the background, so that busy keys do not
	// wait for the store. It must be less than Block. Zero means a quarter
	// of Block. A negative value turns prefetching off.
	Prefetch int64

	// MaxKeys bounds the number of keys whose blocks are kept in memory.
	// When it is reached, adding a key evicts the least recently used of a
	// few sampled keys. The bound is approximate: keys are spread over
	// shards that each hold a share. Zero means DefaultMaxKeys. It must not
	// be negative.
	MaxKeys int

	// IdleTimeout evicts keys unused for that long. Idle keys are swept
	// when a new key is added, at most once per IdleTimeout. Zero means
	// DefaultIdleTimeout. A negative value keeps keys until MaxKeys forces
	// them out.
	IdleTimeout time.Duration

	// Timeout bounds each call to Store.Reserve. Zero means
	// DefaultReserveTimeout. A negative value sets no bound.
	Timeout time.Duration
}

// Validate reports invalid settings without creating a Sequencer. A zero
// SequencerConfig is valid. NewSequencer checks the same.
func (cfg SequencerConfig) Validate() error {
	var errs []error
	if cfg.Block < 0 {
		errs = append(errs, fmt.Errorf("block must not be negative, got %d", cfg.Block))
	}
	if block := cmpOr(cfg.Block, DefaultBlock); cfg.Block >= 0 && cfg.Prefetch >= block {
		errs = append(errs, fmt.Errorf("prefetch must be less than the block of %d, got %d", block, cfg.Prefetch))
	}
	if cfg.MaxKeys < 0 {
		errs = append(errs, fmt.Errorf("max keys must not be negative, got %d", cfg.MaxKeys))
	}
	if len(errs) > 0 {
		return fmt.Errorf("ordo: invalid sequencer config: %w", errors.Join(errs...))
	}
	return nil
}

func cmpOr[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

const (
	maxShards   = 64
	evictSample = 8
)

// Sequencer hands out strictly increasing int64 sequence numbers per key,
// such as the message sequence of a chat conversation. The first number of
// a new key is 1. It reserves a block of numbers from a [Store] and serves
// them from memory, so most calls take no I/O. Concurrent callers that need
// a new block for the same key share one reservation.
//
// Numbers are unique per key across every Sequencer sharing the store,
// including after restarts, but not contiguous: the unused rest of a block
// is lost when its key is evicted or the process stops. They increase in
// call order only within one Sequencer, so route every key to one owner at
// a time and call [Sequencer.Forget] when ownership moves away.
//
// A Sequencer is safe for concurrent use. Create one with [NewSequencer]
// and stop it with Close.
type Sequencer struct {
	store    Store
	block    int64
	prefetch int64
	perShard int
	idle     time.Duration
	timeout  time.Duration
	start    time.Time
	seed     maphash.Seed
	shards   []shard
	flights  *conc.Singleflight[string, struct{}]
	cancel   context.CancelFunc
	work     context.Context
	closed   atomic.Bool
	swept    atomic.Int64 // time since start of the last idle sweep

	mu       sync.Mutex // guards stopping and background, so Close sees every prefetch
	stopping bool
	wg       sync.WaitGroup
}

type shard struct {
	mu   sync.Mutex
	segs map[string]*segment
}

// segment holds the reserved numbers of one key: the current block
// next..end and an optional spare block reserved ahead of time.
type segment struct {
	key  string
	used atomic.Int64 // time since Sequencer.start of the last use

	mu         sync.Mutex
	next, end  int64 // empty when next > end
	spareStart int64
	spareEnd   int64 // no spare when zero
	fetching   bool  // a prefetch is running
	dead       bool  // evicted or forgotten; never hand out or install again
}

// NewSequencer returns a Sequencer that reserves blocks from store, or an
// error if cfg is invalid or store is nil.
func NewSequencer(store Store, cfg SequencerConfig) (*Sequencer, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, errs.New("ordo: nil store")
	}
	block := cmpOr(cfg.Block, DefaultBlock)
	prefetch := cfg.Prefetch
	if prefetch == 0 {
		prefetch = block / 4
	}
	maxKeys := cmpOr(cfg.MaxKeys, DefaultMaxKeys)
	// A power of two no larger than maxKeys, so that every shard holds at
	// least one key and the total stays within maxKeys.
	n := min(maxShards, 1<<(bits.Len(uint(maxKeys))-1))
	work, cancel := context.WithCancel(context.Background())
	return &Sequencer{
		store:    store,
		block:    block,
		prefetch: prefetch,
		perShard: maxKeys / n,
		idle:     cmpOr(cfg.IdleTimeout, DefaultIdleTimeout),
		timeout:  cmpOr(cfg.Timeout, DefaultReserveTimeout),
		start:    time.Now(),
		seed:     maphash.MakeSeed(),
		shards:   make([]shard, n),
		flights:  conc.NewSingleflight[string, struct{}](work),
		cancel:   cancel,
		work:     work,
	}, nil
}

// Next returns the next sequence number of key. It waits for the store only
// when the key has no reserved numbers left in memory. It fails with
// [ErrClosed] after Close, and with the error of the store or the cause of
// ctx while waiting for a reservation.
func (s *Sequencer) Next(ctx context.Context, key string) (int64, error) {
	return s.NextN(ctx, key, 1)
}

// NextN reserves n consecutive sequence numbers of key and returns the
// first, for a batch of messages. The numbers first through first+n-1 are
// the caller's. When n is larger than the block, NextN reserves a block of
// n. n must be at least 1.
func (s *Sequencer) NextN(ctx context.Context, key string, n int64) (int64, error) {
	if n < 1 {
		return 0, errs.New(fmt.Sprintf("ordo: NextN of %d numbers", n))
	}
	for {
		if s.closed.Load() {
			return 0, ErrClosed
		}
		seg := s.segment(key)
		seg.mu.Lock()
		if seg.dead {
			// Evicted after the lookup: use its replacement, never this
			// segment, so numbers keep increasing.
			seg.mu.Unlock()
			continue
		}
		seg.used.Store(int64(time.Since(s.start)))
		first, ok := seg.take(n)
		prefetch := ok && s.prefetch >= 0 && !seg.fetching && seg.spareEnd == 0 && seg.end-seg.next < s.prefetch
		if prefetch {
			seg.fetching = true
		}
		seg.mu.Unlock()
		if ok {
			if prefetch {
				s.prefetchBlock(seg)
			}
			return first, nil
		}
		if err := s.fill(ctx, seg, max(s.block, n)); err != nil {
			return 0, err
		}
	}
}

// take hands out n numbers from the current block, or from the spare block
// if the current one has too few left. It reports false when neither can.
func (seg *segment) take(n int64) (int64, bool) {
	if seg.end-seg.next < n-1 {
		if seg.spareEnd == 0 || seg.spareEnd-seg.spareStart < n-1 {
			return 0, false
		}
		seg.next, seg.end = seg.spareStart, seg.spareEnd
		seg.spareStart, seg.spareEnd = 0, 0
	}
	first := seg.next
	seg.next += n
	return first, true
}

// fill reserves a block of size numbers for seg, or joins the reservation
// already running for its key. The block goes straight into the segment, so
// a caller that stops waiting does not lose it.
func (s *Sequencer) fill(ctx context.Context, seg *segment, size int64) error {
	_, err := s.flights.Do(ctx, seg.key, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, s.reserve(ctx, seg, size)
	})
	if err != nil && s.closed.Load() {
		return ErrClosed
	}
	return err
}

func (s *Sequencer) reserve(ctx context.Context, seg *segment, size int64) error {
	if s.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}
	last, err := s.store.Reserve(ctx, seg.key, size)
	if err != nil {
		return errs.Wrap(err, "ordo: reserve", slog.String("key", seg.key))
	}
	seg.mu.Lock()
	defer seg.mu.Unlock()
	start := last - size + 1
	if last < size || start <= max(seg.end, seg.spareEnd) {
		return errs.Wrap(ErrRegressed, "", slog.String("key", seg.key), slog.Int64("last", last))
	}
	if seg.dead {
		return nil // the caller retries with the replacement segment
	}
	if seg.spareEnd != 0 {
		// The spare was too small for the caller; it becomes current and the
		// rest of the current block is skipped.
		seg.next, seg.end = seg.spareStart, seg.spareEnd
	}
	seg.spareStart, seg.spareEnd = start, last
	return nil
}

// prefetchBlock reserves the next block of seg in the background.
func (s *Sequencer) prefetchBlock(seg *segment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return // Close drops every segment, so fetching no longer matters
	}
	s.wg.Go(func() {
		// An error is not reported here: the next caller that runs out
		// reserves again and receives it.
		_ = s.fill(s.work, seg, s.block)
		seg.mu.Lock()
		seg.fetching = false
		seg.mu.Unlock()
	})
}

func (s *Sequencer) shard(key string) *shard {
	return &s.shards[maphash.String(s.seed, key)&uint64(len(s.shards)-1)]
}

// segment returns the segment of key. Creating one may evict another from
// a full shard, and starts a sweep of idle segments at most once per
// IdleTimeout.
func (s *Sequencer) segment(key string) *segment {
	sh := s.shard(key)
	sh.mu.Lock()
	if seg := sh.segs[key]; seg != nil {
		sh.mu.Unlock()
		return seg
	}
	if sh.segs == nil {
		sh.segs = make(map[string]*segment)
	}
	now := int64(time.Since(s.start))
	if len(sh.segs) >= s.perShard {
		evict(sh)
	}
	seg := &segment{key: key, next: 1}
	seg.used.Store(now)
	sh.segs[key] = seg
	sh.mu.Unlock()
	if swept := s.swept.Load(); s.idle > 0 && now-swept >= int64(s.idle) && s.swept.CompareAndSwap(swept, now) {
		s.sweep(now)
	}
	return seg
}

// sweep drops the segments unused for IdleTimeout.
func (s *Sequencer) sweep(now int64) {
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for key, seg := range sh.segs {
			if now-seg.used.Load() >= int64(s.idle) {
				delete(sh.segs, key)
				seg.kill()
			}
		}
		sh.mu.Unlock()
	}
}

// evict drops the least recently used of a few segments of a full shard,
// sampled through Go's randomized map iteration.
func evict(sh *shard) {
	var victim *segment
	oldest, n := int64(math.MaxInt64), 0
	for _, seg := range sh.segs {
		if used := seg.used.Load(); used < oldest {
			victim, oldest = seg, used
		}
		if n++; n == evictSample {
			break
		}
	}
	delete(sh.segs, victim.key)
	victim.kill()
}

func (seg *segment) kill() {
	seg.mu.Lock()
	seg.dead = true
	seg.mu.Unlock()
}

// Forget drops the numbers reserved in memory for key. Call it when another
// process takes over the key, for example after a consistent-hash
// rebalance: if the key came back later, numbers left in an old block would
// be lower than those the other owner handed out. The next call for key
// reserves a fresh block.
func (s *Sequencer) Forget(key string) {
	sh := s.shard(key)
	sh.mu.Lock()
	seg := sh.segs[key]
	delete(sh.segs, key)
	sh.mu.Unlock()
	if seg != nil {
		seg.kill()
	}
}

// Len returns the number of keys with segments in memory.
func (s *Sequencer) Len() int {
	n := 0
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		n += len(sh.segs)
		sh.mu.Unlock()
	}
	return n
}

// Close stops the Sequencer: it cancels running reservations, waits for
// background prefetches to return and drops every segment. Later calls fail
// with [ErrClosed]. Close is idempotent.
func (s *Sequencer) Close() {
	s.closed.Store(true)
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for _, seg := range sh.segs {
			seg.kill()
		}
		sh.segs = nil
		sh.mu.Unlock()
	}
}
