<img align="right" src="https://images.luminyra.dev/luminyra/github/ordo/logo-v5.webp" alt="Three overlapping tickets with an increasing number of punch holes." width="96" height="96">

# ordo

[![Go Reference](https://pkg.go.dev/badge/github.com/luminyra/ordo.svg)](https://pkg.go.dev/github.com/luminyra/ordo)
[![CI](https://github.com/luminyra/ordo/actions/workflows/ci.yml/badge.svg)](https://github.com/luminyra/ordo/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/luminyra/ordo)](https://goreportcard.com/report/github.com/luminyra/ordo)
[![Go 1.27+](https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/doc/devel/release)

ordo numbers things in order. It issues unique, time-ordered int64 IDs across a fleet of processes, and strictly increasing sequence numbers per key, such as the messages of a chat conversation. A chat backend needs both: an ID to name each message everywhere, and a sequence number so clients can order a conversation, find gaps and sync from where they stopped. The name is Latin for "order".

- **Snowflake IDs.** 64-bit IDs that sort by creation time, with no coordination between nodes. Configurable epoch and bit layout, a decomposer, and explicit handling of clocks that step backwards.
- **Pluggable node IDs.** Take the node ID from configuration with `StaticNode`, or from a lease in a shared store through a `NodeSource`. A lost lease stops the generator before another node can reuse the ID.
- **Per-key sequences.** 1, 2, 3, ... per conversation, served from memory out of blocks reserved in a durable store. Busy keys prefetch their next block, and concurrent misses share one reservation.
- **Durable and bounded.** Numbers never repeat or go back, across restarts and processes. Idle keys are evicted, so memory stays bounded with millions of conversations.
- **SQL store included.** `SQLStore` reserves a block in a single PostgreSQL or SQLite upsert through `database/sql`. Any store with an atomic add fits the one-method `Store` interface.

<p align="center">
  <img src="https://images.luminyra.dev/luminyra/github/ordo/cover-v4.webp" alt="A perforated strip keeps a run of tickets in order." width="640">
</p>

## Contents

- [When to use it](#when-to-use-it) · [Install](#install) · [Getting started](#getting-started)
- [Common tasks](#common-tasks) · [How it works](#how-it-works) · [API at a glance](#api-at-a-glance) · [Development](#development)

## When to use it

Use a `Generator` for primary keys and message IDs that must be unique across services, fit in a `BIGINT`, index well because they grow over time, and tell when they were made. Use a `Sequencer` when a client must see a gap-detecting order within one stream, such as the messages of a conversation, the events of a mailbox or the versions of a document.

For opaque string identifiers, such as public resource names, idempotency keys or anything that should not reveal its creation time or volume, use the standard library's `uuid.NewV7` instead. It needs no node ID and no clock discipline, at the cost of 128 bits. A Snowflake ID also exposes its creation time and node to anyone who sees it.

Neither suits values that must be contiguous, such as invoice numbers: sequence numbers skip a few values after a restart or eviction.

## Install

```sh
go get github.com/luminyra/ordo
```

Requires Go 1.27 or later. The package imports the standard library and two Luminyra modules, `conc` and `errs`. `SQLStore` uses `database/sql` only; bring your own driver, such as pgx.

## Getting started

This program numbers messages in two conversations and gives each message an ID.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/luminyra/ordo"
)

func main() {
	ctx := context.Background()

	ids, err := ordo.NewGenerator(ctx, ordo.StaticNode(1), ordo.GeneratorConfig{})
	if err != nil {
		log.Fatal(err)
	}
	defer ids.Close(ctx)

	// Use an ordo.SQLStore to keep numbering across restarts.
	seqs, err := ordo.NewSequencer(&ordo.MemoryStore{}, ordo.SequencerConfig{})
	if err != nil {
		log.Fatal(err)
	}
	defer seqs.Close()

	for _, conversation := range []string{"c:42", "c:42", "c:7"} {
		id, err := ids.Next()
		if err != nil {
			log.Fatal(err)
		}
		seq, err := seqs.Next(ctx, conversation)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(conversation, seq, id) // c:42 1 ..., c:42 2 ..., c:7 1 ...
	}
}
```

Both configs work as zero values. Create one `Generator` and one `Sequencer` per process and share them.

## Common tasks

### Choose a layout

An ID packs three fields into the 63 non-negative bits of an int64:

```
| 0 | milliseconds since Epoch: 41 bits | node: 10 bits | sequence: 12 bits |
```

The default `Layout` counts from 2026-01-01 UTC, which lasts until 2095, and allows 1,024 nodes producing 4,096 IDs per millisecond each. Trade bits to fit your fleet:

| Layout | Nodes | IDs per ms per node | Lifetime |
| --- | --- | --- | --- |
| `Layout{}` | 1,024 | 4,096 | 69 years |
| `Layout{NodeBits: 6, SeqBits: 16}` | 64 | 65,536 | 69 years |
| `Layout{NodeBits: 12, SeqBits: 12}` | 4,096 | 4,096 | 17 years |

Node and sequence bits may total at most 24, keeping at least 39 timestamp bits. Every generator and reader of a set of IDs must agree on the layout, so treat it as part of your data format. `Layout.End` returns the last representable millisecond.

```go
parts := layout.Decompose(id) // Parts{Time, Node, Seq}
since := layout.FirstAt(time.Now().Add(-24 * time.Hour))
// SELECT ... WHERE id >= $since
```

### Encode IDs as strings

IDs larger than 2^53 lose precision as JavaScript numbers, and 19-digit decimals are noisy in URLs and JSON payloads. `Base32` and `Base62` encode non-negative int64 IDs as compact, URL-safe, fixed-width strings that sort in the same order as their integers (`a < b` if and only if `Encode(a) < Encode(b)`):

| Encoding | Length | Alphabet | Properties |
| --- | --- | --- | --- |
| `Base32` | 13 | `0-9`, `a-z` without `i`, `l`, `o`, `u` | Lowercase Crockford Base32; case-safe and free of ambiguous letters |
| `Base62` | 11 | `0-9`, `A-Z`, `a-z` | Shortest alphanumeric form; case-sensitive ASCII order |

Attach a resource prefix with `WithPrefix` for typed external IDs that still preserve sort order:

```go
s, err := ordo.Base32.Encode(125876935065612295) // "03fsmcz800c07"
id, err := ordo.Base32.Decode(s)                 // 125876935065612295

msgID, err := ordo.Base32.WithPrefix("msg")
s, err = msgID.Encode(125876935065612295)        // "msg_03fsmcz800c07"
id, err = msgID.Decode(s)                        // 125876935065612295
```

Use `AppendEncode` to encode into an existing byte slice without allocating, for example in a domain type's `MarshalText` or `AppendText`. `Decode` is strict and fails with `ErrInvalidID` on a wrong prefix, wrong length, non-canonical character or value past `math.MaxInt64`.

### Handle clock steps

IDs from one generator strictly increase, so a generator must not reuse a millisecond it has passed. When NTP or an operator moves the wall clock backwards, the default `ClockWait` holds `Next` until the clock catches up, for at most `MaxClockWait` (one second by default), and returns `ErrClockBackward` for a larger step. `ClockFail` returns `ErrClockBackward` at once, for callers that would rather retry elsewhere. Either way no ID is issued twice.

When a generator uses up the 4,096 IDs of a millisecond it waits for the next millisecond, so one generator issues about 4 million IDs a second at most.

A generator remembers its last timestamp only in memory. If a process restarts on the same node ID after its clock stepped back further than the time it took to restart, it can repeat IDs. Keep clocks synchronized, or hold node IDs with a lease that expires later than that.

### Assign node IDs

Two generators running with the same node ID at the same time produce duplicates. `StaticNode(n)` suits deployments that assign IDs, for example from the ordinal of a Kubernetes StatefulSet pod. To assign them dynamically, write a `NodeSource`: a function that claims a free ID up to `maxNode` in a shared store and returns a `Lease`.

```go
func lease(ctx context.Context, maxNode int64) (ordo.Lease, error) {
	node, session, err := claimFreeNode(ctx, maxNode) // for example a NATS KV create or a Consul session lock
	if err != nil {
		return ordo.Lease{}, err
	}
	return ordo.Lease{
		Node:    node,
		Done:    session.Lost(),   // closed when the lease ends
		Release: session.Release, // called once by Generator.Close
	}, nil
}

ids, err := ordo.NewGenerator(ctx, lease, ordo.GeneratorConfig{})
```

Once `Done` is closed, `Next` returns `ErrNodeLost`. Create a new generator with a new lease to continue.

### Number the messages of a conversation

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/ordo/demo-v4.webp"><img src="https://images.luminyra.dev/luminyra/github/ordo/demo-v4.webp" alt="Three sends in order get sequence numbers 1 in chat A, 1 in chat B and 2 in chat A." width="760"></a></p>

```go
seq, err := seqs.Next(ctx, "conversation:"+conversationID)
first, err := seqs.NextN(ctx, key, int64(len(batch))) // first..first+len(batch)-1
```

The first number of a key is 1. Numbers increase strictly in the order of calls to one `Sequencer` and never repeat, but they may skip: the unused rest of a reserved block is lost when its key is evicted, forgotten or the process stops. Clients that detect gaps should treat a missing number as "fetch again", not as lost data, unless your store layer records which numbers were written.

`SequencerConfig` tunes the trade-offs. All fields work at zero.

| Field | Default | Effect |
| --- | --- | --- |
| `Block` | 1,000 | Numbers per store write. Larger blocks mean fewer writes and larger gaps |
| `Prefetch` | `Block/4` | Remaining numbers at which the next block is reserved in the background. Negative turns it off |
| `MaxKeys` | 100,000 | Keys kept in memory. Adding one to a full shard evicts the least recently used of eight sampled keys |
| `IdleTimeout` | 10 minutes | Keys unused for this long are evicted. Negative turns it off |
| `Timeout` | 5 seconds | Bound on each store call. Negative turns it off |

### Keep sequences in PostgreSQL

```go
store, err := ordo.NewSQLStore(db, "chat.message_seq") // "" means ordo_seq
err = store.CreateTable(ctx)                         // or add store.Schema() to your migrations
seqs, err := ordo.NewSequencer(store, ordo.SequencerConfig{})
```

The table has one row per key:

```sql
CREATE TABLE IF NOT EXISTS ordo_seq (
	seq_key TEXT PRIMARY KEY,
	max_seq BIGINT NOT NULL
)
```

Each reservation is one statement, so it needs no transaction and serializes on the key's row:

```sql
INSERT INTO ordo_seq AS cur (seq_key, max_seq) VALUES ($1, $2)
ON CONFLICT (seq_key) DO UPDATE SET max_seq = cur.max_seq + EXCLUDED.max_seq
RETURNING max_seq
```

The statements run on PostgreSQL and on SQLite 3.35 or later. MySQL lacks `RETURNING`; implement `Store` with a transaction there. `max_seq` is the high-water mark of reserved numbers, not the last number used, so do not show it to clients as the latest message.

### Use another store

`Store` has one method. `Reserve(ctx, key, n)` atomically adds n to the key's high-water mark, starting from zero, and returns the new mark; the caller owns the n numbers below and including it. It maps onto Redis `INCRBY`, a NATS 2.12 counter, or a compare-and-swap loop on a NATS KV revision. The mark must never decrease. If a store returns a block at or below one the `Sequencer` already holds, `Next` fails with `ErrRegressed` instead of reusing numbers.

### Route conversations to one owner

Each `Sequencer` serves numbers from its own blocks. If two processes serve the same key, both hand out unique numbers, but a message numbered by one process can get a lower number than a message numbered earlier by the other. Route all writes for a key to one process at a time, for example by consistent hashing on the conversation ID, and call `Forget(key)` when ownership moves away. Otherwise numbers left in an old block could be handed out after the key comes back, below those the other owner handed out.

## How it works

A `Generator` keeps the last millisecond and sequence it issued under a mutex. Each `Next` reads the wall clock, starts a new sequence in a new millisecond, increments it within the same one, waits for the next millisecond when the sequence is used up, and applies the `ClockPolicy` when the clock reads earlier than the last ID. The node lease is checked on every call without blocking.

A `Sequencer` spreads keys over up to 64 shards, each a map from key to segment behind its own mutex. A segment holds the current block and at most one spare block. `Next` takes a number from the current block under the segment's mutex, promotes the spare when the current block runs out, and starts a background prefetch when `Prefetch` or fewer numbers remain. A key with no numbers left calls the store through a `conc.Singleflight`, so concurrent callers share one reservation. The reservation writes its block directly into the segment, so a caller that gives up waiting does not lose it.

Evicting or forgetting a segment marks it dead under its mutex. A caller that looked up the segment just before then sees the mark and switches to the replacement, and a reservation that completes into a dead segment is dropped, so numbers keep increasing in call order. Idle keys are swept across all shards when a key is added, at most once per `IdleTimeout`. A shard at capacity evicts the least recently used of eight keys sampled through Go's randomized map iteration, which keeps eviction O(1) without an LRU list on the hot path.

On an Apple M4 with 10 parallel goroutines, `Generator.Next` takes 244 ns, the sequence limit of 4,096 IDs per millisecond. `Sequencer.Next` takes 23 ns spread over 1,024 keys and 120 ns when every goroutine contends for one key, without allocating.

## API at a glance

| Task | API |
| --- | --- |
| Issue IDs | `NewGenerator`, `Generator.Next`, `Generator.Close`, `GeneratorConfig` |
| Describe the bit layout | `Layout`, `Layout.Validate`, `MaxNode`, `MaxSeq`, `End` |
| Read an ID | `Layout.Decompose`, `Parts`, `Layout.FirstAt` |
| Encode and decode IDs | `Encoding`, `Base32`, `Base62`, `Encode`, `AppendEncode`, `Decode`, `WithPrefix` |
| Handle clock steps | `ClockPolicy`, `ClockWait`, `ClockFail`, `ErrClockBackward` |
| Supply node IDs | `NodeSource`, `Lease`, `StaticNode`, `ErrNodeLost` |
| Number a stream | `NewSequencer`, `Sequencer.Next`, `NextN`, `SequencerConfig` |
| Manage cached keys | `Sequencer.Forget`, `Len`, `Close` |
| Reserve blocks | `Store`, `SQLStore`, `NewSQLStore`, `MemoryStore` |
| Compare errors | `ErrInvalidID`, `ErrTimeRange`, `ErrRegressed`, `ErrOverflow`, `ErrClosed` |

## Development

`make check` checks formatting and module metadata, vets, runs shuffled race tests, enforces 95% statement coverage and runs the examples. Generator and sequencer timing tests use `testing/synctest`. The unit tests run `SQLStore` through `database/sql` against an in-process fake driver.

`make integration` runs the store contract, including several sequencers sharing one table, against SQLite and a disposable PostgreSQL 18.7 container started with Docker. The drivers live in the separate `internal/integration` module, which replaces ordo with the checkout, so the root module depends only on the standard library and Luminyra modules. Use `make bench` to measure `Generator.Next` and `Sequencer.Next`.

## Versioning

ordo follows [semantic versioning](https://semver.org/). Minor releases before v1.0 may change the API. Changes are listed in the [changelog](CHANGELOG.md).

## Contributing

Questions, bug reports and pull requests are welcome. See the [contributing guide](https://github.com/luminyra/.github/blob/main/CONTRIBUTING.md) and [security policy](https://github.com/luminyra/.github/blob/main/SECURITY.md).

ordo is released under the [MIT License](LICENSE).
