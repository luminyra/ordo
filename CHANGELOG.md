# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.2.1] - 2026-12-29

Released as `v0.2.1`.

### Dependencies

- [`ordo`](https://github.com/luminyra/ordo/compare/v0.2.0...v0.2.1) updates its Go module dependencies, including `conc v0.6.0`.

## [0.2.0] - 2026-12-23

Released as `v0.2.0`.

### Added

- `Encoding`, `Base32` (13-character lowercase Crockford Base32) and `Base62` (11-character alphanumeric) encode non-negative int64 IDs as compact, URL-safe, lexicographically ordered strings and decode them strictly back, with `AppendEncode` for zero-allocation formatting, `WithPrefix` for typed resource prefixes such as `"msg_03fsmcz800c07"`, and `ErrInvalidID` for negative IDs or malformed strings.

## [0.1.2] - 2026-12-18

Released as `v0.1.2`.

- `Generator.Next` no longer holds the generator's lock while it waits for the next millisecond or for a backward clock step, so `Close` and other callers are not blocked behind it.

## [0.1.1] - 2026-12-15

Released as `v0.1.1`.

- Pin PostgreSQL 18.7 by digest for the SQL store integration suite.

## [0.1.0] - 2026-12-14

Released as `v0.1.0`.

### Added

- `Generator` issues Snowflake-style int64 IDs that sort by creation time. `Layout` sets the epoch and the node and sequence bits (41/10/12 by default), and `Layout.Decompose` and `Layout.FirstAt` read and bound IDs.
- `ClockPolicy` chooses whether `Next` waits out a backward clock step of up to `MaxClockWait` or fails with `ErrClockBackward`. A generator waits for the next millisecond when its sequence runs out and never issues an ID twice.
- `NodeSource` supplies the node ID as a `Lease` that can end (`ErrNodeLost`) and be released by `Generator.Close`. `StaticNode` takes it from configuration.
- `Sequencer` hands out strictly increasing sequence numbers per key from blocks reserved in a `Store`, with background prefetch, shared reservations for concurrent misses, idle and capacity eviction, `NextN` for batches and `Forget` for ownership changes.
- `SQLStore` reserves blocks with one upsert on PostgreSQL or SQLite through `database/sql`. `MemoryStore` keeps marks in memory for tests.
