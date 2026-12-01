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
	"context"
	"crypto/ecdsa"
	"fmt"
	"math/big"
	"math/rand"
	"runtime"
	"runtime/metrics"
	"sync"
	"testing"
	"time"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/require"
)

// checkParallel executes every block of a chain with its list in parallel and
// checks the state root, the receipts, the gas and the logs against the block.
func checkParallel(t *testing.T, chain *BlockChain, blocks []*types.Block, lists []*types.BlockAccessList) {
	for i, block := range blocks {
		parent := chain.GetHeaderByHash(block.ParentHash())
		chain.PrefetchAccessList(context.Background(), parent, lists[i], 4)
		final, receipts, logs, usedGas, _, err := chain.Processor().(*StateProcessor).ProcessWithAccessList(context.Background(), block, parent, lists[i], vm.Config{}, 4, true)
		require.NoError(t, err, "block %d", block.NumberU64())
		require.Equal(t, block.Root(), final.IntermediateRoot(true), "block %d", block.NumberU64())
		require.Equal(t, block.GasUsed(), usedGas, "block %d", block.NumberU64())
		got, err := rlp.EncodeToBytes(receipts)
		require.NoError(t, err)
		want, err := rlp.EncodeToBytes(chain.GetReceiptsByBlockHash(block.Hash()))
		require.NoError(t, err)
		require.Equal(t, want, got, "block %d", block.NumberU64())
		for j, l := range logs {
			require.Equal(t, uint(j), l.Index)
		}
	}
}

// TestProcessWithAccessList runs the blocks of chains with transfers, storage
// writes, key updates, delegation, self-destruction and recreation (shanghai and
// prague), and of a chain whose txs all write the same contract, in parallel.
func TestProcessWithAccessList(t *testing.T) {
	for _, hardfork := range []string{"shanghai", "prague"} {
		c := newAmberListChain(t, hardfork)
		checkParallel(t, c.chain, c.blocks, c.lists)
	}

	// Every tx reads and writes the slots the one before wrote.
	env := newAmberTestEnv(t)
	chain, blocks := env.generate(4, func(i int, b *BlockGen) {
		for j := range 6 {
			b.AddTx(env.legacyTx(b, j%2, &balStoreAddr, common.Big0, balSlotData(byte(j%3), byte(10*i+j))))
			b.AddTx(env.legacyTx(b, j%2, &env.addrs[(j+1)%2], big.NewInt(int64(j+1)), nil))
		}
	})
	lists := checkBAL(t, chain, blocks)
	checkParallel(t, chain, blocks, lists)

	// A wrong value makes a phase start from another state.
	enc, err := lists[1].Encode()
	require.NoError(t, err)
	tampered, err := types.DecodeBAL(enc)
	require.NoError(t, err)
	store := findAccess(t, tampered, balStoreAddr)
	store.StorageChanges[0].Changes[0].NewValue[31] ^= 1
	_, _, _, _, _, err = chain.Processor().(*StateProcessor).ProcessWithAccessList(context.Background(), blocks[1], blocks[0].Header(), tampered, vm.Config{}, 4, true)
	require.ErrorIs(t, err, ErrAccessListMismatch)

	// A read that did not happen is caught with the reads, and ignored without.
	extra, err := types.DecodeBAL(enc)
	require.NoError(t, err)
	a := findAccess(t, extra, balStoreAddr)
	a.StorageReads = append(a.StorageReads, common.HexToHash("0xff"))
	_, _, _, _, _, err = chain.Processor().(*StateProcessor).ProcessWithAccessList(context.Background(), blocks[1], blocks[0].Header(), extra, vm.Config{}, 4, true)
	require.ErrorIs(t, err, ErrAccessListMismatch)
	_, _, _, _, _, err = chain.Processor().(*StateProcessor).ProcessWithAccessList(context.Background(), blocks[1], blocks[0].Header(), extra, vm.Config{}, 4, false)
	require.NoError(t, err)
}

// amberParallelChain makes a chain of 6 blocks from the Amber hardfork at block
// 2, whose txs write a shared contract, and the list of each block.
func amberParallelChain(t *testing.T) (*balTestEnv, *BlockChain, []*types.Block, []*types.BlockAccessList) {
	env := newAmberTestEnv(t)
	chain, blocks := env.generate(6, func(i int, b *BlockGen) {
		for j := range 4 {
			b.AddTx(env.legacyTx(b, j%2, &balStoreAddr, common.Big0, balSlotData(byte(j%3), byte(10*i+j))))
			b.AddTx(env.legacyTx(b, j%2, &env.addrs[(j+1)%2], big.NewInt(int64(j+1)), nil))
		}
	})
	return env, chain, blocks, checkBAL(t, chain, blocks)
}

// TestExecuteWithAccessListMatchesInOrder checks that executing a block in
// parallel with its list gives what executing it in order gives: the state
// root, the receipts, the gas, the computation cost and the list, reads
// included. Then a chain imports the blocks with their lists in parallel.
func TestExecuteWithAccessListMatchesInOrder(t *testing.T) {
	env, chain, blocks, lists := amberParallelChain(t)
	amber := 0
	for i, block := range blocks {
		parent := chain.GetHeaderByHash(block.ParentHash())
		if !env.config.IsAmberForkEnabled(block.Number()) {
			_, err := chain.ExecuteWithAccessList(context.Background(), block, parent, lists[i])
			require.Error(t, err, "block %d", block.NumberU64())
			continue
		}
		amber++

		inOrder, err := chain.StateAt(parent)
		require.NoError(t, err)
		inOrder.StartBAL(0)
		receipts, _, usedGas, _, stats, err := chain.Processor().Process(context.Background(), block, inOrder, vm.Config{})
		require.NoError(t, err)
		root := inOrder.IntermediateRoot(true)
		wantList, err := inOrder.BAL().Encode()
		require.NoError(t, err)

		res, err := chain.ExecuteWithAccessList(context.Background(), block, parent, lists[i])
		require.NoError(t, err, "block %d", block.NumberU64())
		require.NoError(t, chain.Validator().ValidateStateWithCache(block, res))
		require.Equal(t, root, res.State.IntermediateRoot(true))
		require.Equal(t, block.Root(), root)
		require.Equal(t, usedGas, res.UsedGas)
		require.Equal(t, stats.ComputationCost, res.ProcessStats.ComputationCost)
		require.NotZero(t, res.ProcessStats.ComputationCost)
		gotReceipts, err := rlp.EncodeToBytes(res.Receipts)
		require.NoError(t, err)
		wantReceipts, err := rlp.EncodeToBytes(receipts)
		require.NoError(t, err)
		require.Equal(t, wantReceipts, gotReceipts, "block %d", block.NumberU64())
		gotList, err := res.State.BAL().Encode()
		require.NoError(t, err)
		require.Equal(t, wantList, gotList, "block %d", block.NumberU64())
	}
	require.Equal(t, 5, amber)

	// The list of a block before Amber is ignored.
	imported := newImportChain(t, env)
	for i, block := range blocks {
		imported.ProvideAccessList(block.Hash(), lists[i])
	}
	parallel, failed := parallelBlockCounter.Count(), parallelFailedCounter.Count()
	_, err := imported.InsertChain(blocks)
	require.NoError(t, err)
	require.Equal(t, int64(amber), parallelBlockCounter.Count()-parallel)
	require.Equal(t, failed, parallelFailedCounter.Count())

	head := blocks[len(blocks)-1]
	require.Equal(t, head.Hash(), imported.CurrentBlock().Hash())
	want, err := chain.StateAt(head.Header())
	require.NoError(t, err)
	got, err := imported.StateAt(head.Header())
	require.NoError(t, err)
	for slot := range 3 {
		key := common.BigToHash(big.NewInt(int64(slot)))
		require.Equal(t, want.GetState(balStoreAddr, key), got.GetState(balStoreAddr, key))
	}
	for i, block := range blocks {
		gotReceipts, err := rlp.EncodeToBytes(imported.GetReceiptsByBlockHash(block.Hash()))
		require.NoError(t, err)
		wantReceipts, err := rlp.EncodeToBytes(chain.GetReceiptsByBlockHash(block.Hash()))
		require.NoError(t, err)
		require.Equal(t, wantReceipts, gotReceipts, "block %d", i+1)
	}
}

// TestInsertChainAccessListFallback checks that a block whose list is missing
// or wrong is executed in order and inserted, and is not a bad block.
func TestInsertChainAccessListFallback(t *testing.T) {
	env, _, blocks, lists := amberParallelChain(t)
	tamper := func(i int, change func(*types.BlockAccessList)) *types.BlockAccessList {
		enc, err := lists[i].Encode()
		require.NoError(t, err)
		list, err := types.DecodeBAL(enc)
		require.NoError(t, err)
		change(list)
		return list
	}
	provided := map[int]*types.BlockAccessList{
		// a wrong write makes the phases after it start from another state
		2: tamper(2, func(l *types.BlockAccessList) {
			findAccess(t, l, balStoreAddr).StorageChanges[0].Changes[0].NewValue[31] ^= 1
		}),
		// a read that did not happen
		3: tamper(3, func(l *types.BlockAccessList) {
			a := findAccess(t, l, balStoreAddr)
			a.StorageReads = append(a.StorageReads, common.HexToHash("0xff"))
		}),
		// the list of another block
		4: lists[3],
		// block 6 (index 5) has no list
	}
	imported := newImportChain(t, env)
	for i, list := range provided {
		imported.ProvideAccessList(blocks[i].Hash(), list)
	}
	parallel, failed := parallelBlockCounter.Count(), parallelFailedCounter.Count()
	_, err := imported.InsertChain(blocks)
	require.NoError(t, err)
	require.Equal(t, blocks[len(blocks)-1].Hash(), imported.CurrentBlock().Hash())
	require.Equal(t, parallel, parallelBlockCounter.Count())
	require.Equal(t, int64(len(provided)), parallelFailedCounter.Count()-failed)
	for _, block := range blocks {
		require.False(t, imported.HasBadBlock(block.Hash()), "block %d", block.NumberU64())
	}

	// A config the phases cannot share runs in order.
	parent := imported.GetHeaderByHash(blocks[2].ParentHash())
	_, _, _, _, _, err = imported.Processor().(*StateProcessor).ProcessWithAccessList(context.Background(), blocks[2], parent, lists[2], vm.Config{EnableInternalTxTracing: true}, 4, true)
	require.ErrorIs(t, err, errParallelUnsupported)

	// A cancelled execution stops.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = imported.ExecuteWithAccessList(ctx, blocks[2], parent, lists[2])
	require.ErrorIs(t, err, context.Canceled)
}

// TestUseBlockAccessListBefore checks that a state that gets the list as it
// loads accounts reads, at the start of every phase, what a state with the
// list applied up front reads: every account, code and slot of the list.
func TestUseBlockAccessListBefore(t *testing.T) {
	check := func(chain *BlockChain, blocks []*types.Block, lists []*types.BlockAccessList) {
		for i, block := range blocks {
			parent := chain.GetHeaderByHash(block.ParentHash())
			list, index := lists[i], state.NewBALIndex(lists[i])
			for k := 1; k <= len(block.Transactions())+1; k++ {
				eager, err := chain.StateAt(parent)
				require.NoError(t, err)
				require.NoError(t, state.ApplyBALBefore(eager, list, k))
				lazy, err := chain.StateAt(parent)
				require.NoError(t, err)
				lazy.UseBALBefore(index, k)
				for j := range list.Accounts {
					a := &list.Accounts[j]
					where := fmt.Sprintf("block %d phase %d account %s", block.NumberU64(), k, a.Address.Hex())
					require.Equal(t, eager.Exist(a.Address), lazy.Exist(a.Address), where)
					require.Equal(t, accountFields(t, eager.GetAccount(a.Address)), accountFields(t, lazy.GetAccount(a.Address)), where)
					require.Equal(t, eager.GetCodeHash(a.Address), lazy.GetCodeHash(a.Address), where)
					require.Equal(t, eager.GetCode(a.Address), lazy.GetCode(a.Address), where)
					slots := append([]common.Hash(nil), a.StorageReads...)
					for _, w := range a.StorageChanges {
						slots = append(slots, w.Slot)
					}
					for _, slot := range slots {
						require.Equal(t, eager.GetState(a.Address, slot), lazy.GetState(a.Address, slot), "%s slot %x", where, slot)
						require.Equal(t, eager.GetCommittedState(a.Address, slot), lazy.GetCommittedState(a.Address, slot), "%s slot %x", where, slot)
					}
				}
				require.NoError(t, lazy.Error())
			}
		}
	}
	for _, hardfork := range []string{"shanghai", "prague"} {
		c := newAmberListChain(t, hardfork)
		check(c.chain, c.blocks, c.lists)
	}
	_, chain, blocks, lists := amberParallelChain(t)
	check(chain, blocks, lists)
}

// TestApplyBeforeParallel checks that applying the list before every phase in
// parallel on a state with a Prestate gives the root of applying it in order.
func TestApplyBeforeParallel(t *testing.T) {
	check := func(chain *BlockChain, blocks []*types.Block, lists []*types.BlockAccessList) {
		for i, block := range blocks {
			parent := chain.GetHeaderByHash(block.ParentHash())
			list := lists[i]
			pre := state.NewPrestate(context.Background(), chain.StateCache(), parent.Root, prestateKeys(list), 4)
			require.NotNil(t, pre)
			for k := 0; k <= len(block.Transactions())+2; k++ {
				ordered, err := chain.StateAt(parent)
				require.NoError(t, err)
				require.NoError(t, state.ApplyBALBefore(ordered, list, k))
				parallel, err := chain.StateAt(parent)
				require.NoError(t, err)
				parallel.SetPrestate(pre)
				require.NoError(t, state.ApplyBALBeforeParallel(parallel, list, k, 4))
				require.Equal(t, ordered.IntermediateRoot(true), parallel.IntermediateRoot(true), "block %d phase %d", block.NumberU64(), k)
			}
		}
	}
	for _, hardfork := range []string{"shanghai", "prague"} {
		c := newAmberListChain(t, hardfork)
		check(c.chain, c.blocks, c.lists)
	}
	_, chain, blocks, lists := amberParallelChain(t)
	check(chain, blocks, lists)
}

// benchTokenAddr holds a token whose balances are at the slot of the address:
// transfer(to, amount) with calldata to (32 bytes) || amount (32 bytes).
var benchTokenAddr = common.HexToAddress("0x000000000000000000000000000000000000e20c")

func benchTokenCode() []byte {
	return []byte{
		byte(vm.CALLER), byte(vm.DUP1), byte(vm.SLOAD), // c bal_c
		byte(vm.PUSH1), 0x20, byte(vm.CALLDATALOAD), // c bal_c amt
		byte(vm.SWAP1), byte(vm.SUB), // c bal_c-amt
		byte(vm.SWAP1), byte(vm.SSTORE),
		byte(vm.PUSH1), 0x00, byte(vm.CALLDATALOAD), byte(vm.DUP1), byte(vm.SLOAD), // to bal_to
		byte(vm.PUSH1), 0x20, byte(vm.CALLDATALOAD), byte(vm.ADD), // to bal_to+amt
		byte(vm.SWAP1), byte(vm.SSTORE),
		byte(vm.STOP),
	}
}

// benchLoopAddr runs keccak256 over 32 bytes of memory calldata[0:32] times.
var benchLoopAddr = common.HexToAddress("0x000000000000000000000000000000000000100f")

func benchLoopCode() []byte {
	return []byte{
		byte(vm.PUSH1), 0x00, byte(vm.CALLDATALOAD), // n
		byte(vm.JUMPDEST),                                                       // pc 3
		byte(vm.PUSH1), 0x20, byte(vm.PUSH1), 0x00, byte(vm.SHA3), byte(vm.POP), // hash
		byte(vm.PUSH1), 0x01, byte(vm.SWAP1), byte(vm.SUB), // n-1
		byte(vm.DUP1), byte(vm.PUSH1), 0x03, byte(vm.JUMPI),
		byte(vm.STOP),
	}
}

type benchBlockSpec struct {
	tokens   int    // token transfers
	hot      bool   // every token transfer goes to one receiver
	payments int    // plain value transfers
	known    bool   // payments go to existing accounts, the next sender, not new ones
	loops    int    // calls of the keccak loop
	iters    uint64 // iterations of each loop call
}

type benchBlock struct {
	chain  *BlockChain
	block  *types.Block
	parent *types.Header
	list   *types.BlockAccessList
}

var (
	benchBlocksMu sync.Mutex
	benchBlocks   = map[benchBlockSpec]*benchBlock{}
)

// makeBenchBlock builds a chain with one block of the given txs from distinct
// senders, from the Amber hardfork, and records its list in order.
func makeBenchBlock(b *testing.B, spec benchBlockSpec) *benchBlock {
	benchBlocksMu.Lock()
	defer benchBlocksMu.Unlock()
	if bb := benchBlocks[spec]; bb != nil {
		return bb
	}
	config := params.TestKaiaConfig("prague")
	config.AmberCompatibleBlock = big.NewInt(0)
	signer := types.LatestSignerForChainID(config.ChainID)
	rng := rand.New(rand.NewSource(1))
	n := spec.tokens + spec.payments + spec.loops
	keys := make([]*ecdsa.PrivateKey, n)
	storage := make(map[common.Hash]common.Hash, n)
	alloc := GenesisAlloc{balSystemAddr: {Code: []byte{byte(vm.STOP)}, Balance: common.Big0}}
	for i := range keys {
		key, err := crypto.GenerateKey()
		require.NoError(b, err)
		keys[i] = key
		addr := crypto.PubkeyToAddress(key.PublicKey)
		alloc[addr] = GenesisAccount{Balance: balFunds}
		if i < spec.tokens {
			storage[common.BytesToHash(addr[:])] = common.BigToHash(big.NewInt(1e18))
		}
	}
	alloc[benchTokenAddr] = GenesisAccount{Code: benchTokenCode(), Balance: common.Big0, Storage: storage}
	alloc[benchLoopAddr] = GenesisAccount{Code: benchLoopCode(), Balance: common.Big0}
	db := database.NewMemoryDBManager()
	genesis := (&Genesis{Config: config, Alloc: alloc}).MustCommit(db)
	sealer := balTestSealer{Faker: faker.NewFaker(), initAddr: crypto.PubkeyToAddress(keys[0].PublicKey)}

	randomAddr := func() common.Address {
		var a common.Address
		rng.Read(a[:])
		return a
	}
	hot := randomAddr()
	txs := make([]*types.Transaction, 0, n)
	for i, key := range keys {
		var (
			to     common.Address
			amount = common.Big0
			data   []byte
			gas    = uint64(100_000)
		)
		if i >= spec.tokens+spec.payments {
			to, data = benchLoopAddr, common.LeftPadBytes(new(big.Int).SetUint64(spec.iters).Bytes(), 32)
			gas = 100_000 + 100*spec.iters
		} else if i < spec.tokens {
			receiver := randomAddr()
			if spec.hot {
				receiver = hot
			}
			to = benchTokenAddr
			data = append(common.LeftPadBytes(receiver[:], 32), common.LeftPadBytes([]byte{1}, 32)...)
		} else if spec.known {
			to, amount = crypto.PubkeyToAddress(keys[(i+1)%len(keys)].PublicKey), big.NewInt(1)
		} else {
			to, amount = randomAddr(), big.NewInt(1)
		}
		tx, err := types.SignTx(types.NewTransaction(0, to, amount, gas, balGasPrice, data), signer, key)
		require.NoError(b, err)
		txs = append(txs, tx)
	}
	blocks, _ := GenerateChain(config, genesis, sealer, db, 1, func(_ int, g *BlockGen) {
		for _, tx := range txs {
			g.AddTx(tx)
		}
	})
	// No snapshot, as a node runs without --snapshot, and none generated in
	// the background while the blocks run.
	chain, err := NewBlockChain(db, &CacheConfig{
		CacheSize:            512,
		BlockInterval:        DefaultBlockInterval,
		TriesInMemory:        DefaultTriesInMemory,
		LivePruningRetention: DefaultLivePruningRetention,
		TrieNodeCacheConfig:  statedb.GetEmptyTrieNodeCacheConfig(),
	}, config, sealer, vm.Config{})
	require.NoError(b, err)
	chain.Processor().RegisterBlockStateModule(sealer)
	_, err = chain.InsertChain(blocks)
	require.NoError(b, err)

	block := blocks[0]
	parent := chain.GetHeaderByHash(block.ParentHash())
	sdb, err := chain.StateAt(parent)
	require.NoError(b, err)
	sdb.StartBAL(0)
	receipts, _, _, _, stats, err := chain.Processor().Process(context.Background(), block, sdb, vm.Config{})
	require.NoError(b, err)
	for i, r := range receipts {
		require.Equal(b, types.ReceiptStatusSuccessful, r.Status, "tx %d", i)
	}
	b.Logf("computation cost %d (limit %d)", stats.ComputationCost, params.DefaultAmberBlockComputationCostLimit)
	require.Equal(b, block.Root(), sdb.IntermediateRoot(true))
	bb := &benchBlock{chain: chain, block: block, parent: parent, list: sdb.BAL()}
	benchBlocks[spec] = bb
	return bb
}

// peakHeap samples the live heap until stop is called and returns the peak
// above the heap at the start.
func peakHeap() func() uint64 {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	read := func() uint64 { metrics.Read(sample); return sample[0].Value.Uint64() }
	base, peak := read(), uint64(0)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			if v := read(); v > peak {
				peak = v
			}
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	return func() uint64 {
		close(done)
		<-stopped
		if peak < base {
			return 0
		}
		return peak - base
	}
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// benchInOrder executes the block in order with the recorder, as a validator
// does without a list, up to the state root and the encoded list.
func benchInOrder(b *testing.B, bb *benchBlock) {
	var total time.Duration
	var peak uint64
	b.ResetTimer()
	for range b.N {
		runtime.GC()
		stop := peakHeap()
		start := time.Now()
		sdb, err := bb.chain.StateAt(bb.parent)
		require.NoError(b, err)
		sdb.StartBAL(0)
		_, _, _, _, _, err = bb.chain.Processor().Process(context.Background(), bb.block, sdb, vm.Config{})
		require.NoError(b, err)
		require.Equal(b, bb.block.Root(), sdb.IntermediateRoot(true))
		_, err = sdb.BAL().Encode()
		require.NoError(b, err)
		total += time.Since(start)
		peak = max(peak, stop())
	}
	b.ReportMetric(ms(total)/float64(b.N), "total-ms")
	b.ReportMetric(float64(peak)/(1<<20), "peak-MiB")
}

// benchParallel executes the block in parallel with its list, as
// ExecuteWithAccessList does, up to the state root.
func benchParallel(b *testing.B, bb *benchBlock, workers int) {
	sp := bb.chain.Processor().(*StateProcessor)
	var sum ParallelTiming
	var prefetch, root, total time.Duration
	var peak uint64
	b.ResetTimer()
	for range b.N {
		runtime.GC()
		stop := peakHeap()
		start := time.Now()
		var t ParallelTiming
		final, _, _, _, _, err := sp.processWithAccessList(context.Background(), bb.block, bb.parent, bb.list, vm.Config{}, workers, true, &t)
		require.NoError(b, err)
		processed := time.Now()
		require.Equal(b, bb.block.Root(), final.IntermediateRoot(true))
		end := time.Now()
		peak = max(peak, stop())

		prefetch += t.Prestate
		root += end.Sub(processed)
		total += end.Sub(start)
		sum.Prepare += t.Prepare
		sum.Execute += t.Execute
		sum.Phases += t.Phases
		sum.Final += t.Final
		sum.FinalPre += t.FinalPre
		sum.FinalWait += t.FinalWait
		sum.Merge += t.Merge
	}
	n := float64(b.N)
	b.ReportMetric(ms(prefetch)/n, "prestate-ms")
	b.ReportMetric(ms(sum.Prepare)/n, "prepare-cpu-ms")
	b.ReportMetric(ms(sum.Execute)/n, "exec-cpu-ms")
	b.ReportMetric(ms(sum.Phases)/n, "phases-ms")
	b.ReportMetric(ms(sum.Final)/n, "final-ms")
	b.ReportMetric(ms(sum.FinalPre)/n, "final-prep-ms")
	b.ReportMetric(ms(sum.FinalWait)/n, "final-wait-ms")
	b.ReportMetric(ms(sum.Merge)/n, "merge-ms")
	b.ReportMetric(ms(root)/n, "root-ms")
	b.ReportMetric(ms(total)/n, "total-ms")
	b.ReportMetric(float64(peak)/(1<<20), "peak-MiB")
}

// BenchmarkAccessListExecution compares executing synthetic blocks in order and
// in parallel with their list:
//
//	go test ./blockchain -run '^$' -bench BenchmarkAccessListExecution -benchtime 5x
func BenchmarkAccessListExecution(b *testing.B) {
	cases := []struct {
		name string
		spec benchBlockSpec
	}{}
	for _, n := range []int{200, 1000, 5000} {
		cases = append(cases,
			struct {
				name string
				spec benchBlockSpec
			}{fmt.Sprintf("token-%d", n), benchBlockSpec{tokens: n}},
			struct {
				name string
				spec benchBlockSpec
			}{fmt.Sprintf("token-hot-%d", n), benchBlockSpec{tokens: n, hot: true}},
			struct {
				name string
				spec benchBlockSpec
			}{fmt.Sprintf("payment-%d", n), benchBlockSpec{payments: n}},
		)
	}
	// A block of 10,000 value transfers.
	cases = append(cases, struct {
		name string
		spec benchBlockSpec
	}{"payment-10000", benchBlockSpec{payments: 10000}})
	// Token transfers add 3 entries each and payments 2, up to the limit.
	cases = append(cases, struct {
		name string
		spec benchBlockSpec
	}{"mix-limit", benchBlockSpec{tokens: 5000, payments: 8880}})
	// Loop calls up to the block computation cost limit, about 1,916 per
	// iteration: few heavy txs and many light ones.
	for _, c := range []struct {
		txs   int
		iters uint64
	}{{4, 52_000}, {40, 5_200}, {400, 520}} {
		cases = append(cases, struct {
			name string
			spec benchBlockSpec
		}{fmt.Sprintf("compute-%d", c.txs), benchBlockSpec{loops: c.txs, iters: c.iters}})
	}

	workerCounts := []int{1, 4, 8, runtime.GOMAXPROCS(0)}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			bb := makeBenchBlock(b, c.spec)
			b.Logf("%s: %d txs, %d list entries (limit %d)", c.name, len(bb.block.Transactions()), bb.list.WriteEntryCount(), params.DefaultAmberBlockAccessListEntryLimit)
			b.Run("in-order", func(b *testing.B) { benchInOrder(b, bb) })
			for _, w := range workerCounts {
				b.Run(fmt.Sprintf("parallel-%d", w), func(b *testing.B) { benchParallel(b, bb, w) })
			}
		})
	}
}

// propagatedWrites returns the writes of list as a node propagates them,
// decoded as the node it reaches decodes them.
func propagatedWrites(t *testing.T, header *types.Header, list *types.BlockAccessList) *types.BlockAccessList {
	enc, err := list.Writes().Encode()
	require.NoError(t, err)
	require.Equal(t, *header.BlockAccessListHash, crypto.Keccak256Hash(enc))
	writes, err := types.DecodeBAL(enc)
	require.NoError(t, err)
	return writes
}

// TestInsertChainAccessListWrites checks that the Amber blocks given the
// writes of their lists, as propagated with them, are executed in parallel and
// inserted as executed in order, and that wrong writes fall back to in order.
func TestInsertChainAccessListWrites(t *testing.T) {
	env, chain, blocks, lists := amberParallelChain(t)
	config := chain.Config()

	imported := newImportChain(t, env)
	amber := 0
	for i, block := range blocks {
		if !config.IsAmberForkEnabled(block.Number()) {
			continue
		}
		amber++
		imported.ProvideAccessListWrites(block.Hash(), propagatedWrites(t, block.Header(), lists[i]))
	}
	require.Positive(t, amber)
	parallel, failed := parallelBlockCounter.Count(), parallelFailedCounter.Count()
	_, err := imported.InsertChain(blocks)
	require.NoError(t, err)
	require.Equal(t, int64(amber), parallelBlockCounter.Count()-parallel)
	require.Equal(t, failed, parallelFailedCounter.Count())
	require.Equal(t, blocks[len(blocks)-1].Hash(), imported.CurrentBlock().Hash())
	for i, block := range blocks {
		gotReceipts, err := rlp.EncodeToBytes(imported.GetReceiptsByBlockHash(block.Hash()))
		require.NoError(t, err)
		wantReceipts, err := rlp.EncodeToBytes(chain.GetReceiptsByBlockHash(block.Hash()))
		require.NoError(t, err)
		require.Equal(t, wantReceipts, gotReceipts, "block %d", i+1)
	}

	// A wrong write runs the block in order, which inserts it.
	last := len(blocks) - 1
	writes := propagatedWrites(t, blocks[last].Header(), lists[last])
	findAccess(t, writes, balStoreAddr).StorageChanges[0].Changes[0].NewValue[31] ^= 1
	imported = newImportChain(t, env)
	imported.ProvideAccessListWrites(blocks[last].Hash(), writes)
	parallel, failed = parallelBlockCounter.Count(), parallelFailedCounter.Count()
	_, err = imported.InsertChain(blocks)
	require.NoError(t, err)
	require.Equal(t, blocks[last].Hash(), imported.CurrentBlock().Hash())
	require.Equal(t, parallel, parallelBlockCounter.Count())
	require.Equal(t, failed+1, parallelFailedCounter.Count())
	require.False(t, imported.HasBadBlock(blocks[last].Hash()))
}

// TestRecentBALWrites checks that a node keeps the writes of the lists of the
// live Amber blocks it executed, which match their headers, to send them with
// the blocks.
func TestRecentBALWrites(t *testing.T) {
	env, chain, blocks, _ := amberParallelChain(t)
	config := chain.Config()

	imported := newImportChain(t, env)
	for _, block := range blocks {
		_, err := imported.InsertChain(types.Blocks{block})
		require.NoError(t, err)
		enc := imported.RecentBALWrites(block.Hash())
		if !config.IsAmberForkEnabled(block.Number()) {
			require.Nil(t, enc, "block %d", block.NumberU64())
			continue
		}
		require.NotNil(t, enc, "block %d", block.NumberU64())
		require.Equal(t, *block.Header().BlockAccessListHash, crypto.Keccak256Hash(enc), "block %d", block.NumberU64())
	}

	// Blocks inserted together, as a sync does, are not kept.
	batch := newImportChain(t, env)
	_, err := batch.InsertChain(blocks)
	require.NoError(t, err)
	for _, block := range blocks {
		require.Nil(t, batch.RecentBALWrites(block.Hash()), "block %d", block.NumberU64())
	}
}
