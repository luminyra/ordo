// Package ordo puts things in order: it issues unique, time-ordered int64
// IDs and strictly increasing per-key sequence numbers, the two numbering
// primitives of a chat or messaging backend.
//
// # IDs
//
// A [Generator] issues Snowflake-style IDs: milliseconds since an epoch,
// then a node ID, then a sequence within the millisecond, as described by a
// [Layout]. Generators with different node IDs need no coordination. A
// [NodeSource] supplies the node ID; [StaticNode] takes it from
// configuration, and a lease-based source can take it from a shared store.
// [Layout.Decompose] recovers the time, node and sequence of an ID.
// [Base32] and [Base62] encode IDs as compact, URL-safe, lexicographically
// ordered strings and decode them back, with optional resource prefixes via
// [Encoding.WithPrefix].
//
// For random, opaque string identifiers, such as public resource names or
// idempotency keys, use the standard library's uuid.NewV7 instead.
//
// # Sequence numbers
//
// A [Sequencer] hands out 1, 2, 3, ... per key, such as the message
// sequence of a conversation, that clients use to order messages and detect
// gaps. It reserves blocks of numbers from a durable [Store] and serves
// them from memory, prefetching the next block before the current one runs
// out. [SQLStore] keeps the high-water marks in a PostgreSQL or SQLite
// table; [MemoryStore] keeps them in memory for tests.
//
// Numbers never repeat or decrease for a key, but may skip values after a
// restart or eviction. They increase in call order within one Sequencer, so
// route each key to one owner at a time.
package ordo
