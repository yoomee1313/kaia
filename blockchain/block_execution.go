// Copyright 2026 The Kaia Authors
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

package blockchain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
)

// ExecutionChain is the chain a BlockExecution runs on.
type ExecutionChain interface {
	Processor() Processor
	ApplyTransaction(config *params.ChainConfig, author *common.Address, statedb *state.StateDB, header *types.Header, tx *types.Transaction, usedGas *uint64, cfg *vm.Config) (*types.Receipt, *vm.InternalTxTrace, error)
}

// BlockExecutionConfig configures a BlockExecution.
type BlockExecutionConfig struct {
	// Author is the proposer of the block, who receives the fees.
	Author common.Address
	// BlockHash tags the logs. It is zero for a block being built.
	BlockHash common.Hash
	// VMConfig is the EVM configuration, the default one if nil.
	VMConfig *vm.Config
	// UsedGas is the gas counter of the block, an internal one if nil.
	UsedGas *uint64
}

// BlockExecution executes one block on its parent state in three steps:
// BeginBlockExecution runs the changes before the txs, ApplyTx runs one tx,
// and Finish runs the changes after the txs. Importing blocks, validating
// proposals and building blocks all go through it, so a block is executed the
// same way on every path. A proposer picks each tx by the results of the
// previous ones; the others run the txs of the block with ApplyTxs.
type BlockExecution struct {
	chain     ExecutionChain
	config    *params.ChainConfig
	header    *types.Header
	statedb   *state.StateDB
	author    common.Address
	blockHash common.Hash
	vmConfig  *vm.Config
	usedGas   *uint64
}

// BeginBlockExecution starts executing the block of header on statedb, its
// parent state, and runs the changes before the txs.
func BeginBlockExecution(chain ExecutionChain, config *params.ChainConfig, header *types.Header, statedb *state.StateDB, cfg BlockExecutionConfig) (*BlockExecution, error) {
	e := &BlockExecution{
		chain:     chain,
		config:    config,
		header:    header,
		statedb:   statedb,
		author:    cfg.Author,
		blockHash: cfg.BlockHash,
		vmConfig:  cfg.VMConfig,
		usedGas:   cfg.UsedGas,
	}
	if e.vmConfig == nil {
		e.vmConfig = &vm.Config{}
	}
	if e.usedGas == nil {
		e.usedGas = new(uint64)
	}
	if err := chain.Processor().InitializeState(header, statedb); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInitializeState, err)
	}
	return e, nil
}

// WithVMConfig returns the execution with its txs run with cfg.
func (e *BlockExecution) WithVMConfig(cfg *vm.Config) *BlockExecution {
	c := *e
	c.vmConfig = cfg
	return &c
}

// ApplyTx runs tx as the index-th tx of the block. If it fails, the tx is not
// part of the block, and reverting its changes is left to the caller.
func (e *BlockExecution) ApplyTx(index int, tx *types.Transaction) (*types.Receipt, *vm.InternalTxTrace, error) {
	e.statedb.SetTxContext(tx.Hash(), e.blockHash, index)
	return e.chain.ApplyTransaction(e.config, &e.author, e.statedb, e.header, tx, e.usedGas, e.vmConfig)
}

// ApplyTxs runs the txs of a block in order. A tx that fails fails the block.
func (e *BlockExecution) ApplyTxs(txs types.Transactions) (types.Receipts, []*types.Log, []*vm.InternalTxTrace, error) {
	var (
		receipts types.Receipts
		logs     []*types.Log
		traces   []*vm.InternalTxTrace
	)
	for i, tx := range txs {
		receipt, trace, err := e.ApplyTx(i, tx)
		if err != nil {
			return nil, nil, nil, err
		}
		receipts = append(receipts, receipt)
		logs = append(logs, receipt.Logs...)
		traces = append(traces, trace)
	}
	return receipts, logs, traces, nil
}

// UsedGas returns the gas used by the txs run so far.
func (e *BlockExecution) UsedGas() uint64 {
	return *e.usedGas
}

// Finish runs the changes after the txs and assembles the block.
func (e *BlockExecution) Finish(txs []*types.Transaction, receipts types.Receipts) (*types.Block, error) {
	return e.chain.Processor().FinalizeState(e.header, e.statedb, txs, receipts)
}

// processBlock executes a block on its parent state, opened ForExec, or with
// receipts applies the block access list it is inserted with on its parent
// state opened ForApply.
func (bc *BlockChain) processBlock(block *types.Block, receipts types.Receipts, statedb *state.StateDB) (types.Receipts, []*types.Log, uint64, []*vm.InternalTxTrace, ProcessStats, error) {
	if block.BAL() == nil {
		bc.recordAmberBAL(block, statedb)
		return bc.processor.Process(context.Background(), block, statedb, bc.vmConfig)
	}
	stats := ProcessStats{BeforeApplyTxs: time.Now()}
	receipts, logs, usedGas, err := bc.applyBALBlock(block, receipts, statedb)
	if err != nil {
		return nil, nil, 0, nil, stats, err
	}
	stats.AfterApplyTxs, stats.AfterFinalize = time.Now(), time.Now()
	return receipts, logs, usedGas, nil, stats, nil
}

// applyBALBlock returns the receipts, logs and gas of block, rebuilt from the
// consensus fields of given, and applies its block access list to statedb,
// its parent state. On the state of the batch, the list is applied without
// hashing once the receipts check.
func (bc *BlockChain) applyBALBlock(block *types.Block, given types.Receipts, statedb *state.StateDB) (types.Receipts, []*types.Log, uint64, error) {
	receipts := make(types.Receipts, len(given))
	for i, r := range given {
		logs := make([]*types.Log, len(r.Logs))
		for j, l := range r.Logs {
			cpy := *l
			logs[j] = &cpy
		}
		receipts[i] = &types.Receipt{Status: r.Status, GasUsed: r.GasUsed, Logs: logs}
		receipts[i].Bloom = types.CreateBloom(types.Receipts{receipts[i]})
	}
	if err := SetReceiptsData(bc.chainConfig, block, receipts); err != nil {
		return nil, nil, 0, fmt.Errorf("receipts of block %d: %w", block.NumberU64(), err)
	}
	var (
		logs    []*types.Log
		usedGas uint64
	)
	for _, r := range receipts {
		logs = append(logs, r.Logs...)
		usedGas += r.GasUsed
	}
	list, err := types.DecodeBAL(block.BAL())
	if err == nil && bc.chainConfig.IsAmberForkEnabled(block.Number()) {
		err = checkBlockAccessList(bc.chainConfig, block.Header(), list)
	}
	if err == nil {
		err = bc.states.ApplyBAL(statedb, list, func() error { return validateReceipts(block, receipts, usedGas) })
	}
	if err != nil {
		return nil, nil, 0, fmt.Errorf("block access list of block %d: %w", block.NumberU64(), err)
	}
	return receipts, logs, usedGas, nil
}

// recordAmberBAL starts recording the block access list of a block from the
// Amber hardfork, whose header commits its hash, on statedb, its parent state,
// unless it is recorded already.
func (bc *BlockChain) recordAmberBAL(block *types.Block, statedb *state.StateDB) {
	if bc.chainConfig.IsAmberForkEnabled(block.Number()) && !statedb.RecordingBAL() {
		statedb.StartBAL(0)
	}
}

// ErrAccessListMismatch is returned when executing a block does not record the
// block access list it was executed with.
var ErrAccessListMismatch = errors.New("block access list does not match the execution")

var errParallelUnsupported = errors.New("parallel execution does not support this vm config")

// ParallelExecutionWorkers is the number of goroutines that execute a block
// with its block access list.
var ParallelExecutionWorkers = runtime.GOMAXPROCS(0)

// parallelSupported reports whether the txs of a block can run in parallel
// with cfg: a tracer, internal tx traces and a tx hook are per block, not per
// tx.
func parallelSupported(cfg vm.Config) bool {
	return !cfg.Debug && cfg.Tracer == nil && !cfg.EnableInternalTxTracing && !cfg.EnableOpDebug && cfg.BeforeTxFinalise == nil
}

// ExecuteWithAccessList executes a block from the Amber hardfork in parallel
// with its block access list, reads included, which it first rebuilds from the
// hint of a proposal (see AccessListHint; a whole list is its own hint), and
// returns the result as the speculative cache holds it: the
// state to commit, whose BlockAccessList is the list of the whole block, and
// the receipts, the bloom and the receipt root, which the caller checks with
// ValidateStateWithCache.
//
// The list only says what to prefetch and where each phase starts. An error
// says nothing about the block, as the list may be wrong while the block is
// right: the caller executes the block in order instead, which decides.
func (bc *BlockChain) ExecuteWithAccessList(ctx context.Context, block *types.Block, parent *types.Header, hint *types.BlockAccessList) (*SpeculativeResult, error) {
	if !bc.chainConfig.IsAmberForkEnabled(block.Number()) {
		return nil, errors.New("block access list before the Amber hardfork")
	}
	sp, ok := bc.processor.(*StateProcessor)
	if !ok {
		return nil, errors.New("no state processor")
	}
	list, err := bc.RebuildAccessList(block, parent, hint)
	if err != nil {
		return nil, err
	}
	return bc.executeInParallel(ctx, sp, block, parent, list, true)
}

// ExecuteWithAccessListWrites is ExecuteWithAccessList given the writes of
// the list alone, such as the list propagated with a block, which the block
// is checked against: the phases read what the list does not write from the
// parent state.
func (bc *BlockChain) ExecuteWithAccessListWrites(ctx context.Context, block *types.Block, parent *types.Header, writes *types.BlockAccessList) (*SpeculativeResult, error) {
	if !bc.chainConfig.IsAmberForkEnabled(block.Number()) {
		return nil, errors.New("block access list before the Amber hardfork")
	}
	sp, ok := bc.processor.(*StateProcessor)
	if !ok {
		return nil, errors.New("no state processor")
	}
	return bc.executeInParallel(ctx, sp, block, parent, writes, false)
}

func (bc *BlockChain) executeInParallel(ctx context.Context, sp *StateProcessor, block *types.Block, parent *types.Header, list *types.BlockAccessList, withReads bool) (*SpeculativeResult, error) {
	final, receipts, logs, usedGas, stats, err := sp.ProcessWithAccessList(ctx, block, parent, list, bc.vmConfig, ParallelExecutionWorkers, withReads)
	if err != nil {
		return nil, err
	}
	return &SpeculativeResult{
		State:        final,
		Receipts:     receipts,
		Logs:         logs,
		UsedGas:      usedGas,
		ProcessStats: stats,
		Bloom:        types.CreateBloom(receipts),
		ReceiptHash:  types.DeriveReceiptsRoot(receipts, block.Number()),
	}, nil
}

// PrefetchAccessList reads every account and slot of a block access list from
// the state of parent with the given number of goroutines, so that their trie
// nodes are cached before the block is executed. It stops early when ctx is
// done.
func (bc *BlockChain) PrefetchAccessList(ctx context.Context, parent *types.Header, list *types.BlockAccessList, workers int) {
	type key struct {
		addr common.Address
		slot *common.Hash
	}
	var keys []key
	for i := range list.Accounts {
		a := &list.Accounts[i]
		keys = append(keys, key{addr: a.Address})
		for j := range a.StorageChanges {
			keys = append(keys, key{addr: a.Address, slot: &a.StorageChanges[j].Slot})
		}
		for j := range a.StorageReads {
			keys = append(keys, key{addr: a.Address, slot: &a.StorageReads[j]})
		}
	}
	var (
		wg   sync.WaitGroup
		next atomic.Int64
	)
	for range max(1, workers) {
		wg.Go(func() {
			sdb, err := bc.states.Open(parent, state.ForPrefetch)
			if err != nil {
				return
			}
			for i := int(next.Add(1) - 1); i < len(keys) && ctx.Err() == nil; i = int(next.Add(1) - 1) {
				if k := keys[i]; k.slot == nil {
					sdb.GetBalance(k.addr)
				} else {
					sdb.GetState(k.addr, *k.slot)
				}
			}
		})
	}
	wg.Wait()
}

// ProcessWithAccessList executes a block with its block access list: every
// phase (InitializeState, each tx, FinalizeState) runs on its own state, the
// parent state with the changes of the earlier phases of the list applied, so
// the txs run in parallel on the given number of goroutines. The changes each
// phase records are merged and must equal the writes of the list, and its
// reads too if withReads is set; otherwise ErrAccessListMismatch is returned
// and the block must be processed in order.
//
// It returns the state at the end of the block, whose root the caller checks
// with ValidateState, as after Process. The state is opened like the one
// InsertChain commits, and its BlockAccessList is the merged list.
func (p *StateProcessor) ProcessWithAccessList(ctx context.Context, block *types.Block, parent *types.Header, list *types.BlockAccessList, cfg vm.Config, workers int, withReads bool) (*state.StateDB, types.Receipts, []*types.Log, uint64, ProcessStats, error) {
	return p.processWithAccessList(ctx, block, parent, list, cfg, workers, withReads, nil)
}

// ParallelTiming is where the time of ProcessWithAccessList goes. Prepare and
// Execute are summed over the phases before FinalizeState, which run on
// several goroutines; the others are elapsed times.
type ParallelTiming struct {
	Prestate  time.Duration // read the keys of the list from the parent state
	Prepare   time.Duration // open the state of each phase and apply the list before it
	Execute   time.Duration // run InitializeState or the tx of each phase
	Phases    time.Duration // elapsed time of the phases before FinalizeState
	Final     time.Duration // wait for the state of FinalizeState after the txs, and run it
	FinalPre  time.Duration // prepare the state of FinalizeState, while the txs run
	FinalWait time.Duration // the part of Final that waits for that state
	Merge     time.Duration // merge, encode and compare the lists
}

func (p *StateProcessor) processWithAccessList(ctx context.Context, block *types.Block, parent *types.Header, list *types.BlockAccessList, cfg vm.Config, workers int, withReads bool, timing *ParallelTiming) (*state.StateDB, types.Receipts, []*types.Log, uint64, ProcessStats, error) {
	var (
		header = block.Header()
		txs    = block.Transactions()
		n      = len(txs)
		phases = make([]*types.BlockAccessList, n+2)
		stats  ProcessStats
	)
	if !parallelSupported(cfg) {
		return nil, nil, nil, 0, stats, errParallelUnsupported
	}
	author, _ := p.bc.sealer.Author(header) // Ignore error, as Process does

	// The encoding of the list the merged changes of the phases are compared
	// with at the end is made meanwhile.
	type encoded struct {
		enc []byte
		err error
	}
	wantCh := make(chan encoded, 1)
	go func() {
		want := list
		if !withReads {
			want = list.Writes()
		}
		enc, err := want.Encode()
		wantCh <- encoded{enc, err}
	}()

	// Every key of the list is read once from the parent state, and the
	// phases share the values instead of each walking the tries.
	prestateStart := time.Now()
	pre := state.NewPrestate(ctx, p.bc.StateCache(), parent.Root, prestateKeys(list), workers)
	if timing != nil {
		timing.Prestate = time.Since(prestateStart)
	}

	// The phases before FinalizeState see the earlier phases of the list as
	// they load accounts. The last one gets the list applied, as its state is
	// committed, and it marks obsolete nodes for live pruning as the state of
	// Process does.
	index := state.NewBALIndex(list)
	open := func(phase int) (*state.StateDB, error) {
		if phase == n+1 {
			sdb, err := p.bc.states.Open(parent, state.ForBuild)
			if err != nil {
				return nil, err
			}
			sdb.StopBAL()
			sdb.SetPrestate(pre)
			if err := state.ApplyBALBeforeParallel(sdb, list, phase, workers); err != nil {
				return nil, fmt.Errorf("phase %d: %w", phase, err)
			}
			sdb.StartBAL(phase)
			return sdb, nil
		}
		sdb, err := p.bc.states.Open(parent, state.ForTrie)
		if err != nil {
			return nil, err
		}
		sdb.SetPrestate(pre)
		sdb.SkipTrieWrites()
		if phase > 0 {
			sdb.UseBALBefore(index, phase)
		}
		sdb.StartBAL(phase)
		return sdb, nil
	}

	// InitializeState and the txs run at the same time.
	var (
		receipts = make(types.Receipts, n)
		gas      = make([]uint64, n)
		costs    = make([]uint64, n)
		errs     = make([]error, n+1)
		wg       sync.WaitGroup
		next     atomic.Int64
	)
	var prepare, execute atomic.Int64
	run := func(phase int) {
		start := time.Now()
		sdb, err := open(phase)
		if err != nil {
			errs[phase] = err
			return
		}
		prepared := time.Now()
		prepare.Add(int64(prepared.Sub(start)))
		defer func() { execute.Add(int64(time.Since(prepared))) }()
		if phase == 0 {
			if err := p.InitializeState(header, sdb); err != nil {
				errs[phase] = fmt.Errorf("phase 0: %w", err)
				return
			}
		} else {
			tx := txs[phase-1]
			sdb.SetTxContext(tx.Hash(), block.Hash(), phase-1)
			// The EVM fills in its config, so every phase has its own.
			txCfg := cfg
			txCfg.BeforeTxFinalise = func(cost uint64) error {
				costs[phase-1] = cost
				return nil
			}
			receipt, _, err := p.bc.ApplyTransaction(p.config, &author, sdb, header, tx, &gas[phase-1], &txCfg)
			if err != nil {
				errs[phase] = fmt.Errorf("tx %d: %w", phase-1, err)
				return
			}
			receipts[phase-1] = receipt
		}
		if err := sdb.Error(); err != nil {
			errs[phase] = fmt.Errorf("phase %d: %w", phase, err)
			return
		}
		phases[phase] = sdb.BAL()
	}
	// The state of FinalizeState gets the list applied while the txs run: the
	// list gives the values at the end of the txs, and the merged changes of
	// the phases are checked against it at the end.
	type finalPrep struct {
		sdb  *state.StateDB
		took time.Duration
		err  error
	}
	finalCh := make(chan finalPrep, 1)
	go func() {
		start := time.Now()
		var r finalPrep
		r.sdb, r.err = open(n + 1)
		r.took = time.Since(start)
		finalCh <- r
	}()

	stats.BeforeApplyTxs = time.Now()
	for range max(1, workers) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i <= n && ctx.Err() == nil; i = int(next.Add(1) - 1) {
				run(i)
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, 0, stats, err
	}
	for _, err := range errs {
		if err != nil {
			return nil, nil, nil, 0, stats, err
		}
	}
	stats.AfterApplyTxs = time.Now()
	if timing != nil {
		timing.Prepare, timing.Execute = time.Duration(prepare.Load()), time.Duration(execute.Load())
		timing.Phases = stats.AfterApplyTxs.Sub(stats.BeforeApplyTxs)
	}

	// Logs are numbered across the block, as one state numbers them in order.
	var (
		usedGas uint64
		logs    []*types.Log
	)
	for i, receipt := range receipts {
		usedGas += gas[i]
		stats.ComputationCost += costs[i]
		for _, l := range receipt.Logs {
			l.Index = uint(len(logs))
			logs = append(logs, l)
		}
	}
	if err := CheckBlockComputationCost(p.config, header.Number, stats.ComputationCost); err != nil {
		return nil, nil, nil, 0, stats, err
	}

	// FinalizeState needs the receipts of all txs.
	finalStart := time.Now()
	prep := <-finalCh
	if prep.err != nil {
		return nil, nil, nil, 0, stats, prep.err
	}
	final := prep.sdb
	if timing != nil {
		timing.FinalPre = prep.took
		timing.FinalWait = time.Since(finalStart)
	}
	header.GasUsed = usedGas
	if _, err := p.FinalizeState(header, final, txs, receipts); err != nil {
		return nil, nil, nil, 0, stats, err
	}
	stats.AfterFinalize = time.Now()
	phases[n+1] = final.BAL()
	if timing != nil {
		timing.Final = stats.AfterFinalize.Sub(finalStart)
		defer func(start time.Time) { timing.Merge = time.Since(start) }(time.Now())
	}

	merged := types.MergeBAL(phases...)
	got, want := merged, list
	if !withReads {
		got, want = got.Writes(), list.Writes()
	}
	gotEnc, err := got.Encode()
	if err != nil {
		return nil, nil, nil, 0, stats, err
	}
	wantEnc := <-wantCh
	if wantEnc.err != nil {
		return nil, nil, nil, 0, stats, wantEnc.err
	}
	if !bytes.Equal(gotEnc, wantEnc.enc) {
		return nil, nil, nil, 0, stats, fmt.Errorf("%w: block %d, %s", ErrAccessListMismatch, block.NumberU64(), firstDifference(got, want))
	}
	final.SetMergedBAL(merged)
	return final, receipts, logs, usedGas, stats, nil
}

// prestateKeys returns the keys of list for a state.Prestate: every account,
// with the slots it writes or reads.
func prestateKeys(list *types.BlockAccessList) state.PrestateKeys {
	keys := make(state.PrestateKeys, len(list.Accounts))
	for i := range list.Accounts {
		a := &list.Accounts[i]
		slots := make([]common.Hash, 0, len(a.StorageChanges)+len(a.StorageReads))
		for j := range a.StorageChanges {
			slots = append(slots, a.StorageChanges[j].Slot)
		}
		slots = append(slots, a.StorageReads...)
		keys[a.Address] = slots
	}
	return keys
}

// firstDifference describes the first account whose entries differ.
func firstDifference(got, want *types.BlockAccessList) string {
	accounts := func(l *types.BlockAccessList) map[common.Address][]byte {
		m := make(map[common.Address][]byte, len(l.Accounts))
		for i := range l.Accounts {
			enc, _ := rlp.EncodeToBytes(&l.Accounts[i])
			m[l.Accounts[i].Address] = enc
		}
		return m
	}
	g, w := accounts(got), accounts(want)
	for i := range want.Accounts {
		addr := want.Accounts[i].Address
		if !bytes.Equal(g[addr], w[addr]) {
			return fmt.Sprintf("account %s: executed %x, list %x", addr.Hex(), g[addr], w[addr])
		}
	}
	for i := range got.Accounts {
		if addr := got.Accounts[i].Address; w[addr] == nil {
			return fmt.Sprintf("account %s is not in the list", addr.Hex())
		}
	}
	return "same accounts"
}
