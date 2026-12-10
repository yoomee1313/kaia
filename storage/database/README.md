# storage/database

This package opens the database engines of a node and gives access to the data in them by table. It does not know what the data means: each type of data belongs to an owner outside storage, such as `blockchain` or `storage/statedb`, which reads, writes and caches it.

## DBManager

`DBManager` opens and closes the engines, one per directory, or one shared by all in a single DB (`DBConfig.SingleDB`). It gives:

| Method | Use |
|---|---|
| `Table`, `Attach` | the tables of the owners (below) |
| `TryCatchUpWithPrimary` | catch up with the primary database, for a secondary one |
| `Close`, `GetDBConfig` | lifecycle and configuration |
| `Stat`, `Compact`, `CompactDir` | engine maintenance |
| `StartDBMigration` | copy every directory to another `DBManager` (`db-migration start`) |

The directories are:

| Directory | `DBEntryType` |
|---|---|
| `misc` | `MiscDB` |
| `header` | `headerDB` |
| `body` | `BodyDB` |
| `receipts` | `ReceiptsDB` |
| `statetrie` | `StateTrieDB` |
| `statetrie_migrated_N` | `StateTrieMigrationDB`, open only during a state trie migration; `N` is the block number of the migration, or the time it was made from this version on |
| `txlookup` | `TxLookUpEntryDB` |
| `bridgeservice` | `bridgeServiceDB` |
| `snapshot` | `SnapshotDB` |

## Tables

A table is one type of stored data. `DBManager.Table(id)` returns it as a `*Table` ([table.go](table.go)). An owner gives only the variable part of the key; the table knows the rest:

| Field | Meaning |
|---|---|
| `name` | for errors and for the reader |
| `dir` | the directory the table is in |
| `prefix`, `suffix` | the stored key is `prefix + key + suffix` |

An owner uses:

- `Table`: `Get`, `Has`, `Put`, `Delete`, `NewBatch` and `NewIterator` of one table. An iterator yields only the keys of the table.
- `NewTablesBatch(tables...)`: one batch that writes several tables of one directory at once.
- `Attach(key, init)`: a value kept with the database, made on the first call. Owners keep their caches in it, so that every user of one database shares them. A value with a `Close` method is closed with the database.

`Dirs` changes a directory as a whole. The `DBManager` implements it but does not show it; only `storage/statedb` uses it, to end a state trie migration:

- `ReplaceDir(old, new)`: put the directory `new` in the place of `old`, and drop `old`.
- `DropDir(dir)`: drop the directory.

Storage removes a dropped directory in the background. Its path stays in `migrationOldDBPath` until then, so if the database is closed first, the directory is removed the next time the database is opened, unless it is in use or the database is a secondary one.

`Get` returns an empty value as it is, so owners check the length.

The table is the boundary: owners do not build stored keys, and storage does not decode values. A function that uses one table takes the `*Table`; one that uses several takes the `DBManager`.

## Adding a table

1. Add a `TableID` under its owner, and its row to `tables`.
2. Pick a prefix that is not equal to, and does not start with or begin, the prefix of any other table. `init` checks this across all directories, since a single DB puts them in one key space; `knownOverlaps` lists the pairs kept from before the check, whose keys differ in length or suffix. The check skips tables with no prefix and the tables of the state trie migration directory.
3. Read and write it from its owner through `Table(id)`.

A row is never removed. A table no longer used keeps its row so that its keys stay reserved.

## Disk format

Each owner, except `storage` itself for `databaseDirs` and `migrationOldDBPath`, has a `TestDiskFormat` that writes one value through each of its writing accessors and compares every stored key and value with its `testdata/disk-format.txt`, using `CheckDiskFormatForTest`. A change to that file is a change of the format of existing databases. If the change is on purpose, rewrite the file of the owner with:

```
go test ./<package of the test> -run TestDiskFormat -update
```

The test of `datasync/chaindatafetcher` is in `datasync/chaindatafetcher/kafka`.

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

An engine is a `Database`, which only the `DBManager` uses.
