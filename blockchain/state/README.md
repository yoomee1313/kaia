# blockchain/state

This package holds the account state of the chain: the state of one block while transactions run on it (`StateDB`), the states of the blocks the chain writes (`Manager`), and on a history node the block access lists (BALs) the past states are read from (`BALHistory`).

## Concepts

### Node modes

`--gcmode` sets how many past states a node keeps and how it reads them.

| Mode | State trie on disk | Past states read from |
|---|---|---|
| `archive` | every block | the state trie |
| `full` (default) | every `--state.block-interval` blocks, and with `--state.live-pruning` only the recent ones | the state trie, when the block's state was flushed and not pruned |
| `history` | like full with live pruning | the state trie while kept, and the BAL history for any older block |

A history node also stores the BAL of every block and, unless `--sync.execute` is set, syncs by applying the BALs of the received blocks instead of executing them, up to the last block of the signed BAL hash chain. A node may switch modes on the same database; `ken db regen` builds the BALs of the blocks it ran without.

### StateDB

`StateDB` is the mutable state of one block. It caches the accounts it touched as `stateObject`s, keeps a journal of changes so that a reverted call or tx can be undone, and on `Commit` writes the changed accounts and slots to the state trie.

It reads accounts, storage and code through a `Reader`, which is the snapshot or, for a past block on a history node, the BAL history. What the reader does not serve is read from the state trie, which also hashes, commits, proves and iterates. A state opened with `NewReadOnly` has no trie: it is read from its reader only and cannot be committed.

A `StateDB` records the BAL of the block it executes once `StartBAL` is called, through a `Recorder`. A BAL is indexed by position in the block: index 0 is `InitializeState`, index `i+1` the i-th tx, and `len(txs)+1` `FinalizeState`. Reads are recorded as accounts and slots are accessed, writes as post values at the end of each index; the reads of a dropped tx are dropped, so a block producer and a validator record the same BAL.

The other way round, `ApplyBAL` writes the final values of a BAL to the parent state instead of executing the block, and `ApplyBALBefore` writes the values of the indices below `k`, giving the state at the start of tx `k-1` for tracing.

### Manager

`Manager` keeps the states of the blocks a chain writes.

- **Commit and flush.** The state of every written block is committed into the trie database in memory. The whole state is flushed to disk every `BlockInterval` blocks (every block for an archive), and at the next commit after `FlushNext`. When the unflushed nodes take more than `CacheSize` MB, the oldest of them are written to disk. The last `TriesInMemory` states stay in memory; the garbage collection loop drops older ones.
- **Live pruning.** A trie node a block makes obsolete is marked with the block number. The pruning loop deletes the nodes of the marks older than `LivePruningRetention` blocks once their block is flushed, so only the recent states stay on disk.
- **Snapshot.** The snapshot of the head state is opened at start, journaled at stop, and rebuilt when the head is reset.
- **Opening a state.** `Open(header, use)` returns the state of a block for a purpose:

  | Use | Opens |
  |---|---|
  | `ForRead` | the state trie if stored; otherwise, on a history node, the BAL history, read-only |
  | `ForTrie` | the state trie only, to execute a block without writing it |
  | `ForBuild` | the state trie, to build the next block; obsolete nodes are marked at the head and the BAL is recorded |
  | `ForExec` | like `ForBuild`, to insert the next block by executing it |
  | `ForApply` | like `ForExec`, to insert the next block by applying its BAL; on a history node, the state of the batch |
  | `ForPrefetch` | a throwaway state to load trie nodes into the cache |

- **Rewind.** `Rewind` makes the state of a target block writable: the highest block at or below it whose trie is stored, or on a history node the target itself, built from the BAL history.
- **Migration and warm-up.** The state trie can be copied to a new database while the node runs (`StartMigration`), and the trie node cache warmed up (`StartWarmUp`).

### Applying BALs in a batch

A history node syncing by BALs does not hash the state after every block. `ForApply` keeps one `StateDB` across blocks (the batch): each block's BAL is applied to it without hashing and the block is written. The state is hashed and checked against the header root only at a block whose state must be flushed (`Check`), or when the chain stops applying (`Settle`). A wrong root drops the batch and returns a `RollbackError`, and the chain rolls back to the last checked block.

### BAL history

`BALHistory` stores and indexes the BALs of a history node.

- **Storing.** Each written block stores its BAL: the one it was inserted with, or the one recorded while it was executed. The writes are always stored, the reads unless `--bal.skip-reads` is set. The history keeps the range of blocks whose BALs are all stored; a BAL outside the range, like one written while `ken db regen` fills in earlier blocks, joins the range once the blocks in between are stored.
- **Indexing.** The BAL index maps every changed account field and slot to the blocks that changed it. A written block is added at once; the index loop indexes the BALs stored otherwise, as after a restart or a regeneration. The index starts from a base: the state of the block before the first stored BAL.
- **Reading a past state.** The value of a field at block `N` is the one set by the last block at or before `N` that changed it, found with the index, or the base value if none did. `OpenBALState` opens such a state read-only, which is how `ForRead` serves blocks whose trie is gone.
- **Building a trie back.** When a writable state of an old block is needed, as for a rewind, `BuildTrieBack` builds its state trie from the stored trie of a later block, setting back every account and slot the BALs in between changed. The nodes the built trie shares with the stored one are kept from live pruning (`KeepTrie`).
- **Hash chain.** The BAL hash chain is a signed chain of the hashes of the BALs, shipped as an npm package, against which a syncing node checks the BALs it receives before applying them.

## Source files

| File | Holds |
|---|---|
| [`statedb.go`](./statedb.go) | `StateDB`, its `Reader`, recording a BAL and applying one |
| [`state_object.go`](./state_object.go), [`state_object_encoder.go`](./state_object_encoder.go) | the account object and its parallel encoding |
| [`journal.go`](./journal.go) | the journal of state changes |
| [`access_list.go`](./access_list.go), [`transient_storage.go`](./transient_storage.go) | the EIP-2930 access list and EIP-1153 transient storage of a tx |
| [`manager.go`](./manager.go) | `Manager`: commit, open, rewind, and the batch of applied BALs |
| [`trie.go`](./trie.go) | flushing, garbage collection, live pruning, the snapshot, kept tries and building a trie back |
| [`bal.go`](./bal.go) | `BALHistory`, `Recorder`, `Apply`, the BAL index and the BAL hash chain |
| [`state_migration.go`](./state_migration.go) | state trie migration, warm-up and statistics |
| [`database.go`](./database.go) | the `Database` interface over the trie database |
| [`iterator.go`](./iterator.go), [`dump.go`](./dump.go), [`sync.go`](./sync.go) | iterating and dumping a state, and scheduling a state trie download |

## Persistent data

The package stores its data through `storage/database`. Trie nodes and code go to the `statetrie` database and the snapshot to `snapshot`; pruning marks to the pruning mark freezer or `misc`, and the kept tries to `misc`; the BALs go to the `bal` database and, once old, the block freezer; the BAL index has its own database in `chaindata/balindex`. [storage](../../storage/README.md) describes their keys and how long each is kept.
