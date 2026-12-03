# blockchain/state

This package runs transactions on the state of a block, and keeps the states of the blocks the chain writes so that they can be opened again. The state trie itself, how its nodes are encoded, hashed, cached and written, is [`storage/statedb`](../../storage/statedb); this package decides which states are kept as tries: when the nodes of a state are flushed to disk, when they leave memory, and when they are pruned.

## State

`state(N, key)` is the value of `key` after block `N`.

```
state(0, key) = the genesis value of key
                (empty for an account, zero for a slot, if the genesis does not set it)
state(N, key) = the value block N set, if block N changed key
              = state(N-1, key), otherwise
```

| Read | Key | Value |
|---|---|---|
| `GetAccount(addr)` | `common.Address` | `account.Account` |
| `GetState(addr, slot)` | `common.Address`, `common.Hash` | `common.Hash` |
| `GetCode(addr)` | `common.Address` | `[]byte` |

## StateDB

`StateDB` holds `state(N)`: its getters are `state(N, key)`, and its writes make `state(N+1)`. It reads from and writes to the [data structures](#data-structures).

- **Reader.** The [snapshot](#snapshot), or on a history node, for a block without its trie, the [BAL](#bal) history; `Open` sets which. What the reader does not serve is read from the [state trie](#state-trie). A state opened from the BAL history has no trie (`NewReadOnly`): it cannot be hashed, committed, proved or iterated.
- **Writes.** Made by running txs, or by applying a BAL: `ApplyBAL` sets the last values of a BAL, `ApplyBALBefore(k)` those of the indices below `k`. Each change goes to the journal, so a reverted call or tx is undone. `Finalise`, at the end of each tx, writes the changes to the tries in memory, unhashed, and clears the journal; `IntermediateRoot` hashes them; `Commit` writes the trie nodes to the trie database in memory, and the `Manager` decides when they go to disk ([Block processing](#block-processing)).
- **BAL recording.** After `StartBAL`, reads are recorded as they happen and writes at the end of each index. The reads of a dropped tx are dropped, so a block producer and a validator record the same BAL.

The cache is one `stateObject` per account touched, in `stateObjects[addr]`.

### Account

- **Cache**: `account`; and `selfDestructed`, `deleted`, `created`, what the current tx did to it.
- **Read**: `account` → the reader (snapshot: `"a" || keccak(addr)`; BAL: the whole account record, with the balance, nonce and code looked up apart) → the account trie, `keccak(addr)`.
- **Write**: `SetBalance`, `SetNonce`, ... → `account` → `Finalise`: the account trie leaf, or its deletion → `Commit`: account trie nodes to the trie database, in memory.

### Storage

- **Cache**: `dirtyStorage`, the slots the current tx changed; `originStorage`, the slots read, at their values at the start of the tx; `storageTrie`, opened from the storage root when first needed.
- **Read**: `dirtyStorage` → `originStorage` → the reader (snapshot: `"o" || keccak(addr) || keccak(slot)`; BAL: the last change of the slot) → the storage trie, `keccak(slot)`.
- **Write**: `SetState` → `dirtyStorage` → `Finalise`: the storage trie leaf, and `originStorage` → `IntermediateRoot`: the new storage root into the account → `Commit`: storage trie nodes to the trie database, in memory.

### Code

- **Cache**: `code`, and `dirtyCode`, whether it changed.
- **Read**: `code` → the reader (snapshot: none; BAL: the last code change) → `ContractCode(codeHash)`, from the `statetrie` database.
- **Write**: `SetCode` → `code` and the code hash in `account` → `Finalise`: the code hash in the account trie leaf → `Commit`: `WriteCode` to the `statetrie` database, on disk.

## Data structures

`state(N, key)` is held in three forms. Each answers it for different `N`, and gives different data with it:

- **State trie**: `state(N, key)` for a block whose trie is kept, by walking down from the root in header `N`. It also gives the state root, proofs, iterating and dumping the state, and committing a new state.
- **Snapshot**: `state(N, key)` in one lookup, for the head and the 128 blocks before it.
- **BAL**: the keys block `N` changed and the values it set, the step from `state(N-1)` to `state(N)`. On a history node, the BALs of every block give `state(N, key)` for any past `N`, from the last change at or before `N`.

### State trie

The state trie of block `N` is one account trie, and one storage trie for each account with storage. They are separate Merkle Patricia tries:

- **Account trie**: opened from `header.Root` of block `N`. A leaf maps `keccak(address)` to the RLP of the account, its type first (none for a legacy account).
- **Storage trie**: opened from the storage root in the account. A leaf maps `keccak(slot)` to the RLP of the value without its leading zeros; a zero slot has no leaf.
- **Code**: in no trie, but in the same `statetrie` database, under `"c" || codeHash` (older databases also under the bare hash). No node points to it; it is found by the code hash in the account.

How the tries are kept:

- **Separate instances.** A trie reads a leaf value as plain bytes, so the account trie never leads to a storage trie; `StateDB` decodes the account and opens its storage trie from the storage root.
- **One store.** The nodes of every trie of every block are in the `statetrie` database under their hashes, shared between blocks where unchanged; a root is found only in its header.

What the root gives:

- **Validity.** A block whose `state(N)` does not hash to `header.Root` is invalid.
- **Checking a state.** A `state(N)` built from the BALs is right if it hashes to `header.Root`.
- **Proofs and sync.** The nodes on the path to a key prove its value; a node downloads `state(N)` from peers node by node from the root.

### Snapshot

The snapshot is `state(N)` as flat key-value pairs, for the head and the 128 blocks before it:

- **Account**: `"a" || keccak(address)` to the account, encoded as in the account trie.
- **Slot**: `"o" || keccak(address) || keccak(slot)` to the value, encoded as in the storage trie.
- **Code**: none; read from the `statetrie` database.

How it is kept:

- **Layers.** A disk layer holds the state of one block in the `snapshot` database. Each of the last 128 blocks is a diff layer in memory over it; older diff layers are merged into the disk layer.
- **Generation.** The disk layer is built from the state trie in the background. What it has not reached yet, or a stale layer, is read from the trie.

What it gives:

- **One lookup.** A read is one key lookup instead of a walk down the trie.
- **No root.** It is not hashed; hashing, committing and proving go through the trie.

### BAL

The block access list (BAL) of block `N` is the step from `state(N-1)` to `state(N)`, with what the block read:

- **Writes**: for each account and slot the block changed, the value after every index that changed it. Index `0` is `InitializeState`, index `i+1` the i-th tx, and `len(txs)+1` `FinalizeState`. The balance, nonce, code and slots are listed one by one; the whole account when a Kaia-specific field changes or the account is created; and the indices at which an account is deleted or its storage cleared.
- **Reads**: the accounts the block only read, and the slots it read but did not change. They are not part of the hash of the BAL.

How it is kept:

- **Stored.** On a history node only: the writes and the reads of each block apart, in the `bal` database and, once old, the block freezer. The reads are skipped with `--bal.skip-reads`.
- **Indexed.** On a history node, by field: for each balance, nonce, code, whole account, deletion and slot, the blocks that changed it.
- **Checked.** On this branch the header does not commit to the BAL; a BAL from a peer is checked against the BAL hash chain (see [History node](#history-node)).

What it gives:

- **The next state.** `state(N)` is `state(N-1)` with the last value of each write of block `N`.
- **The state inside a block.** The writes below index `k` give the state before the tx at index `k`, for tracing.
- **A past state.** On a history node, `state(N, key)` is the last write to `key` at or before `N`, one seek in the index, or the base value if none.

## Manager

`Manager` keeps the states of one chain. It holds the trie database, the snapshot and, on a history node, the BAL history and the batch of applied BALs. The chain goes through it to open a state, commit one, and rewind: `Commit(block, sdb)` commits the state of a written block and decides whether it is flushed, and `Written(block, sdb)` stores its BAL on a history node.

### Opening a state

`Open(header, use)` returns a `StateDB` of a block for a use:

| Use | Opens |
|---|---|
| `ForRead` | the state trie if stored; otherwise, on a history node, the BAL history, read-only |
| `ForTrie` | the state trie, to execute a block without writing it; fails if the trie is gone, with no fallback to the BAL history |
| `ForBuild` | the state trie, to build the next block on it; with live pruning the nodes it makes obsolete are marked, and on a history node the BAL is recorded |
| `ForExec` | like `ForBuild`, to insert the next block by executing it |
| `ForApply` | like `ForExec`, to insert the next block by applying its BAL; on a history node, the state of the batch |
| `ForPrefetch` | a throwaway state whose reads load trie nodes into the cache |

A block whose trie is gone is opened only on a history node, from the BAL history. On other nodes, `node/cn` re-executes the blocks after the nearest stored state to get it.

### Lifecycle

- **New.** The chain makes its `Manager` in `NewBlockChain`. On a history node it opens the BAL history: the stored BALs, the BAL index and the base state the index starts from.
- **Start.** Opens the snapshot of the head state, and starts the loops: garbage collection of the states leaving memory, live pruning, saving the trie node cache if configured, and indexing the BALs on a history node. A state migration the node stopped in is resumed.
- **Stop.** Stops the loops, journals the snapshot, and flushes the head state and the state the snapshot is based on, so that the node restarts on them. An archive node has every state on disk already and skips the flush.
- **ResetHead.** Moves the head to a block whose state is on disk, and rebuilds the snapshot for it in the background.

### Block processing

To be written: committing and flushing (the block interval, the staking update interval of WeightedRandom, the memory limit and the flush at stop), garbage collection, live pruning, applying BALs in a batch, and rewinding.

## History node

A history node (`--gcmode history`) keeps the state tries of the recent blocks only, with live pruning, and the BAL of every block, from which it reads the state of any older block. Next to an archive node it takes a fraction of the space, and pays for it with a slower read of an old state and no trie for it unless one is built.

### What it keeps

- **The recent state tries**, like a full node with live pruning. A history node started on a new database turns live pruning on whatever `--state.live-pruning` says.
- **The BAL of every block**: the BAL it was inserted with, or the one recorded while it executed the block. The writes are always kept; the reads unless `--bal.skip-reads` is set. `BALHistory` keeps the range of consecutive blocks whose BALs are all stored; a BAL outside the range, such as one regenerated for an earlier block, joins it once the blocks in between are stored.
- **The BAL index**: for every account field and slot, the blocks that changed it. A written block is indexed at once; the index loop indexes the BALs stored otherwise, as after a restart or a regeneration.
- **The base**: the state of the block before the first stored BAL, from which the index starts. For a node that kept BALs from the genesis, it is the genesis state.

### Syncing

A history node syncs from the genesis by applying the BALs of the blocks instead of executing them, up to the last block of the BAL hash chain; past that, it executes the blocks like any node. With `--sync.execute` it executes every block. Archive and full nodes and consensus nodes always execute.

- **Fetching.** The downloader fetches the BALs and receipts of the blocks from peers that announced holding them (`datasync/balsync`).
- **Checking.** Each BAL is checked against the BAL hash chain before it is applied. The hash chain is a signed chain of the hashes of the BALs up to a block, shipped as the npm package `@kaiachain/bal-hashchain`; a peer whose BAL does not match is dropped.
- **Applying in a batch.** `ForApply` keeps one `StateDB` across blocks: each BAL is applied to it without hashing, and the block is written. The state is hashed and checked against the header root only at a block whose state must be flushed (`Check`), or when the chain stops applying (`Settle`). A wrong root drops the batch with a `RollbackError`, and the chain rolls back to the last checked block.

### Reading a past state

When the trie of a block is gone, or live pruning may have deleted nodes under its root, `OpenBALState` opens a read-only state of the block from the BAL history: the value of a field at block `N` is the one set by the last block at or before `N` that changed it, found with one seek in the BAL index, or the base value if no block did. Such a state serves reads and calls, but has no trie: proofs, dumps and storage iteration need one built.

### Building a trie back

When a block needs a state trie that is gone, as for a rewind or `ken db build-trie`, `BuildTrieBack` builds it from the stored trie of a later block, setting back every account and slot the BALs in between changed. The nodes the built trie shares with the stored one would be deleted by live pruning as the chain moves on, so they are kept (`KeepTrie`, recorded under `bal-kept-tries`).

### Switching modes

A node may switch modes on the same database. A database started as full or archive keeps its pruning setting when it is run as a history node; the BALs of the blocks it ran without are regenerated with `ken db regen`.

### Commands

- `ken db regen`: regenerates the BALs of past blocks, by executing them from the stored states or the genesis, or by importing those of another node checked against the hash chain; it can also verify stored BALs or add their reads.
- `ken db build-trie N`: builds the state trie of block `N` from the BAL history and keeps it from pruning.
- `ken db rebuild`: applies the stored BALs from the genesis without executing, into a new live pruned chain database.
- `ken db hashchain`: builds, signs or checks the BAL hash chain.
- `ken db stat`: summarizes the stored BALs.

## Persistent data

The package stores its data through `storage/database`. Trie nodes and code go to the `statetrie` database and the snapshot to `snapshot`; pruning marks to the pruning mark freezer or `misc`, and the kept tries to `misc`; the BALs go to the `bal` database and, once old, the block freezer; the BAL index has its own database in `chaindata/balindex`.

Which blocks keep what:

- **State trie**: in memory for the last `TriesInMemory` (128) blocks; on disk for every block on an archive node, otherwise for about every `--state.block-interval` blocks, and only the recent ones with live pruning. [Block processing](#block-processing) says when a state is flushed and pruned.
- **Snapshot**: the disk layer, at or just below the head, and the diff layers of the last 128 blocks in memory.
- **BAL**: every block, on a history node only.

[storage](../../storage/README.md) describes the keys and how long each database keeps its data.
