// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2020 The klaytn Authors
// Copyright 2019 The go-ethereum Authors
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
// This file is derived from core/state_prefetcher.go (2019/04/02).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package blockchain

import (
	"context"
	"sync/atomic"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
)

// statePrefetcher is a basic Prefetcher, which blindly executes a block on top
// of an arbitrary state with the goal of prefetching potentially useful state
// data from disk before the main block processor start executing.
type statePrefetcher struct {
	chain ChainContext // Canonical block chain
}

// newStatePrefetcher initialises a new statePrefetcher.
func newStatePrefetcher(chain ChainContext) *statePrefetcher {
	return &statePrefetcher{
		chain: chain,
	}
}

// Prefetch warms state caches via prefetchTxState (no EVM).
func (p *statePrefetcher) Prefetch(block *types.Block, stateDB *state.StateDB, _ vm.Config, interrupt *uint32) {
	signer := types.MakeSigner(p.chain.Config(), block.Header().Number)
	blockNumber := block.NumberU64()
	for _, tx := range block.Transactions() {
		if interrupt != nil && atomic.LoadUint32(interrupt) == 1 {
			return
		}
		prefetchTxState(stateDB, signer, copyTxForPrefetch(tx), blockNumber)
	}
}

// Prefetch runs against speculative state, so it must not overwrite the
// state-dependent execution caches on the transaction imported by the block.
func copyTxForPrefetch(tx *types.Transaction) *types.Transaction {
	return types.NewTx(tx.GetTxInternalData())
}

type statesReader interface {
	States() *state.Manager
}

// PrefetchBlockState warms the trieDB node cache via a disposable StateDB.
func PrefetchBlockState(ctx context.Context, stateReader statesReader, parent *types.Header, blockNumber uint64, txs []*types.Transaction, signer types.Signer) {
	if stateReader == nil || len(txs) == 0 {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Warn("PrefetchBlockState recovered from panic", "err", r)
		}
	}()
	statedb, err := stateReader.States().Open(parent, state.ForPrefetch)
	if err != nil {
		return
	}
	for _, tx := range txs {
		select {
		case <-ctx.Done():
			return
		default:
		}
		prefetchTxState(statedb, signer, tx, blockNumber)
	}
}

// prefetchTxState warms the trie nodes execution will need for one tx
// without running the EVM: sender + (fee-payer) account keys via
// ValidateSender, and recipient bytecode/storage-trie root.
func prefetchTxState(statedb *state.StateDB, signer types.Signer, tx *types.Transaction, blockNumber uint64) {
	if _, err := tx.ValidateSender(signer, statedb, blockNumber); err != nil {
		return
	}
	from := tx.ValidatedSender()
	statedb.Exist(from)
	if tx.IsFeeDelegatedTransaction() {
		if _, err := tx.ValidateFeePayer(signer, statedb, blockNumber); err == nil {
			statedb.Exist(tx.ValidatedFeePayer())
		}
	}
	// EIP-7702: sender may carry delegated code; warm its code + storage too.
	if statedb.GetCodeHash(from) != types.EmptyCodeHash {
		statedb.GetCode(from)
		statedb.GetState(from, common.Hash{})
	}
	to := tx.To()
	if to == nil {
		return
	}
	if statedb.GetCodeHash(*to) != types.EmptyCodeHash {
		statedb.GetCode(*to)
		statedb.GetState(*to, common.Hash{})
	}
}
