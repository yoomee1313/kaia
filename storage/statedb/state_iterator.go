// Copyright 2015 The go-ethereum Authors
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

// This file is derived from ethdb/iterator.go (2020/05/20).
// Modified and improved for the klaytn development.

package statedb

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/rlp"
)

// stateIterator traverses the account trie of a state post-order, with the
// storage trie and the code of each account.
type stateIterator struct {
	db   *Database
	trie StateTrie // nil once the iteration ends

	stateIt NodeIterator // Primary iterator for the global state trie
	dataIt  NodeIterator // Secondary iterator for the data trie of a contract

	accountHash common.Hash // Hash of the node containing the account
	codeHash    common.Hash // Hash of the contract source code
	Code        []byte      // Source code associated with a contract

	Type   string
	Hash   common.Hash // Hash of the current entry being iterated (nil if not standalone)
	Parent common.Hash // Hash of the first full ancestor node (nil if current is the root)
	Path   []byte      // the hex-encoded path to the current node.

	Error error // Failure set in case of an internal error in the iterator
}

func newStateIterator(db *Database, root common.Hash) (*stateIterator, error) {
	tr, err := db.OpenAccountTrie(root, nil)
	if err != nil {
		return nil, err
	}
	return &stateIterator{db: db, trie: tr}, nil
}

// Next moves the iterator to the next node, returning whether there are any
// further nodes. In case of an internal error this method returns false and
// sets the Error field to the encountered failure.
func (it *stateIterator) Next() bool {
	// If the iterator failed previously, don't do anything
	if it.Error != nil {
		return false
	}
	// Otherwise step forward with the iterator and report any errors
	if err := it.step(); err != nil {
		it.Error = err
		return false
	}
	return it.retrieve()
}

// step moves the iterator to the next entry of the state trie.
func (it *stateIterator) step() error {
	// Abort if we reached the end of the iteration
	if it.trie == nil {
		return nil
	}
	// Initialize the iterator if we've just started
	if it.stateIt == nil {
		it.stateIt = it.trie.NodeIterator(nil)
	}
	// If we had data nodes previously, we surely have at least state nodes
	if it.dataIt != nil {
		if cont := it.dataIt.Next(true); !cont {
			if it.dataIt.Error() != nil {
				return it.dataIt.Error()
			}
			it.dataIt = nil
		}
		return nil
	}
	// If we had source code previously, discard that
	if it.Code != nil {
		it.Code = nil
		return nil
	}
	// Step to the next state trie node, terminating if we're out of nodes
	if cont := it.stateIt.Next(true); !cont {
		if it.stateIt.Error() != nil {
			return it.stateIt.Error()
		}
		it.trie, it.stateIt = nil, nil
		return nil
	}
	// If the state trie node is an internal entry, leave as is
	if !it.stateIt.Leaf() {
		return nil
	}
	// Otherwise we've reached an account node, initiate data iteration

	serializer := account.NewAccountSerializer()
	if err := rlp.Decode(bytes.NewReader(it.stateIt.LeafBlob()), serializer); err != nil {
		return err
	}
	obj := serializer.GetAccount()

	if pa := account.GetProgramAccount(obj); pa != nil {
		// TODO-FlatTrie: Determine the account's address from the LeafKey.
		dataTrie, err := it.db.OpenStorageTrie(pa.GetStorageRoot())
		if err != nil {
			return err
		}
		it.dataIt = dataTrie.NodeIterator(nil)
		if !it.dataIt.Next(true) {
			it.dataIt = nil
		}

		if codeHash := pa.GetCodeHash(); !bytes.Equal(codeHash, types.EmptyCodeHash[:]) {
			it.codeHash = common.BytesToHash(codeHash)
			it.Code, err = it.db.ContractCode(common.BytesToHash(codeHash))
			if err != nil {
				return fmt.Errorf("code %x: %v", codeHash, err)
			}
		}
	}
	it.accountHash = it.stateIt.Parent()
	return nil
}

// retrieve pulls and caches the current state entry the iterator is traversing.
// The method returns whether there are any more data left for inspection.
func (it *stateIterator) retrieve() bool {
	// Clear out any previously set values
	it.Hash = common.Hash{}
	it.Path = []byte{}

	// If the iteration's done, return no available data
	if it.trie == nil {
		return false
	}
	// Otherwise retrieve the current entry
	switch {
	case it.dataIt != nil:
		it.Type = "storage"
		if it.dataIt.Leaf() {
			it.Type = "storage_leaf"
		}

		it.Hash, it.Parent, it.Path = it.dataIt.Hash(), it.dataIt.Parent(), it.dataIt.Path()

		if it.Parent == (common.Hash{}) {
			it.Parent = it.accountHash
		}
	case it.Code != nil:
		it.Type = "code"
		it.Hash, it.Parent = it.codeHash, it.accountHash
	case it.stateIt != nil:
		it.Type = "state"
		if it.stateIt.Leaf() {
			it.Type = "state_leaf"
		}

		it.Hash, it.Parent, it.Path = it.stateIt.Hash(), it.stateIt.Parent(), it.stateIt.Path()
	}
	return true
}

// TrieNode is a node of the tries of a state: its type, "state", "state_leaf",
// "storage", "storage_leaf" or "code", its hash, the hash of its parent, and its
// hex path in its trie.
type TrieNode struct {
	Type   string
	Hash   common.Hash
	Parent common.Hash
	Path   []byte
}

// TrieNodes returns the nodes of the tries of the state of root, up to where
// the walk ended if it failed.
func (db *Database) TrieNodes(root common.Hash) ([]TrieNode, error) {
	it, err := newStateIterator(db, root)
	if err != nil {
		return nil, err
	}
	var nodes []TrieNode
	for it.Next() {
		nodes = append(nodes, TrieNode{it.Type, it.Hash, it.Parent, common.CopyBytes(it.Path)})
	}
	return nodes, it.Error
}

// TrieNodeCounts is the number of the nodes of the tries of a state by type.
type TrieNodeCounts struct {
	AccountNodes, AccountLeaves, StorageNodes, StorageLeaves, Codes int
}

func (c *TrieNodeCounts) add(typ string) {
	switch typ {
	case "state":
		c.AccountNodes++
	case "state_leaf":
		c.AccountLeaves++
	case "storage":
		c.StorageNodes++
	case "storage_leaf":
		c.StorageLeaves++
	case "code":
		c.Codes++
	}
}

// CountTrieNodes counts the nodes of the tries of the state of root under the
// root of the account trie, walking the subtrie of each child of the root in
// its own goroutine and logging the progress every 5 seconds.
func (db *Database) CountTrieNodes(root common.Hash) (TrieNodeCounts, error) {
	if _, err := db.OpenAccountTrie(root, nil); err != nil {
		return TrieNodeCounts{}, err
	}
	children, err := db.nodeChildren(root.ExtendZero())
	if err != nil {
		return TrieNodeCounts{}, err
	}
	var (
		mu     sync.Mutex
		counts TrieNodeCounts
		wg     sync.WaitGroup
		errs   = make([]error, len(children))
	)
	for i, child := range children {
		wg.Go(func() {
			it, err := newStateIterator(db, child.Unextend())
			if err != nil {
				errs[i] = err
				return
			}
			for it.Next() {
				mu.Lock()
				counts.add(it.Type)
				mu.Unlock()
			}
			errs[i] = it.Error
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			mu.Lock()
			c := counts
			mu.Unlock()
			logger.Info("Counting trie nodes", "accountNodes", c.AccountNodes, "accountLeaves", c.AccountLeaves,
				"storageNodes", c.StorageNodes, "storageLeaves", c.StorageLeaves, "codes", c.Codes)
		case <-done:
			return counts, errors.Join(errs...)
		}
	}
}

var (
	errIterator   = errors.New("iterator error")
	errStopByQuit = errors.New("stopByQuit")
)

// checkStateConsistency checks that the tries of the state of root in db and
// in newDB are the same, walking the subtrie of each child of the root in its
// own goroutine. It returns an error if quitCh is closed before the check ends.
// It does not work with the live pruning.
func (db *Database) checkStateConsistency(newDB *Database, root common.Hash, quitCh chan struct{}) error {
	// Check if the tries can be called
	_, err := db.OpenAccountTrie(root, nil)
	if err != nil {
		return fmt.Errorf("can not open oldDB trie: %w", err)
	}
	_, err = newDB.OpenAccountTrie(root, nil)
	if err != nil {
		return fmt.Errorf("can not open newDB trie: %w", err)
	}
	// get children hash
	children, err := db.nodeChildren(root.ExtendZero()) // does not work with Live Pruning
	if err != nil {
		logger.Error("cannot start CheckStateConsistencyParallel", "err", err)
		return fmt.Errorf("cannot get children before consistency check: %w", err)
	}

	logger.Info("CheckStateConsistencyParallel is started", "root", root.String(), "len(children)", len(children))

	iteratorQuitCh := make(chan struct{})
	resultHashCh := make(chan struct{}, 10000)
	resultErrCh := make(chan error, len(children))

	// The caller may drop the tables, so leave no iterator behind.
	var wg sync.WaitGroup
	defer func() {
		close(iteratorQuitCh)
		wg.Wait()
	}()

	// checks the consistency for each child in parallel
	for _, child := range children {
		wg.Go(func() { concurrentIterator(db, newDB, child, iteratorQuitCh, resultHashCh, resultErrCh) })
	}

	var resultErr error
	cnt := 0
	logged := time.Now()
	for finishCnt := 0; finishCnt < len(children); {
		select {
		case <-resultHashCh:
			cnt++
			if time.Since(logged) > log.StatsReportLimit {
				logged = time.Now()
				logger.Info("CheckStateConsistencyParallel progress", "cnt", cnt)
			}
		case err := <-resultErrCh:
			if err != nil {
				logger.Warn("CheckStateConsistencyParallel got an error", "err", err)
				return err
			}

			finishCnt++
			logger.Debug("CheckStateConsistencyParallel is being finished", "finishCnt", finishCnt, "err", err)
		case <-quitCh:
			return errStopByQuit
		}
	}
	logger.Info("CheckStateConsistencyParallel is done", "cnt", cnt, "err", resultErr)

	return resultErr
}

// concurrentIterator checks the consistency of all state/storage trie of given two state database
// and pass the result via the channel. The 'root' here can be a subtrie root.
// Does not work with Live Pruning.
func concurrentIterator(oldDB *Database, newDB *Database, root common.ExtHash, quit chan struct{}, resultCh chan struct{}, finishCh chan error) (resultErr error) {
	defer func() {
		finishCh <- resultErr
	}()

	// Create and iterate a state trie rooted in a sub-node
	oldIt, err := newStateIterator(oldDB, root.Unextend())
	if err != nil {
		return fmt.Errorf("can not open oldDB trie: %w", err)
	}

	newIt, err := newStateIterator(newDB, root.Unextend())
	if err != nil {
		return fmt.Errorf("can not open newDB trie: %w", err)
	}

	for oldIt.Next() {
		if !newIt.Next() {
			return fmt.Errorf("newDB iterator finished earlier : oldIt.Hash(%v) oldIt.Parent(%v) newIt.Error(%v)",
				oldIt.Hash.String(), oldIt.Parent.String(), newIt.Error)
		}

		if oldIt.Hash != newIt.Hash {
			return fmt.Errorf("mismatched hash oldIt.Hash : oldIt.Hash(%v) newIt.Hash(%v)", oldIt.Hash.String(), newIt.Hash.String())
		}

		if oldIt.Parent != newIt.Parent {
			return fmt.Errorf("mismatched parent hash : oldIt.Parent(%v) newIt.Parent(%v)", oldIt.Parent.String(), newIt.Parent.String())
		}

		if !bytes.Equal(oldIt.Path, newIt.Path) {
			return fmt.Errorf("mismatched path : oldIt.path(%v) newIt.path(%v)",
				HexPathToString(oldIt.Path), HexPathToString(newIt.Path))
		}

		if oldIt.Code != nil {
			if newIt.Code != nil {
				if !bytes.Equal(oldIt.Code, newIt.Code) {
					return fmt.Errorf("mismatched code : oldIt.Code(%v) newIt.Code(%v)", string(oldIt.Code), string(newIt.Code))
				}
			} else {
				return fmt.Errorf("mismatched code : oldIt.Code(%v) newIt.Code(nil)", string(oldIt.Code))
			}
		} else {
			if newIt.Code != nil {
				return fmt.Errorf("mismatched code : oldIt.Code(nil) newIt.Code(%v)", string(newIt.Code))
			}
		}

		select {
		case resultCh <- struct{}{}:
		case <-quit:
			return errStopByQuit
		}
	}

	if newIt.Next() {
		return fmt.Errorf("oldDB iterator finished earlier  : newIt.Hash(%v) newIt.Parent(%v) oldIt.Error(%v)",
			newIt.Hash, newIt.Parent, oldIt.Error)
	}

	if oldIt.Error != nil || newIt.Error != nil {
		return fmt.Errorf("%w : oldIt.Error(%v), newIt.Error(%v)", errIterator, oldIt.Error, newIt.Error)
	}

	return nil
}
