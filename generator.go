package ordo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/luminyra/errs"
)

// DefaultMaxClockWait is the longest backward clock step a [Generator]
// waits out when GeneratorConfig.MaxClockWait is zero.
const DefaultMaxClockWait = time.Second

// ClockPolicy chooses what a [Generator] does when the wall clock moves
// backwards, for example when NTP steps it. Either way it never issues an ID
// twice.
type ClockPolicy int

const (
	// ClockWait, the default, blocks Next until the clock catches up with
	// the last issued timestamp, if that takes at most MaxClockWait, and
	// fails with [ErrClockBackward] otherwise.
	ClockWait ClockPolicy = iota

	// ClockFail fails Next with [ErrClockBackward] until the clock catches
	// up.
	ClockFail
)

// String returns "wait" or "fail".
func (p ClockPolicy) String() string {
	switch p {
	case ClockWait:
		return "wait"
	case ClockFail:
		return "fail"
	}
	return fmt.Sprintf("ClockPolicy(%d)", int(p))
}

// GeneratorConfig configures a [Generator]. The zero value is valid: the
// default [Layout], waiting out backward clock steps of up to a second.
type GeneratorConfig struct {
	// Layout is the bit layout of the IDs.
	Layout Layout

	// Clock chooses what happens when the wall clock moves backwards.
	Clock ClockPolicy

	// MaxClockWait is the largest backward step that ClockWait waits out.
	// Zero means DefaultMaxClockWait. It must not be negative. Other callers
	// of Next wait too, so keep it short.
	MaxClockWait time.Duration
}

// Validate reports invalid settings without creating a Generator. A zero
// GeneratorConfig is valid. NewGenerator checks the same.
func (cfg GeneratorConfig) Validate() error {
	var errs []error
	if err := cfg.Layout.Validate(); err != nil {
		errs = append(errs, err)
	}
	if cfg.Clock != ClockWait && cfg.Clock != ClockFail {
		errs = append(errs, fmt.Errorf("unknown clock policy %d", int(cfg.Clock)))
	}
	if cfg.MaxClockWait < 0 {
		errs = append(errs, fmt.Errorf("max clock wait must not be negative, got %s", cfg.MaxClockWait))
	}
	if len(errs) > 0 {
		return fmt.Errorf("ordo: invalid generator config: %w", errors.Join(errs...))
	}
	return nil
}

// Lease is a node ID held by one generator. A lease-based [NodeSource],
// such as one backed by a NATS KV bucket or a Consul session, reports a
// lost lease by closing Done and gives the ID back in Release.
type Lease struct {
	// Node is the node ID, between 0 and the layout's MaxNode.
	Node int64

	// Done, if not nil, is closed when the lease ends. The generator then
	// fails with [ErrNodeLost], because another generator may take the ID.
	Done <-chan struct{}

	// Release, if not nil, gives the node ID back. [Generator.Close] calls
	// it once.
	Release func(context.Context) error
}

// NodeSource acquires a node ID between 0 and maxNode that no other running
// generator for the same IDs holds. NewGenerator calls it once.
type NodeSource func(ctx context.Context, maxNode int64) (Lease, error)

// StaticNode returns a NodeSource that always supplies node, for
// deployments that assign node IDs by configuration, such as the ordinal of
// a Kubernetes StatefulSet pod. Two running generators with the same node
// ID produce duplicate IDs.
func StaticNode(node int64) NodeSource {
	return func(_ context.Context, maxNode int64) (Lease, error) {
		if node < 0 || node > maxNode {
			return Lease{}, errs.New(fmt.Sprintf("ordo: static node %d outside [0, %d]", node, maxNode))
		}
		return Lease{Node: node}, nil
	}
}

// Generator issues unique, time-ordered int64 IDs in the style of Twitter's
// Snowflake: no coordination is needed between generators with different
// node IDs. IDs from one generator strictly increase. IDs from different
// generators sort by millisecond, then by node.
//
// A Generator is safe for concurrent use. Create one per process with
// [NewGenerator]. Two generators must never run with the same node ID and
// layout at the same time; see [NodeSource].
type Generator struct {
	layout    Layout
	node      int64
	nodeBits  int64 // node << seqBits, precomputed
	timeShift int
	epoch     int64 // Unix milliseconds
	maxTime   int64
	maxSeq    int64
	policy    ClockPolicy
	maxWait   time.Duration
	lease     Lease
	now       func() time.Time

	mu     sync.Mutex
	last   int64 // milliseconds since epoch of the last ID, -1 before the first
	seq    int64
	closed bool
}

// NewGenerator acquires a node ID from src and returns a Generator. It
// returns an error if cfg is invalid or src fails or supplies an ID outside
// the layout, releasing that lease.
func NewGenerator(ctx context.Context, src NodeSource, cfg GeneratorConfig) (*Generator, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, errs.New("ordo: nil node source")
	}
	layout := cfg.Layout.withDefaults()
	lease, err := src(ctx, layout.MaxNode())
	if err != nil {
		return nil, errs.Wrap(err, "ordo: acquire node")
	}
	if lease.Node < 0 || lease.Node > layout.MaxNode() {
		err := errs.New(fmt.Sprintf("ordo: node %d outside [0, %d]", lease.Node, layout.MaxNode()))
		if lease.Release != nil {
			err = errors.Join(err, lease.Release(ctx))
		}
		return nil, err
	}
	maxWait := cfg.MaxClockWait
	if maxWait == 0 {
		maxWait = DefaultMaxClockWait
	}
	return &Generator{
		layout:    layout,
		node:      lease.Node,
		nodeBits:  lease.Node << layout.SeqBits,
		timeShift: layout.timeShift(),
		epoch:     layout.epochMilli(),
		maxTime:   layout.maxTime(),
		maxSeq:    layout.MaxSeq(),
		policy:    cfg.Clock,
		maxWait:   maxWait,
		lease:     lease,
		now:       time.Now,
		last:      -1,
	}, nil
}

// Node returns the generator's node ID.
func (g *Generator) Node() int64 { return g.node }

// Layout returns the generator's layout with defaults filled in, for
// [Layout.Decompose] and [Layout.FirstAt].
func (g *Generator) Layout() Layout { return g.layout }

// Next returns a new ID. When the generator has used up the sequence of the
// current millisecond it waits for the next one. When the clock moves
// backwards it follows the configured [ClockPolicy]. Next fails with
// [ErrTimeRange] outside the layout's lifetime, with [ErrNodeLost] once the
// node lease ends and with [ErrClosed] after Close.
func (g *Generator) Next() (int64, error) {
	for {
		id, wait, err := g.next()
		if wait == 0 {
			return id, err
		}
		// Wait without the lock, so Close and other callers are not held up.
		time.Sleep(wait)
	}
}

// next issues an ID, or reports how long to wait before trying again.
func (g *Generator) next() (id int64, wait time.Duration, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return 0, 0, ErrClosed
	}
	if g.lease.Done != nil {
		select {
		case <-g.lease.Done:
			return 0, 0, errs.Wrap(ErrNodeLost, "", slog.Int64("node", g.node))
		default:
		}
	}
	now := g.now()
	ms := now.UnixMilli() - g.epoch
	if ms < 0 || ms > g.maxTime {
		return 0, 0, errs.Wrap(ErrTimeRange, "", slog.Time("now", now))
	}
	switch {
	case ms > g.last:
		g.last, g.seq = ms, 0
	case ms == g.last:
		if g.seq == g.maxSeq {
			// Sequence exhausted: wait for the next millisecond.
			return 0, max(time.UnixMilli(g.epoch+ms+1).Sub(now), time.Nanosecond), nil
		}
		g.seq++
	default:
		behind := time.Duration(g.last-ms) * time.Millisecond
		if g.policy == ClockFail || behind > g.maxWait {
			return 0, 0, errs.Wrap(ErrClockBackward, "", slog.Duration("behind", behind))
		}
		return 0, behind, nil
	}
	return g.last<<g.timeShift | g.nodeBits | g.seq, 0, nil
}

// Close stops the generator and releases its node lease. Later calls to
// Next fail with [ErrClosed]. Only the first call releases the lease and
// returns its error.
func (g *Generator) Close(ctx context.Context) error {
	g.mu.Lock()
	closed := g.closed
	g.closed = true
	g.mu.Unlock()
	if closed || g.lease.Release == nil {
		return nil
	}
	return errs.Wrap(g.lease.Release(ctx), "ordo: release node", slog.Int64("node", g.node))
}
