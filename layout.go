package ordo

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// Default values used by [Layout] for fields left at zero.
const (
	DefaultNodeBits = 10
	DefaultSeqBits  = 12
)

// DefaultEpoch is the epoch of a [Layout] whose Epoch is zero:
// 2026-01-01T00:00:00Z. With the default 41 timestamp bits, IDs last until
// 2095.
var DefaultEpoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// maxLayoutBits caps NodeBits+SeqBits so that at least 39 bits, about 17
// years of milliseconds, remain for the timestamp.
const maxLayoutBits = 24

// Layout describes how a [Generator] packs an ID into the 63 non-negative
// bits of an int64, from the most significant bit down:
//
//	| 0 | timestamp: 63-NodeBits-SeqBits bits | node: NodeBits | seq: SeqBits |
//
// The timestamp counts milliseconds since Epoch, so IDs sort by creation
// time. The zero value is the default layout: 41 timestamp bits (about 69
// years from 2026), 10 node bits (1,024 generators) and 12 sequence bits
// (4,096 IDs per millisecond per generator, about 4 million a second).
//
// Every generator and reader of a set of IDs must use the same Layout.
// Fewer node bits leave room for more IDs per millisecond or a longer
// lifetime. A Layout is a plain value and safe to copy.
type Layout struct {
	// Epoch is the instant that timestamp zero stands for, truncated to the
	// millisecond. Zero means DefaultEpoch. Choose a recent instant: every
	// millisecond before now is lifetime the layout can never use.
	Epoch time.Time

	// NodeBits is the number of bits for the node ID. Zero means
	// DefaultNodeBits.
	NodeBits int

	// SeqBits is the number of bits for the sequence within one millisecond.
	// Zero means DefaultSeqBits.
	SeqBits int
}

// Validate reports invalid settings. A zero Layout is valid. NodeBits and
// SeqBits must not be negative, and together they may use at most 24 bits,
// leaving at least 39 for the timestamp.
func (l Layout) Validate() error {
	var errs []error
	if l.NodeBits < 0 {
		errs = append(errs, fmt.Errorf("node bits must not be negative, got %d", l.NodeBits))
	}
	if l.SeqBits < 0 {
		errs = append(errs, fmt.Errorf("seq bits must not be negative, got %d", l.SeqBits))
	}
	if d := l.withDefaults(); len(errs) == 0 && d.NodeBits+d.SeqBits > maxLayoutBits {
		errs = append(errs, fmt.Errorf("node bits and seq bits must total at most %d, got %d", maxLayoutBits, d.NodeBits+d.SeqBits))
	}
	if len(errs) > 0 {
		return fmt.Errorf("ordo: invalid layout: %w", errors.Join(errs...))
	}
	return nil
}

func (l Layout) withDefaults() Layout {
	if l.Epoch.IsZero() {
		l.Epoch = DefaultEpoch
	}
	if l.NodeBits == 0 {
		l.NodeBits = DefaultNodeBits
	}
	if l.SeqBits == 0 {
		l.SeqBits = DefaultSeqBits
	}
	return l
}

func (l Layout) timeShift() int { d := l.withDefaults(); return d.NodeBits + d.SeqBits }

func (l Layout) epochMilli() int64 { return l.withDefaults().Epoch.UnixMilli() }

func (l Layout) maxTime() int64 { return math.MaxInt64 >> l.timeShift() }

// MaxNode returns the largest node ID the layout can hold.
func (l Layout) MaxNode() int64 { return 1<<l.withDefaults().NodeBits - 1 }

// MaxSeq returns the largest sequence number within one millisecond, one
// less than the number of IDs a generator can produce per millisecond.
func (l Layout) MaxSeq() int64 { return 1<<l.withDefaults().SeqBits - 1 }

// End returns the last millisecond the layout can represent. A generator
// fails with [ErrTimeRange] after it.
func (l Layout) End() time.Time {
	return time.UnixMilli(l.epochMilli() + l.maxTime()).UTC()
}

// Parts are the fields of an ID.
type Parts struct {
	Time time.Time // creation time, to the millisecond, in UTC
	Node int64     // node ID of the generator
	Seq  int64     // sequence within the millisecond
}

// Decompose splits an ID made with this layout into its parts. The layout
// must be valid and id non-negative.
func (l Layout) Decompose(id int64) Parts {
	d := l.withDefaults()
	return Parts{
		Time: time.UnixMilli(d.Epoch.UnixMilli() + id>>l.timeShift()).UTC(),
		Node: id >> d.SeqBits & l.MaxNode(),
		Seq:  id & l.MaxSeq(),
	}
}

// FirstAt returns the smallest ID that the layout can hold for the
// millisecond of t, for range queries such as "id >= FirstAt(since)". It
// returns 0 for a time before the epoch and the largest ID for a time after
// [Layout.End].
func (l Layout) FirstAt(t time.Time) int64 {
	ms := t.UnixMilli() - l.epochMilli()
	switch {
	case ms < 0:
		return 0
	case ms > l.maxTime():
		return math.MaxInt64
	}
	return ms << l.timeShift()
}
