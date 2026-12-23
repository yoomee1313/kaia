# blockchain/state

This package defines the state of a block, changes it by running transactions, keeps the states of the chain, and opens them again.

## The promise

- `state(N)` is the world state after block `N`:
  ```
  state(0, key) = the genesis value of key
                  (empty for an account, zero for a slot, if the genesis does not set it)
  state(N, key) = the value block N set, if block N changed key
                = state(N-1, key), otherwise
  ```
- Its keys are accounts (by address), storage slots (by address and slot) and code (by code hash). An account is a legacy account, an externally owned account (with an account key), or a smart contract account (with a storage root, a code hash and code info); see `blockchain/types/account`.
- `state(N)` hashes to one root, and `header.Root` of block `N` is that root.
- **The promise.** Running block `N` on `state(N-1)` gives the same root on every node. A block whose state does not hash to its `header.Root` is invalid.

Everything else in this package keeps this promise while making it fast and small.

## Structure

The promise needs a hash over the whole state, so the state is kept in tries. A trie is slow to read and costly to write, so the package puts it in three parts:

1. **Working copy**: `StateDB`. Transactions read and write it; the tries see the result once per block.
2. **Read cache**: the snapshot, a flat copy of the recent states. One lookup per key instead of a walk down a trie.
3. **Trie storage**: the tries, their trie nodes in the trie database in memory, and `statetrie` on disk. The tries go to disk only now and then.

```
                          EVM, tx validation
                                  │ vm.StateDB
════════════════════════════════ MEMORY ═════════════════════════════════════
 1. working copy
 ┌─ StateDB: state(N) + changes ─────────────────────────────────────────┐
 │  stateObject per account: account, code, originStorage, dirtyStorage  │
 │  journal                                                              │
 └──────┬──────────────────────────────────────────────┬────────────────┘
   read │ not in the working copy          read, write  │
        ▼                                               ▼
 2. read cache                                 3. trie storage
 snapshot ──── not covered: read the tries ──► tries: account trie, storage tries
   diff layers, the last 128 blocks               │ trie nodes they do not hold
   disk layer cache                               ▼
        │                                      trie database
        │                                        trie node cache (local or Redis)
        │                                        trie nodes not yet on disk
        │                                        code cache
════════│══════════════════════════════════════════│══════════ DISK ═════════
        ▼                                          ▼
 snapshot/  disk layer                         statetrie/  trie nodes, code
```

The snapshot and the tries do different jobs, so both are needed:

| | Does | Without it |
|---|---|---|
| snapshot | reads a value in one lookup | reads walk the tries: slower, still correct |
| tries | the root of every block, writes, proofs, every state older than 128 blocks | no root, so no block can be processed |

## In-memory structures

### StateDB

A `StateDB` is a **view**: `state(N)` of one block with the changes made on it so far. It is also the thing that is **opened**: a `StateDB` is opened for a use, and the use fixes where it reads from and where its commit goes.

**As a view**, it holds:

- One `stateObject` per account touched: the account, its code once read, its storage trie once a slot is read, the slots as they are in the storage trie (`originStorage`), the slots changed in the storage trie (`snapStorage`, for the next snapshot diff layer), the slots the finished txs changed (`pendingStorage`), and the slots the current tx changed (`dirtyStorage`). Its `writeState` tells whether its changes are still to be written into the tries, or to be committed.
- The journal of the current tx, so that a failed call is undone; the refund, logs, access list and transient storage of the tx.
- The account trie of the state.

A tx reads and writes the same keys many times. Doing that on objects in memory, and moving the result into the tries once per block, keeps the tries out of the hot path and makes undo cheap. Changes are made in nested units:

| Unit | Ends with | After it |
|---|---|---|
| call | return | undone through the journal if the call fails |
| tx | `Finalise` | in the `stateObject`s, as changes of a finished tx; empty accounts deleted; no undo |
| block | `IntermediateRoot`, then `Commit` | in the trie database; the root returned |

- **Errors.** Reads return no error. The first error of reading the database, of writing into the tries, or of a walk that stops early (`ForEachAccount`, `ForEachStorage`, `RawDump`), is kept, and `Error()` and `Commit` return it.
- **Copies.** A `StateDB` is for one goroutine. `Copy` gives one that changes apart from the original; the proposer copies the state before a bundle, and sets it back to the copy if the bundle is reverted.

**As opened**, by what happens to its changes. Every `StateDB` changes in memory; the kinds differ in whether those changes ever reach the chain:

| Kind | Its changes | Opened with | For |
|---|---|---|---|
| **chain** | become the chain's state: `CommitBlock` puts them into the chain's trie database, and they go to disk by the [retention strategy](#retention-strategy) | `PrunableStateAt(parent)` of the chain (with pruning marks); `New(base, trieDB, nil, opts)` with `CommitGenesis` for the genesis | inserting or building a block; writing the genesis |
| **scratch** | are dropped with the `StateDB`; it is not committed | `StateAt(header)` of the chain; `New(root, trieDB, snaps, nil)` where the trie database is at hand | reading; calls and gas estimation; warming the cache |
| **replay** | are committed into a separate trie database, never the chain's; only new code reaches `statetrie/` | `New(root, trieDB.Isolated(), nil, nil)` | re-executing old blocks to get a state not kept |
| **detached** | stay in memory; there is no chain | `state.NewMemory()` | tests and tools |

- **Choose the kind first.** Will the changes be part of the chain? Then chain. Do you only read, or change to see a result? Then scratch. Do you re-execute old blocks? Then replay.
- Within scratch: `Keep(root)` of the trie database keeps a state in memory until the returned function releases it; the state dump of the debug API opens only a state whose root is on disk; the chain opens one read only to warm the trie node cache.
- A scratch state that is committed anyway goes into the chain's trie database without pruning marks; only blocks made outside a running chain (`GenerateChain`, tools) do that, then write it with `Commit` of their trie database.
- Chain and scratch states read from the snapshot, else the tries (warming the cache uses the snapshot only with `UseSnapshotForPrefetch`); replay and the genesis read the tries only.
- Opening fails if the state is not [kept](#retention-strategy); `HasState(root)` of the chain tells it first.

### Trie objects

The account trie and the storage tries a `StateDB` opened. They hold the trie nodes the block read or changed, the changed ones not yet hashed; the other trie nodes they get from the trie database. `Commit` hashes them and hands the new trie nodes to the trie database.

### Trie database

Shared by every `StateDB` of the chain:

| Part | Holds | Lives | Why |
|---|---|---|---|
| trie nodes not yet on disk | the trie nodes of the states committed since the last write to disk, each state referenced by its root | until written to disk, or released after `TriesInMemory` blocks | saves disk writes (below) |
| trie node cache | trie nodes read from or written to disk: local in the process, Redis, or both | until evicted | saves disk reads: the upper trie nodes are on every path |
| code cache, code size cache | code read from disk | until evicted | saves disk reads |

A trie gets a trie node it does not hold from the trie node cache, then from the trie nodes not yet on disk, then from `statetrie/`.

Why the trie nodes wait in memory: the root and the upper trie nodes change at every block. Written every block, most of them would be replaced a block later.

```
block 1001  root A, upper trie nodes a1  ┐
block 1002  root B, upper trie nodes a2  │ in memory only; released after 128 blocks,
...                                      │ never written to disk
block 1023  root W, upper trie nodes a23 ┘
block 1024  root X   ← 1024 is a multiple of BlockInterval (128): this state is written to disk
```

- The trie nodes made and replaced between two writes never reach disk.
- The next block, and a rewind within 128 blocks, read the recent states from memory.
- A crash loses the states in memory: the node restarts from the last state on disk and re-executes the blocks after it. `Stop` writes the latest state to disk to avoid that.
- An archive node keeps every state, so it writes every state to disk at its `CommitBlock`.

### Snapshot

- A diff layer per block of the last 128: what that block changed. `CommitBlock` adds one; past 128, the oldest is merged into the disk layer.
- A cache of the disk layer.

## Persistent schema

| Directory | Data | Key | Value | Owner |
|---|---|---|---|---|
| `statetrie/` | trie node | hash (32 bytes) or `ExtHash` (39 bytes) | RLP(trie node) | `storage/statedb` |
| | code | `"c"` \|\| codeHash (older: the bare codeHash) | code | `storage/statedb` |
| | preimage | `"secure-key-"` \|\| hash | the address or slot | `storage/statedb` |
| `misc/` | live pruning flag | `"PruningEnabled"` | `"42"` | `storage/statedb` |
| | pruning mark | `"Pruning-"` \|\| Uint64BE(num) \|\| `ExtHash` | `0x01` | `storage/statedb` |
| | last pruned block | `"lastPrunedBlockNumber"` | Uint64LE(num) | `storage/statedb` |
| | migration status | `"migrationStatus"` | Uint64BE(num); zero when none runs | `storage/statedb` |
| `snapshot/` | account | `"a"` \|\| keccak(address) | RLP(account), as in the account trie | `snapshot` |
| | slot | `"o"` \|\| keccak(address) \|\| keccak(slot) | RLP(value), as in the storage trie | `snapshot` |
| | root, journal, generator, recovery, disabled | `"SnapshotRoot"`, `"SnapshotJournal"`, ... | | `snapshot` |

- A pruning mark is a trie node to delete once block `num` is older than the retention.
- During a [migration](#reference), `statetrie/` data is also written to `statetrie_migrated_N`.
- With `--state.experimental-flat-trie`, the tries of `StateDB` are a flat trie in `flattrie/`, addressed by block number.

## Read and write paths

Where a read goes, stopping at the first place that has the data:

| Call | Path |
|---|---|
| `GetBalance`, `GetNonce`, `GetCodeHash`, `Exist` | `stateObject.account`. Only on the first touch of the account: snapshot diff layers → disk layer cache → `snapshot/`; or, if the snapshot does not cover the block, the account trie → trie node cache → trie nodes not yet on disk → `statetrie/`. `GetCodeHash` reads no code. |
| `GetCode` | `stateObject.code` → code cache → `statetrie/` (bare key, then `"c"` key) |
| `GetCodeSize` | `stateObject.code` → code size cache → as `GetCode` |
| `GetState` | `dirtyStorage` → `pendingStorage` → `originStorage` → snapshot, as above; or, if not covered, the storage trie, as above |

How far a write goes:

| Step | Memory | Disk |
|---|---|---|
| `SetState`, `AddBalance`, `SetCode`, ... during a tx | `stateObject` and the journal | — |
| `Finalise`, at the end of each tx | `pendingStorage` of the `stateObject` | — |
| `IntermediateRoot`, at the end of the block | the changed trie nodes, in the trie objects | — |
| `CommitBlock`, at the end of the block | the new trie nodes into the trie database; a new snapshot diff layer | the new code and the recorded preimages, at once; past 128 diff layers, the oldest into `snapshot/` |
| later, by the [retention strategy](#retention-strategy) | the trie nodes of states older than `TriesInMemory` released | the trie nodes of every `BlockInterval`-th state |

## Retention strategy

Two independent choices, set by `statedb.Config.Retention` where the trie database is opened and carried out by `statedb.Database` (`Start`, `CommitState`, `Stop`) on the trie nodes it holds. A state not kept is made again by re-executing blocks (below).

**When a state reaches disk**

| Mode | In memory | On disk |
|---|---|---|
| full (default) | the last `TriesInMemory` blocks | every `BlockInterval`-th block |
| archive (`--gcmode archive`) | — | every block |

- `BlockInterval` and `TriesInMemory` default to 128 (`--state.block-interval`, `--state.tries-in-memory`).
- full also writes a state at a staking update block under WeightedRandom, at the block a state migration starts from, in part when the trie database exceeds `CacheSize`, and the recent state and the snapshot base at stop.

**What happens to the trie nodes a state made obsolete**

| Mode | |
|---|---|
| kept (default) | stay on disk |
| live pruning | deleted `LivePruningRetention` blocks after the state that replaced them is written to disk |

- A state opened for processing records a pruning mark for each trie node a change replaces; the marks are written with the state. A mark must stand only for a change that is committed, or a trie node still in use is deleted. A copy of a `StateDB` keeps its own marks.
- `statedb.Database` counts the references to the trie nodes in memory by itself: the account trie references the storage tries of its accounts when it commits, `CommitState` keeps a state until its retention ends, and `Keep` keeps one until released.
- Every trie node but the account trie root is stored under its `ExtHash` (the hash and a nonzero 7-byte suffix), so a deleted trie node is used by no other state.
- Live pruning is a flag set only on a new database, and kept after. A retention of zero stops it. A rewind to the last pruned block or below is refused.

**Re-executing** a state not kept (`node/cn` tracing):

1. `New` on the trie database, kept with `Keep`, on the block for a read-only request; otherwise `New` on `Isolated()` of the trie database on the nearest earlier block that is kept.
2. `CommitAndKeep` of the `StateDB` after each block: commits the state in memory and keeps it until the returned function releases it; the caller releases the one before and checks the root against the header (from the second block on).
3. The release of the last one, by the caller of the tracing.

## Reference

### Interfaces

```
EVM ──vm.StateDB──► StateDB ─┬─ snap: snapshot.Snapshot ─┬─ diffLayer   memory, the last 128 blocks
                             │                           └─ diskLayer   memory cache + snapshot/
                             │
                             └─ trie: statedb.StateTrie ─┬─ statedb.secureTrie                (Merkle)
                                   │                     └─ flatAccountTrie, flatStorageTrie  (flat)
                                   ▼
                          db: statedb.Database ─┬─ code cache
                                   │            └─ trie node cache: trieNodeCache ─┬─ fastCache    local memory
                                   │                                               ├─ redisCache   remote
                                   │                                               └─ hybridCache  both
                                   ▼
                              database.DBManager ── statetrie/, snapshot/
```

- `statedb.Database` picks the Merkle or the flat trie in `OpenAccountTrie`, and the account trie opens the storage tries in `OpenStorage`; this package sees only `statedb.StateTrie`.
- With the flat trie, every `StateDB` uses it. The flat trie keeps no Merkle nodes, so the Merkle nodes, proofs and diffs of `statedb.StateTrie` (`GetProof`, `ModifiedAccounts`, `ModifiedStorageNodes`) fail; the downloader checks the Merkle trie fast sync wrote with `statedb.Database.CheckMerkleState`.
- **Read sources.** `readAccount` and `readSlot` of `StateDB` pick where the state it was opened on is read from: the snapshot, or the tries if the snapshot does not cover it. Another source, such as a BAL, goes there.

### Raw trie data

Raw trie data, for sync and debugging:

| Data | Method |
|---|---|
| every trie node of a state | `TrieNodes`, `CountTrieNodes` of `statedb.Database` |
| the nodes, proofs and leaves of a trie by key hash | `TryGetNode`, `Prove`, `NodeIterator` of `statedb.StateTrie` |
| what differs between two states | `ModifiedAccounts`, `ModifiedStorageNodes` of the `StateDB` of one against the other |
| the key behind a hash | `ReadPreimage` of `statedb.Database` |

A state from peers is written through `statedb.NewStateSync` and `statedb.NewTrieBuilder`. The node opens the trie database and the snapshot, hands them to the chain (`NewBlockChainWithStores`), starts and stops them itself, serves the node data and the snap protocol from them directly, and closes them.

### Lifecycle and migration

- At start, the chain repairs a missing head state (rewinding to the snapshot disk layer or below). Then whoever opened the trie database and the snapshot (the node, or the chain if it was given none) starts them for the head: `statedb.Database.Start(head)` sets up live pruning and runs the loops that release old states, delete pruned trie nodes, and save the trie node cache; `snapshot.Tree.Open` loads the snapshot of the head, regenerating it or recovering it after a rewind; `statedb.Database.ResumeMigration` continues a migration the node stopped in.
- At stop, after the chain stops, the opener journals the snapshot of the head and stops the trie database, which stops a running migration and writes to disk the head state and the state the snapshot is based on (not on an archive node).
- **Migration** (`admin_startStateMigration`) copies the state trie of the head block, which the admin API gives, into a new `statetrie_migrated_N` directory, then makes it `statetrie/` and drops the old one, removing the trie nodes no kept state uses. While it runs, every trie write goes to both directories. Not with live pruning. `statedb.Database` runs it in the background, and the admin API calls it directly.
- **Warm-up** (`debug_startWarmUp`, `debug_startContractWarmUp`) and the trie statistics (`debug_startCollectingTrieStats`) walk the newest canonical state on disk, which the debug API finds and gives. `statedb.Database` runs them in the background, one at a time and not during a migration.

Related: [storage/statedb](../../storage/statedb) (the tries), [snapshot](../../snapshot) (its layers), [storage/database](../../storage/database/README.md) (directories and tables).
