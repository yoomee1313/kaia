// Copyright 2018 The klaytn Authors
// This file is part of the klaytn library.
//
// The klaytn library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The klaytn library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the klaytn library. If not, see <http://www.gnu.org/licenses/>.

/*
Package database implements various types of databases used in Kaia.
This package is used to read/write data from/to the persistent layer.

# Overview of database package

DBManager opens the database engines of a node, one per directory, and gives
access to the data in them by table (Tables). Each table belongs to an owner
outside storage, which reads, writes and caches its data. See README.md.

Source Files

  - db_manager.go            : DBManager and databaseManager, the engines of the directories
  - table.go                 : Tables, the Database of one table, and the state trie directory swaps
  - interface.go             : Database, Batch and the engine interface kvStore
  - schema.go                : TableID and the row of every table
  - db_migration.go          : copying every directory to another DBManager
  - freezer.go               : placing and opening the freezers of the owners, and copying them in a DB migration
  - leveldb_database.go, pebbledb_database.go, rocksdb_database.go, badger_database.go,
    dynamodb.go, memory_database.go, sharded_database.go : the engines
*/
package database
