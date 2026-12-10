# storage/database

This package opens the database engines of a node and gives access to the data in them by table. It does not know what the data means: each type of data belongs to an owner outside storage, such as `blockchain` or `storage/statedb`, which reads, writes and caches it.

## DBManager

`DBManager` opens and closes the engines, one per directory, or one shared by all in a single DB (`DBConfig.SingleDB`). It is a `Tables`, plus what manages the engines themselves:

| Method | Use |
|---|---|
| `Table`, `NewTablesBatch`, `Attach`, `Replace`, `Truncate` | the `Tables` of the owners (below) |
| `Close`, `GetDBConfig` | lifecycle and configuration |
| `Stat`, `Compact`, `CompactDir`, `TryCatchUpWithPrimary` | engine maintenance |
| `StartDBMigration` | copy every directory to another `DBManager` (`db-migration start`) |
| `GetMiscDB`, `GetMemDB` | the raw `misc` engine and the memory engine, for tests that check stored keys |

The directories are:

| Directory | `DBEntryType` |
|---|---|
| `misc` | `MiscDB` |
| `header` | `headerDB` |
| `body` | `BodyDB` |
| `receipts` | `ReceiptsDB` |
| `statetrie` | `StateTrieDB` |
| `statetrie_migrated_N` | `StateTrieMigrationDB`, open only during a state trie migration |
| `txlookup` | `TxLookUpEntryDB` |
| `bridgeservice` | `bridgeServiceDB` |
| `snapshot` | `SnapshotDB` |

## Tables

A table is one type of stored data. An owner names it by its `TableID` and gives only the variable part of the key; storage knows the rest from the row of the table in `tables` ([table.go](table.go)):

| Field | Meaning |
|---|---|
| `name`, `owner` | for errors and for the reader |
| `db` | the directory the table is in |
| `prefix`, `suffix` | the stored key is `prefix + key + suffix` |
| `layout` | the form of `key`: any bytes, none (one value), a block number, a block number and hash, or a hash |

`Tables` gives an owner:

- `Table(id)`: a `Database` of the table. Its keys are the variable part only, and an iterator yields only the keys of the table.
- `NewTablesBatch(ids...)`: one batch that writes several tables of one directory at once.
- `Attach(key, init)`: a value kept with the database, made on the first call. Owners keep their caches in it, so that every user of one database shares them. A value with a `Close` method is closed with the database.
- `Replace(olds, news)`, `Truncate(ids...)`: swap in or drop the state trie migration directory, for `storage/statedb`.

Reading follows two rules:

- An empty value counts as no value, as it always did for these keys, except in the tables of `emptyValued`: the bloom bits of a bit set in no block compress to nothing.
- A key that does not fit the layout of its table is an error.

The table is the boundary: owners do not build stored keys, and storage does not decode values. A package that only reads and writes its tables takes a `Tables`, not a `DBManager`.

## Adding a table

1. Add a `TableID` before `tableIDSize`, and its row to `tables`.
2. Pick a prefix that is not equal to, and does not start with or begin, the prefix of any other table. `init` checks this across all directories, since a single DB puts them in one key space; `knownOverlaps` lists the pairs kept from before the check, whose keys differ in length or suffix.
3. Read and write it from its owner through `Table(id)`.

A row is never removed. A table no longer used keeps its row so that its keys stay reserved.

## Disk format

Each owner has a `TestDiskFormat` that writes one value through each of its writing accessors and compares every stored key and value with its `testdata/disk-format.txt`, using `CheckDiskFormatForTest`. A change to that file is a change of the format of existing databases. If the change is on purpose, rewrite the file of the owner with:

```
go test ./<owner> -run TestDiskFormat -update
```

## Engines

| Engine | File |
|---|---|
| LevelDB | `leveldb_database.go` |
| PebbleDB | `pebbledb_database.go` |
| RocksDB | `rocksdb_database.go` (build tag `rocksdb`) |
| BadgerDB | `badger_database.go` |
| DynamoDB | `dynamodb.go` |
| memory | `memory_database.go` |
| sharded | `sharded_database.go`, the state trie directory split into shards |

An engine is a `kvStore`: a `Database` plus stats, compaction, metrics and `Close`, which only the `DBManager` uses.
