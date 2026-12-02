# storage

This directory is the persistent layer of a Kaia node: what the node keeps on disk, where, and in which form. [`database`](./database) holds the databases, the freezers and the key schema behind `DBManager`, through which the rest of the node reads and writes. [`statedb`](./statedb) holds the state trie and the nodes it keeps in memory before they are written.

## What a node stores

A node stores four kinds of data, and the difference between them decides how each is kept.

**Chain data** is the source: headers, bodies, receipts and, on a history node, the block access lists (BALs). It is appended by block number and never changes, since a Kaia block is final once written; only a rewind cuts the head. Nothing else can rebuild it, so old chain data is moved to cheaper disk, never deleted.

**State** is what executing the chain produces: the account and storage tries, contract code and the snapshot. It changes every block, so old state is deleted rather than moved, and any of it can be rebuilt by re-executing the chain.

**Indexes** answer lookups the chain data cannot answer by number: a tx hash to its block, a block hash to its number, the bloom bits for log filters, and the BAL index. Each is written with the block it indexes and can be rebuilt from the chain data, so once a block is old an index entry is rewritten in a smaller form.

**Metadata** is a small set of values under fixed keys: the head markers, the chain config, the database version and directories, the progress of background work and the data of the kaiax modules. It is overwritten in place and cannot be rebuilt.

## Where it is stored

Most data is in key-value databases under `chaindata/`, one instance per data type: `header`, `body`, `receipts`, `txlookup`, `statetrie`, `snapshot`, `misc`, `bridgeservice`, and `bal` on a history node. They are LevelDB by default and belong on a fast disk. With `--db.single` all of them share one database, and so one key space. `misc` is the instance for everything that has no instance of its own: most metadata, the bloom bits, the pruning marks and the keys of the kaiax modules.

Chain data older than the chain window is kept in the block freezer, `<ancient>/chain`, where `<ancient>` is `chaindata/ancient` or the directory `--datadir.ancient` names. The freezer is a set of append-only tables, one per kind of item, in which item `n` is block `n` and is read with one positioned read. It needs no fast disk, so it can sit on a large, slow one. A second freezer, `<ancient>/pruning`, holds the pruning marks of the state.

Two stores stand apart. The BAL index of a history node is a LevelDB of its own in `chaindata/balindex`, opened on first use. The flat trie of `--state.experimental-flat-trie` keeps the state in `chaindata/flattrie`, an MDBX database whose format belongs to kaia-erigon.

## Chain

Every chain key starts with a prefix and the block number in big endian, then the block hash: a header is `h + num + hash`, a body `b + num + hash`, receipts `r + num + hash`. Keys therefore sort by block number, and a non-canonical block of the same number is stored beside the canonical one. Which block is canonical is a separate entry, `h + num + n`, holding the hash; a block hash leads back to its number through the index entry `H + hash`.

Receipts have three formats, told apart by the first byte: the full RLP list of older versions, which starts at `0xc0` or above; slim (`0x01`), which leaves out the blooms, since they follow from the logs; and derived (`0x02`), which also leaves out every field the block and its transactions give, and is read together with the body. New receipts are written in the full format and take a smaller one when they are frozen.

A history node also stores the BAL of every block, in the `bal` instance: the writes under `j + num + hash`, the reads under `J + num + hash` unless `--bal.skip-reads` is set, and under `AccessListRange` the range of blocks whose BALs are all stored ([`db_manager_bal.go`](./database/db_manager_bal.go)). How the BALs are used is in [blockchain/state](../blockchain/state/README.md).

### Freezing

A block stays in the key-value databases while it is in the chain window, the last `--db.freezer.threshold` blocks (172,800 by default). Older canonical blocks are moved to the block freezer by the freeze loop, in batches of up to 30,000 blocks ([`db_manager_freezer.go`](./database/db_manager_freezer.go)). For each batch it appends the blocks to every freezer table, syncs the tables, records the freezer directory in `misc` (`AncientDir`), and then deletes the blocks from the key-value databases, headers last. A crash in between leaves copies behind, which the next start finds by their canonical hashes and deletes. Since a read looks in the key-value databases first and in the freezer next, checking the hash or that the block is canonical, a block can be read at every step.

The freezer stores each item as small as it can be restored: a header without its parent hash and number, which are the previous item's hash and the item number; receipts in the derived format, or slim if deriving does not restore them exactly. The BAL tables start at the block the history node started keeping BALs, while the others start at the genesis.

Once the freezer has caught up with the chain window, the freeze loop cleans up what the frozen blocks left in the other databases, keeping the progress of each step in `misc` so that a restart goes on from there. It rewrites the tx lookups of frozen blocks without the block hash (`SlimTxLookups`), rewrites the bloom bits of frozen sections without the section head (`FrozenBloomSections`), deletes the legacy istanbul snapshots and governance items of frozen blocks (`LegacyKeysDeleted`), and compacts the key ranges the frozen blocks freed, 100,000 blocks at a time (`FrozenCompacted`).

The chain window is at least max(128, twice `--state.block-interval`), so that the blocks a crash recovery rewinds to are still in the key-value databases. The freezer is off with `--db.single`, the memory or DynamoDB engine, or a secondary RocksDB; then all chain data stays in the key-value databases.

Freezing is one-way for older versions: once a block is frozen, a version without the freezer cannot open the database. `ken db unfreeze` moves the frozen blocks back, and with `--restore` also rewrites everything in the formats older versions read.

## State

The state of a block is the root of its state trie. Trie nodes are stored in `statetrie` under their hash, and contract code under `c + code hash`. Most of the state is written to disk only every `--state.block-interval` blocks; in between, the trie nodes stay in memory in [`statedb`](./statedb), which writes the oldest of them early when they outgrow the cache. An archive node writes the state of every block.

Without live pruning, the state written to disk is never deleted. With `--state.live-pruning`, nodes are keyed by ExtHash instead: the hash with a 7-byte counter, so that a node two blocks wrote has two keys and one can be deleted without the other. When block `num+1` makes a node of the state of `num` obsolete, a pruning mark `Pruning- + num + ExtHash` records it, and the pruning loop deletes the nodes of the marks older than the state window, `--state.live-pruning-retention` blocks. With the freezer on, the marks of each flush go to the pruning mark freezer as one item and are consumed from its tail; otherwise they are in `misc`.

The snapshot in the `snapshot` instance keeps the accounts (`a + account hash`) and slots (`o + account hash + slot hash`) of the head state flat, so that reads need not walk the trie; its control keys there record its root, the diff layers saved at shutdown and the progress of its generation.

A state migration (`admin_startStateMigration`) copies the trie of a block to a new instance, `statetrie_migrated_N`. While it runs, nodes and code are written to both instances and read from the new one first; when it ends, the new one takes the old one's place.

A history node keeps the BAL of every block instead of every state. The trie of an older block is built from the stored trie of a later block by setting back what the BALs in between changed, and the nodes it shares with the stored trie are kept from pruning, recorded in `misc` under `bal-kept-tries` ([`blockchain/state/trie.go`](../blockchain/state/trie.go)).

## Indexes

A tx lookup, `l + tx hash` in `txlookup`, gives the block hash, number and index of a transaction; for a frozen block it leaves out the block hash, which is the canonical hash of the number. The bloom bits in `misc`, `B + bit + section + section head`, serve log filters by section of blocks; a frozen section leaves out the head. The block hash to number entry, `H + hash`, lives with the headers.

A history node also indexes its BALs in `balindex`: every changed account field and every written slot maps to the blocks that changed it, in chunks keyed by `kind + address [+ slot] + ^first`. The first block is inverted so that the newest chunk sorts first, and a seek to `^N` finds the last change at or before block `N`.

## Metadata

The head markers (`LastHeader`, `LastBlock`, `LastFast` and their backups) live in `header`. Everything else is in `misc`: the chain config under `klay-config- + genesis hash`, the database version, the directory of each instance, the state migration, the freezer directories, the progress of the freeze loop and of live pruning, and the bad blocks.

The kaiax modules get `misc` as their `ChainKv` and define their keys themselves: [valset](../kaiax/valset/README.md), [headergov](../kaiax/gov/headergov/README.md), [staking](../kaiax/staking/README.md), [supply](../kaiax/supply/README.md) and [vrank](../kaiax/vrank/README.md). The istanbul snapshots (`snapshot + hash`) and governance items (`governance + num`) that came before these modules are no longer written; valset still falls back to the snapshots, and the freezer deletes those of frozen blocks.

## Keys

The keys of one instance share one key space, and with `--db.single` all of them share one. A new key must neither start with another key nor be the start of one. Older keys already break this rule (`LastBlock` and `LastBlockBackup`, `Pruning-` and `PruningEnabled`, and with `--db.single` the one-letter prefixes such as `c` against `count`); they are told apart only by their length. Keys that are no longer written keep their prefixes reserved. The keys are defined in [`database/schema.go`](./database/schema.go), [`db_manager_freezer.go`](./database/db_manager_freezer.go) and [`db_manager_bal.go`](./database/db_manager_bal.go), and the freezer tables in [`ancient_scheme.go`](./database/ancient/ancient_scheme.go). Numbers in keys are big endian, except in `governance + num`, `council + num` and `stakingInfo + num`.

## Not stored

What can be computed from stored data is not stored. The total blockscore of a block is the genesis blockscore plus the block number, since every later block has blockscore 1; older versions stored it under `h + num + hash + t`, and the freezer deletes those entries, though p2p messages still carry it for older peers. The same reasoning leaves out the parent hash and number of a frozen header, the blooms of slim and derived receipts, the derived fields of derived receipts, and the block hash of a slim tx lookup.
