// Copyright 2025 The Kaia Authors
// This file is part of the Kaia library.
//
// The Kaia library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The Kaia library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the Kaia library. If not, see <http://www.gnu.org/licenses/>.

package statedb

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/erigontech/erigon-lib/kaiatrie"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
)

// flatTrieKey is the key of the flat trie attached to a database.
type flatTrieKey struct{}

// noFlatTrie is attached to a database used without a flat trie.
type noFlatTrie struct{}

// OpenFlatTrie opens the flat trie in the directory "flattrie" of the database
// and attaches it to dbm, which closes it. A single DB or a memory database
// without a directory has no flat trie.
func OpenFlatTrie(dbm database.DBManager) error {
	cfg := dbm.GetDBConfig()
	if cfg.SingleDB || cfg.Dir == "" {
		return nil
	}
	dir := filepath.Join(cfg.Dir, "flattrie")
	logger.Info("Opening DomainsManager", "dir", dir)
	dm, err := kaiatrie.NewDomainsManager(dir, logger, nil)
	if err != nil {
		return err
	}
	if dbm.Attach(flatTrieKey{}, func() any { return dm }) != dm {
		dm.Close()
		return errors.New("statedb: flat trie opened after the database was used without it")
	}
	return nil
}

// writeState writes the state of root, of block number, to disk, with the
// changes of the flat trie.
func (db *Database) writeState(root common.Hash, number uint64) error {
	if err := db.Commit(root, true, number); err != nil {
		return err
	}
	logger.Trace("Committed the state trie into the disk", "blocknum", number)

	if dm := db.flat; dm != nil {
		if err := dm.CommitWrites(); err != nil {
			return err
		}
		logger.Info("Committed domains manager changes into the disk", "blocknum", number)
	}
	return nil
}

// CanRewriteGenesis reports whether the genesis state can be written again on a
// chain past the genesis block, which the flat trie does not allow.
func (db *Database) CanRewriteGenesis() bool {
	return db.flat == nil
}

// blockNumberFromRoot returns the number of the block of the state root, which
// the flat trie reads the state as of.
func blockNumberFromRoot(dm *kaiatrie.DomainsManager, root common.Hash) (uint64, error) {
	// Skip if empty (i.e. temporary) trie or at genesis block.
	if common.EmptyHash(root) || root == types.EmptyRootHash {
		return 0, nil
	}

	num, ok, err := dm.ReadBlockNumByRoot(root.Bytes())
	if err != nil {
		logger.Warn("cannot find block number from stateRoot", "root", root.Hex(), "err", err)
		return 0, err
	} else if ok {
		return num, nil
	} else {
		logger.Warn("cannot find block number from stateRoot", "root", root.Hex(), "err", nil)
		return 0, fmt.Errorf("block number not found for root %s", root.Hex())
	}
}

// flatTrie returns the flat trie attached to db, or nil if there is none.
func flatTrie(db database.DBManager) *kaiatrie.DomainsManager {
	dm, _ := db.Attach(flatTrieKey{}, func() any { return noFlatTrie{} }).(*kaiatrie.DomainsManager)
	return dm
}

// errFlatTrieUnsupported is returned for the Merkle nodes, proofs and diffs, as
// the flat trie keeps no Merkle nodes.
var errFlatTrieUnsupported = errors.New("not supported by the flat trie")

type flatAccountTrie struct {
	dm *kaiatrie.DomainsManager
	dt *kaiatrie.DeferredAccountTrie

	baseNum uint64
}

// newFlatAccountTrie opens the account trie of root, which reads the state as
// of the block of root.
func newFlatAccountTrie(dm *kaiatrie.DomainsManager, root common.Hash, opts *TrieOpts) (*flatAccountTrie, error) {
	if opts == nil {
		opts = &TrieOpts{}
	}
	blockNum, err := blockNumberFromRoot(dm, root)
	if err != nil {
		return nil, err
	}
	dt := kaiatrie.NewDeferredAccountTrie(dm, root.Bytes(), blockNum, opts.CommitGenesis)
	return &flatAccountTrie{dm: dm, dt: dt, baseNum: blockNum}, nil
}

func (t *flatAccountTrie) GetKey(key []byte) []byte {
	// Because flatNodeIterator returns the unhashed key, no need to lookup preimage.
	return key
}

func (t *flatAccountTrie) TryGet(key []byte) ([]byte, error) {
	return t.dt.Get(key)
}

func (t *flatAccountTrie) TryUpdate(key, value []byte) error {
	return t.dt.Put(key, value)
}

func (t *flatAccountTrie) TryUpdateWithKeys(key, hashKey, hexKey, value []byte) error {
	return t.TryUpdate(key, value)
}

func (t *flatAccountTrie) TryDelete(key []byte) error {
	// Wipe contract storage
	if err := t.dt.DeleteAccountStorage(key); err != nil {
		return err
	}
	return t.dt.Put(key, nil)
}

func (t *flatAccountTrie) Hash() common.Hash {
	h, err := t.dt.Hash()
	if err != nil {
		logger.Error("Failed to hash account trie", "err", err)
		return common.Hash{}
	}
	return common.BytesToHash(h[:])
}

func (t *flatAccountTrie) HashExt() common.ExtHash {
	return t.Hash().ExtendZero()
}

func (t *flatAccountTrie) Commit(onleaf LeafCallback) (common.Hash, error) {
	h, err := t.dt.Commit()
	if err != nil {
		return common.Hash{}, err
	}
	return common.BytesToHash(h[:]), nil
}

func (t *flatAccountTrie) CommitExt(onleaf LeafCallback) (common.ExtHash, error) {
	h, err := t.Commit(onleaf)
	if err != nil {
		return common.ExtHash{}, err
	}
	return h.ExtendZero(), nil
}

func (t *flatAccountTrie) NodeIterator(start []byte) NodeIterator {
	dit, err := kaiatrie.NewAccountIterator(t.dm, t.baseNum)
	if err != nil {
		logger.Error("Failed to create flatAccountTrie.NodeIterator", "err", err)
		return &emptyNodeIterator{}
	}
	return &flatNodeIterator{dit: dit}
}

func (t *flatAccountTrie) Prove(hashes ...[]byte) ([][]byte, error) {
	return nil, errFlatTrieUnsupported
}

func (t *flatAccountTrie) DiffIterator(base StateTrie) (*Iterator, error) {
	return nil, errFlatTrieUnsupported
}

func (t *flatAccountTrie) Copy() StateTrie {
	return t
}

func (t *flatAccountTrie) TryGetNode(path []byte) ([]byte, int, error) {
	return nil, 0, errFlatTrieUnsupported
}

type flatStorageTrie struct {
	dm *kaiatrie.DomainsManager
	dt *kaiatrie.DeferredStorageTrie

	addr    common.Address
	baseNum uint64
}

// OpenStorage opens the storage trie of root of the account of addr, which reads
// and writes through the account trie t.
func (t *flatAccountTrie) OpenStorage(addr common.Address, root common.ExtHash) (StateTrie, error) {
	dt := kaiatrie.NewDeferredStorageTrie(t.dt, addr.Bytes(), root.Unextend().Bytes())
	return &flatStorageTrie{dm: t.dm, dt: dt, addr: addr, baseNum: t.baseNum}, nil
}

func (t *flatStorageTrie) OpenStorage(common.Address, common.ExtHash) (StateTrie, error) {
	return nil, errors.New("not an account trie")
}

func (t *flatStorageTrie) GetKey(key []byte) []byte {
	// Because flatNodeIterator returns the unhashed key, no need to lookup preimage.
	return key
}

func (t *flatStorageTrie) TryGet(key []byte) ([]byte, error) {
	value, err := t.dt.Get(key)
	if err != nil {
		return nil, err
	}
	return rlp.EncodeToBytes(bytes.TrimLeft(value[:], "\x00"))
}

func (t *flatStorageTrie) TryUpdate(key, value []byte) error {
	_, slot, _, err := rlp.Split(value)
	if err != nil {
		return fmt.Errorf("failed to rlp decode: %w", err)
	}
	return t.dt.Put(key, slot)
}

func (t *flatStorageTrie) TryUpdateWithKeys(key, hashKey, hexKey, value []byte) error {
	return t.TryUpdate(key, value)
}

func (t *flatStorageTrie) TryDelete(key []byte) error {
	return t.dt.Put(key, nil)
}

func (t *flatStorageTrie) Hash() common.Hash {
	h, err := t.dt.Hash()
	if err != nil {
		logger.Error("Failed to hash storage trie", "err", err)
		return common.Hash{}
	}
	return common.BytesToHash(h[:])
}

func (t *flatStorageTrie) HashExt() common.ExtHash {
	return t.Hash().ExtendZero()
}

func (t *flatStorageTrie) Commit(onleaf LeafCallback) (common.Hash, error) {
	// Do not commit from StorageTrie. AccountTrie.Commit will eventually commit the storage updates.
	return t.Hash(), nil
}

func (t *flatStorageTrie) CommitExt(onleaf LeafCallback) (common.ExtHash, error) {
	// Do not commit from StorageTrie. AccountTrie.Commit will eventually commit the storage updates.
	return t.HashExt(), nil
}

func (t *flatStorageTrie) NodeIterator(start []byte) NodeIterator {
	dit, err := kaiatrie.NewStorageIterator(t.dm, t.addr.Bytes(), t.baseNum)
	if err != nil {
		logger.Error("Failed to create flatStorageTrie.NodeIterator", "err", err)
		return &emptyNodeIterator{}
	}
	return &flatNodeIterator{dit: dit, isStorage: true}
}

func (t *flatStorageTrie) Prove(hashes ...[]byte) ([][]byte, error) {
	return nil, errFlatTrieUnsupported
}

func (t *flatStorageTrie) DiffIterator(base StateTrie) (*Iterator, error) {
	return nil, errFlatTrieUnsupported
}

func (t *flatStorageTrie) Copy() StateTrie {
	return t
}

func (t *flatStorageTrie) TryGetNode(path []byte) ([]byte, int, error) {
	return nil, 0, errFlatTrieUnsupported
}

type emptyNodeIterator struct{}

func (nit *emptyNodeIterator) Next(bool) bool {
	return false
}

func (nit *emptyNodeIterator) Error() error {
	return nil
}

func (nit *emptyNodeIterator) Hash() common.Hash {
	return common.Hash{}
}

func (nit *emptyNodeIterator) Parent() common.Hash {
	return common.Hash{}
}

func (nit *emptyNodeIterator) Path() []byte {
	return nil
}

func (nit *emptyNodeIterator) Leaf() bool {
	return true
}

func (nit *emptyNodeIterator) LeafKey() []byte {
	return nil
}

func (nit *emptyNodeIterator) LeafBlob() []byte {
	return nil
}

func (nit *emptyNodeIterator) LeafProof() [][]byte {
	return nil
}

func (nit *emptyNodeIterator) AddResolver(database.DBManager) {
	// do nothing
}

// TODO: Add close() method
type flatNodeIterator struct {
	dit       kaiatrie.DomainsIterator
	isStorage bool

	lastKey   []byte
	lastValue []byte
	lastErr   error
}

func (nit *flatNodeIterator) Next(bool) bool {
	var ok bool
	nit.lastKey, nit.lastValue, ok, nit.lastErr = nit.dit.Next()
	if nit.isStorage {
		nit.lastValue, _ = rlp.EncodeToBytes(nit.lastValue)
	}
	if ok && nit.lastErr == nil {
		return true
	} else {
		nit.dit.Close()
		return false
	}
}

func (nit *flatNodeIterator) Error() error {
	return nit.lastErr
}

func (nit *flatNodeIterator) Hash() common.Hash {
	return common.BytesToHash(crypto.Keccak256(nit.lastValue))
}

func (nit *flatNodeIterator) Parent() common.Hash {
	return common.Hash{} // not supported
}

func (nit *flatNodeIterator) Path() []byte {
	return nil // not supported
}

func (nit *flatNodeIterator) Leaf() bool {
	return true // always leaf
}

func (nit *flatNodeIterator) LeafKey() []byte {
	return nit.lastKey
}

func (nit *flatNodeIterator) LeafBlob() []byte {
	return nit.lastValue
}

func (nit *flatNodeIterator) LeafProof() [][]byte {
	return nil // not supported
}

func (nit *flatNodeIterator) AddResolver(database.DBManager) {
	// do nothing
}
