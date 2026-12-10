// Modifications Copyright 2024 The Kaia Authors
// Copyright 2020 The klaytn Authors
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
// Modified and improved for the Kaia development.

package statedb

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/VictoriaMetrics/fastcache"
	"github.com/alecthomas/units"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/rlp"
)

const (
	defaultWarmUpMinLoad = 90
	warmUpReportInterval = 10 * time.Second

	warmingUp           = "warming up"
	collectingTrieStats = "collecting trie statistics"
)

var (
	errNotInWarmUp        = errors.New("not in warm up")
	errNotExistingAddress = errors.New("there is no account corresponding to the given address")
	errNotProgramAccount  = errors.New("given address is not a program account")
)

// errNoTrieNodeCache is the error of a job on a database without a trie node
// cache.
var errNoTrieNodeCache = errors.New("target cache is nil")

// beginJob makes job the running job and returns the channel that stops it,
// unless the migration or another job runs.
func (db *Database) beginJob(job string) (chan struct{}, error) {
	m := db.migration
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.on:
		return nil, errors.New("migration already started")
	case m.job != "":
		return nil, errors.New("already " + m.job)
	}
	m.job, m.jobStop = job, make(chan struct{})
	return m.jobStop, nil
}

// stopJob stops the running job if it is job, and reports whether it did.
func (db *Database) stopJob(job string) bool {
	m := db.migration
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.job != job {
		return false
	}
	select {
	case <-m.jobStop:
		return false
	default:
		close(m.jobStop)
		return true
	}
}

// endJob ends the running job, so that another can begin.
func (db *Database) endJob() {
	m := db.migration
	m.mu.Lock()
	defer m.mu.Unlock()
	m.job, m.jobStop = "", nil
}

// runJob runs fn as job in the background until it returns. The channel fn
// gets is closed when the job is stopped or the database stops.
func (db *Database) runJob(job string, fn func(stop <-chan struct{})) error {
	quit := db.quit
	if quit == nil {
		return errors.New("statedb: job before Start")
	}
	stop, err := db.beginJob(job)
	if err != nil {
		return err
	}
	db.wg.Go(func() {
		defer db.endJob()
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-quit:
				db.stopJob(job)
			case <-done:
			}
		}()
		fn(stop)
	})
	return nil
}

// contractStorageRoot returns the storage root of the contract at addr in the
// state of root.
func (db *Database) contractStorageRoot(root common.Hash, addr common.Address) (common.ExtHash, error) {
	tr, err := db.OpenAccountTrie(root, nil)
	if err != nil {
		return common.ExtHash{}, err
	}
	enc, err := tr.TryGet(addr[:])
	if err != nil {
		return common.ExtHash{}, err
	}
	if len(enc) == 0 {
		return common.ExtHash{}, errNotExistingAddress
	}
	serializer := account.NewAccountSerializer()
	if err := rlp.DecodeBytes(enc, serializer); err != nil {
		return common.ExtHash{}, err
	}
	pa := account.GetProgramAccount(serializer.GetAccount())
	if pa == nil {
		return common.ExtHash{}, errNotProgramAccount
	}
	return pa.GetStorageRoot(), nil
}

// StartWarmUp loads the nodes of the tries of the state of root, of block
// number, on disk, into the trie node cache in the background, walking the
// subtrie of each child of the root in its own goroutine, until the cache is
// minLoad percent full; minLoad zero means 90.
func (db *Database) StartWarmUp(number uint64, root common.Hash, minLoad uint) error {
	if db.trieNodeCache == nil {
		return errNoTrieNodeCache
	}
	src := db.Isolated()
	children, err := src.nodeChildren(root.ExtendZero())
	if err != nil {
		return err
	}
	var walks []func() bool
	for idx, child := range children {
		childHash := child.Unextend()
		it, err := newStateIterator(src, childHash)
		if err != nil {
			logger.Warn("[WarmUp] Failed to get state",
				"rootHash", children, "childIdx", idx, "childHash", childHash.Hex())
			continue
		}
		walks = append(walks, it.Next)
	}
	if err := db.runJob(warmingUp, func(stop <-chan struct{}) { db.warmUp(walks, minLoad, stop) }); err != nil {
		return err
	}
	logger.Info("State trie warm-up is started", "blockNum", number,
		"root", root.String(), "len(children)", len(children))
	return nil
}

// StartContractWarmUp loads the nodes of the storage trie of the contract at
// addr, in the state of root, of block number, on disk, into the trie node
// cache, as StartWarmUp does.
func (db *Database) StartContractWarmUp(number uint64, root common.Hash, addr common.Address, minLoad uint) error {
	if db.trieNodeCache == nil {
		return errNoTrieNodeCache
	}
	src := db.Isolated()
	storageRoot, err := src.contractStorageRoot(root, addr)
	if err != nil {
		return fmt.Errorf("failed to prepare contract warm-up, err: %w", err)
	}
	storageTrie, err := src.OpenStorageTrie(storageRoot)
	if err != nil {
		return fmt.Errorf("failed to prepare contract warm-up, err: %w", err)
	}
	children, err := src.nodeChildren(storageRoot)
	if err != nil {
		return err
	}
	var walks []func() bool
	for _, child := range children {
		walks = append(walks, NewIterator(storageTrie.NodeIterator(child[:])).Next)
	}
	if err := db.runJob(warmingUp, func(stop <-chan struct{}) { db.warmUp(walks, minLoad, stop) }); err != nil {
		return err
	}
	logger.Info("Contract storage trie warm-up is started",
		"blockNum", number, "root", root.String(), "contractAddr", addr.String(),
		"contractStorageRoot", storageRoot.String(), "len(children)", len(children))
	return nil
}

// StopWarmUp stops the running warm-up.
func (db *Database) StopWarmUp() error {
	if !db.stopJob(warmingUp) {
		return errNotInWarmUp
	}
	return nil
}

// StartCollectingTrieStats logs the statistics of the account trie of the
// state of root, of block number, on disk, or of the storage trie of the
// contract at addr if addr is not empty, in the background.
func (db *Database) StartCollectingTrieStats(number uint64, root common.Hash, addr common.Address) error {
	if db.trieNodeCache == nil {
		return errNoTrieNodeCache
	}
	src := db.Isolated()
	startNode := root.ExtendZero()
	if !common.EmptyAddress(addr) {
		var err error
		startNode, err = src.contractStorageRoot(root, addr)
		if err != nil {
			logger.Error("Failed to get the contract storage root",
				"contractAddr", addr.String(), "rootHash", root.String(), "err", err)
			return err
		}
	}
	if err := db.runJob(collectingTrieStats, func(stop <-chan struct{}) {
		if err := src.collectTrieStats(startNode, stop); err != nil {
			logger.Error("Failed to collect trie statistics", "err", err)
		}
	}); err != nil {
		return err
	}
	logger.Info("Started collecting trie statistics", "blockNum", number, "root", root.String())
	return nil
}

// warmUp calls each of walks in its own goroutine until the trie node cache is
// minLoad percent full, the walks end, or stop is closed.
func (db *Database) warmUp(walks []func() bool, minLoad uint, stop <-chan struct{}) {
	if minLoad == 0 {
		minLoad = defaultWarmUpMinLoad
	}
	abort := make(chan struct{})
	var once sync.Once
	stopWalks := func() { once.Do(func() { close(abort) }) }
	defer stopWalks()
	go func() {
		select {
		case <-stop:
			stopWalks()
		case <-abort:
		}
	}()

	resultCh := make(chan int, len(walks))
	errCh := make(chan error)
	for _, next := range walks {
		go warmUpWalk(next, abort, resultCh, errCh)
	}

	cache := db.trieNodeCache
	cacheLimit := uint64(db.trieNodeCacheConfig.LocalCacheSizeMiB) * uint64(units.MiB)

	var (
		resultErr   error
		started     = time.Now()
		logged      = time.Now()
		context     []interface{}
		progress    uint64
		trieReadCnt int
		loaded      bool
	)

	updateContext := func() {
		switch c := cache.(type) {
		case *fastCache:
			stats := c.UpdateStats().(fastcache.Stats)
			progress = stats.BytesSize * 100 / cacheLimit
			context = []interface{}{
				"warmUpCnt", trieReadCnt,
				"cacheLimit", units.Base2Bytes(cacheLimit).String(),
				"cachedSize", units.Base2Bytes(stats.BytesSize).String(),
				"progress", progress,
				"elapsed", time.Since(started),
			}
		default:
			context = []interface{}{
				"warmUpCnt", trieReadCnt,
				"cacheLimit", units.Base2Bytes(cacheLimit).String(),
			}
		}
	}

	for childCnt := 0; childCnt < len(walks); {
		select {
		case nReadNodes := <-resultCh:
			trieReadCnt += nReadNodes

			if loaded || time.Since(logged) < log.StatsReportLimit {
				continue
			}
			logged = time.Now()
			updateContext()
			if progress > uint64(minLoad) { // more than 90%
				logger.Info("Warm up is completed", context...)
				loaded = true
				stopWalks() // the walks stop; wait for them to finish
				continue
			}
			logger.Info("Warm up progress", context...)
		case err := <-errCh:
			// if errCh returns nil, it means success.
			if err != nil {
				resultErr = err
				logger.Warn("Warm up got an error", "err", err)
			}

			logger.Debug("Warm up a child trie is finished", "childCnt", childCnt, "err", err)
			childCnt++
		}
	}

	if !loaded {
		updateContext()
		context = append(context, "resultErr", resultErr)
		logger.Info("Warm up is completed", context...)
	}
}

// warmUpWalk calls next until it returns false or abort is closed, reporting
// the number of the nodes read, and then a nil error.
func warmUpWalk(next func() bool, abort <-chan struct{}, resultCh chan int, errCh chan error) {
	var (
		reportTicker = time.NewTicker(warmUpReportInterval)
		nReads       = 0
	)

	defer func() {
		resultCh <- nReads
		errCh <- nil
		reportTicker.Stop()
	}()

	for next() {
		select {
		case <-abort:
			return
		case <-reportTicker.C:
			resultCh <- nReads
			nReads = 1
		default:
			nReads++
		}
	}
}

// nodeInfo is a struct used for collecting trie statistics
type nodeInfo struct {
	Depth    int  // 0 if not a leaf node
	Finished bool // true if the uppermost call is finished
}

// collectTrieStats logs the number of the nodes of the trie under node and the
// depths of its leaves, walking the subtrie of each child of node in its own
// goroutine, until stop is closed.
func (db *Database) collectTrieStats(node common.ExtHash, stop <-chan struct{}) error {
	children, err := db.nodeChildren(node)
	if err != nil {
		return err
	}

	var (
		wg       sync.WaitGroup
		abort    = make(chan struct{})
		resultCh = make(chan nodeInfo, 10000)
	)
	defer func() {
		close(abort)
		wg.Wait()
	}()

	// collecting statistics by running individual goroutines for each child
	for _, child := range children {
		wg.Go(func() {
			db.collectChildrenStats(child, 2, resultCh, abort)
			select {
			case resultCh <- nodeInfo{Finished: true}:
			case <-abort:
			}
		})
	}

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	numNodes, numLeafNodes, maxDepth := 0, 0, 0
	depthCounter := make(map[int]int)
	begin := time.Now()
	for numGoRoutines := len(children); numGoRoutines > 0; {
		select {
		case result := <-resultCh:
			if result.Finished {
				numGoRoutines--
				continue
			}
			numNodes++
			// if a leaf node, collect the depth data
			if result.Depth != 0 {
				numLeafNodes++
				depthCounter[result.Depth]++
				if result.Depth > maxDepth {
					maxDepth = result.Depth
				}
			}
		case <-ticker.C:
			// leave a periodic log
			logger.Info("Collecting trie statistics is in progress...", "elapsed", time.Since(begin),
				"numGoRoutines", numGoRoutines, "numNodes", numNodes, "numLeafNodes", numLeafNodes, "maxDepth", maxDepth)
			printDepthStats(depthCounter)
		case <-stop:
			return nil
		}
	}
	logger.Info("Finished collecting trie statistics", "elapsed", time.Since(begin),
		"numNodes", numNodes, "numLeafNodes", numLeafNodes, "maxDepth", maxDepth)
	printDepthStats(depthCounter)
	return nil
}

// collectChildrenStats collects the depth of the trie recursively, until abort
// is closed.
func (db *Database) collectChildrenStats(node common.ExtHash, depth int, resultCh chan<- nodeInfo, abort <-chan struct{}) {
	select {
	case <-abort:
		return
	default:
	}
	n, _ := db.node(node)
	if n == nil {
		return
	}
	// retrieve the children of the given node
	childrenNodes, err := db.nodeChildren(node)
	if err != nil {
		logger.Error("failed to retrieve the children nodes",
			"node", node.String(), "err", err)
		return
	}
	// write the depth of the node only if the node is a leaf node, otherwise set 0
	resultDepth := 0
	if len(childrenNodes) == 0 {
		resultDepth = depth
	}
	// send the result to the channel and iterate its children
	select {
	case resultCh <- nodeInfo{Depth: resultDepth}:
	case <-abort:
		return
	}
	for _, child := range childrenNodes {
		db.collectChildrenStats(child, depth+1, resultCh, abort)
	}
}

// printDepthStats leaves logs containing the depth and the number of nodes in the depth.
func printDepthStats(depthCounter map[int]int) {
	// max depth 20 is set by heuristically
	for depth := 2; depth < 20; depth++ {
		if depthCounter[depth] == 0 {
			continue
		}
		logger.Info("number of leaf nodes in a depth",
			"depth", depth, "numNodes", depthCounter[depth])
	}
}
