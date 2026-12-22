package ordo

import "github.com/luminyra/errs"

// Errors returned by this package. Compare them with [errors.Is]; the
// returned errors wrap them with details such as the key or the drift.
var (
	// ErrClockBackward reports that the wall clock moved back further than
	// the generator may wait, or at all with [ClockFail].
	ErrClockBackward = errs.Sentinel("ordo: clock moved backwards")

	// ErrTimeRange reports that the clock is before the layout's epoch or
	// after its [Layout.End].
	ErrTimeRange = errs.Sentinel("ordo: clock outside the layout's time range")

	// ErrNodeLost reports that the generator's node lease ended, so another
	// generator may now hold the same node ID.
	ErrNodeLost = errs.Sentinel("ordo: node lease lost")

	// ErrClosed reports a call after Close.
	ErrClosed = errs.Sentinel("ordo: closed")

	// ErrRegressed reports that a [Store] returned a block that does not lie
	// above the blocks it returned before, for example after its table was
	// truncated. Handing out such a block would reuse sequence numbers.
	ErrRegressed = errs.Sentinel("ordo: store returned a block below one already reserved")

	// ErrOverflow reports that a sequence would pass the largest int64.
	ErrOverflow = errs.Sentinel("ordo: sequence overflow")

	// ErrInvalidID reports a negative ID passed to [Encoding.Encode] or
	// [Encoding.AppendEncode], or a string that is not a valid encoded ID
	// for the [Encoding] (wrong prefix, wrong length, invalid character or
	// a value larger than the largest int64).
	ErrInvalidID = errs.Sentinel("ordo: invalid ID")
)
