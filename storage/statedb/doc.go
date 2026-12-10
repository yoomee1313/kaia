// Copyright 2018 The klaytn Authors
// Copyright 2016 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.
//
// This file is derived from ethstats/ethstats.go (2018/06/04).
// Modified and improved for the klaytn development.

/*
Package statedb implements the Merkle Patricia Trie structure used for state object trie.
This package is used to read/write data from/to the state object trie.

# Overview of statedb package

There are 3 key types in this package: StateTrie, TrieBuilder and Database.

StateTrie is the account or storage trie of a state, whose keys are addresses or
slots. It is a Merkle Patricia Trie with key hashing, or the flat trie if it is enabled. Hashing
the keys using keccak256 prevents calling code from creating long chains of nodes
that increase the access time.

The iteration, the proofs and the nodes go by the hashes of the keys, as snap sync
and the snapshot need them. The Merkle Patricia Trie itself is not exported.

TrieBuilder builds a trie of a state, or a part of it, from the hashes of its keys.

Database is an intermediate write layer between the trie data structures and
the disk database. The aim is to accumulate trie writes in-memory and only
periodically flush a couple tries to disk, garbage collecting the remainder.

# Source Files

Related functions and variables are defined in the files listed below
  - cache.go          : Implementation of the trie node caches, with cache_*.go
  - database.go       : Implementation of Database, its garbage collection and pruning
  - encoding.go       : Implementation of 3 encodings: KEYBYTES, HEX and COMPACT
  - errors.go         : Errors used in this package
  - flat_trie.go      : Implementation of StateTrie on the flat trie
  - hasher.go         : Implementation of recursive and bottom-up hashing
  - iterator.go       : Implementation of key-value trie iterator that traverses a trie
  - jobs.go           : Background jobs on a state, like the warm-up
  - migration.go      : Implementation of the state trie migration
  - node.go           : Implementation of 4 types of nodes, used in Merkle Patricia Trie
  - proof.go          : Verification of Merkle Patricia Proofs
  - schema.go         : Keys and accessors of the data on disk
  - secure_trie.go    : Implementation of StateTrie on the Merkle Patricia Trie
  - stacktrie.go      : Implementation of StackTrie, which hashes sorted keys
  - state_iterator.go : Iteration over all nodes and code of a state
  - state_trie.go     : StateTrie and how Database opens it
  - sync.go           : Implementation of state trie sync, with sync_bloom.go
  - trie.go           : Implementation of Merkle Patricia Trie and TrieBuilder
*/
package statedb
