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
package work

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/kaiachain/kaia/accounts"
	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus"
	"github.com/kaiachain/kaia/consensus/faker"
	consensusmocks "github.com/kaiachain/kaia/consensus/mocks"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/event"
	"github.com/kaiachain/kaia/kaiax/valset"
	valset_mock "github.com/kaiachain/kaia/kaiax/valset/mock"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/work/mocks"
	"github.com/stretchr/testify/require"
)

// newSequenceEvent stands in for istanbul.NewSequenceEvent.
type newSequenceEvent struct{}

type testBackend struct {
	chain  BlockChain
	txPool TxPool
}

func (b *testBackend) AccountManager() accounts.AccountManager { return nil }
func (b *testBackend) BlockChain() BlockChain                  { return b.chain }
func (b *testBackend) TxPool() TxPool                          { return b.txPool }
func (b *testBackend) ChainDB() database.DBManager             { return nil }
func (b *testBackend) ReBroadcastTxs(types.Transactions)       {}

// newTestWorker runs a worker's update loop on finalizeCh and mux. Each new sequence it takes is sent on taken.
func newTestWorker(t *testing.T, ctrl *gomock.Controller, engine consensus.Engine, finalizeCh <-chan *consensus.ExecutionResult, mux *event.TypeMux) (w *worker, taken <-chan struct{}) {
	chain := mocks.NewMockBlockChain(ctrl)
	chain.EXPECT().VMConfig().Return(vm.Config{}).AnyTimes()
	chain.EXPECT().CurrentBlock().Return(types.NewBlockWithHeader(&types.Header{Number: big.NewInt(0), Time: big.NewInt(0)})).AnyTimes()
	chain.EXPECT().Validator().Return(&fakeValidator{}).AnyTimes()
	// commitNewWork stops at Pending.
	takenCh := make(chan struct{}, 1)
	txPool := mocks.NewMockTxPool(ctrl)
	txPool.EXPECT().CurrentBlockNumber().Return(uint64(0)).AnyTimes()
	txPool.EXPECT().Pending().DoAndReturn(func() (map[common.Address]types.Transactions, error) {
		takenCh <- struct{}{}
		return nil, errors.New("no pending txs")
	}).AnyTimes()

	var txsFeed, headFeed, sideFeed event.Feed
	w = &worker{
		config:         params.TestChainConfig,
		engine:         engine,
		backend:        &testBackend{chain: chain, txPool: txPool},
		chain:          chain,
		txsCh:          make(chan blockchain.NewTxsEvent, txChanSize),
		chainHeadCh:    make(chan blockchain.ChainHeadEvent, chainHeadChanSize),
		chainSideCh:    make(chan blockchain.ChainSideEvent, chainSideChanSize),
		finalizeCh:     finalizeCh,
		newSequenceSub: mux.Subscribe(newSequenceEvent{}),
	}
	w.txsSub = txsFeed.Subscribe(w.txsCh)
	w.chainHeadSub = headFeed.Subscribe(w.chainHeadCh)
	w.chainSideSub = sideFeed.Subscribe(w.chainSideCh)
	go w.update()
	t.Cleanup(w.chainHeadSub.Unsubscribe)
	return w, takenCh
}

// Tests that starting or stopping the engine doesn't deadlock when the update loop gets a result meanwhile.
func TestWorkerStartStopWithPendingResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		expect func(engine *consensusmocks.MockEngine, engineCall func() error)
		run    func(w *worker)
	}{
		{
			name: "start",
			expect: func(engine *consensusmocks.MockEngine, engineCall func() error) {
				engine.EXPECT().Start(gomock.Any(), gomock.Any()).DoAndReturn(func(consensus.ChainReader, consensus.Executor) error { return engineCall() })
			},
			run: func(w *worker) { w.start() },
		},
		{
			name: "stop",
			expect: func(engine *consensusmocks.MockEngine, engineCall func() error) {
				engine.EXPECT().Stop().DoAndReturn(engineCall)
			},
			run: func(w *worker) { w.stop() },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			engine := consensusmocks.NewMockEngine(ctrl)
			finalizeCh := make(chan *consensus.ExecutionResult)
			mux := new(event.TypeMux)
			w, taken := newTestWorker(t, ctrl, engine, finalizeCh, mux)

			// Like the engine: a Seal left from before the stop returns nil, then a new sequence waits for the update loop.
			tc.expect(engine, func() error {
				finalizeCh <- nil
				return mux.Post(newSequenceEvent{})
			})
			done := make(chan struct{})
			go func() {
				tc.run(w)
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("worker %s deadlocked", tc.name)
			}
			select {
			case <-taken:
			case <-time.After(time.Second):
				t.Fatal("update loop didn't take the new sequence")
			}
		})
	}
}

// Tests that the update loop doesn't deadlock posting its own ChainHeadEvent when chainHeadCh is full.
// The loop is the only reader of chainHeadCh, so it must not block sending to it.
func TestWorkerPostOwnChainHeadWithFullChannel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		queued int // ChainHeadEvents imported while the loop writes the mined block
	}{
		{name: "not full", queued: chainHeadChanSize - 2},
		{name: "full", queued: chainHeadChanSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			engine := consensusmocks.NewMockEngine(ctrl)
			chain := mocks.NewMockBlockChain(ctrl)
			var txsFeed, headFeed, sideFeed event.Feed

			// Like an importer holding bc.mu, WriteBlockWithState waits for release.
			writing, release := make(chan struct{}), make(chan struct{})
			chain.EXPECT().WriteBlockWithState(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
				func(*types.Block, []*types.Receipt, *state.StateDB) (blockchain.WriteResult, error) {
					close(writing)
					<-release
					return blockchain.WriteResult{Status: blockchain.CanonStatTy}, nil
				})
			// Like BlockChain.PostChainEvents, send the ChainHeadEvent on the head feed.
			posted := make(chan struct{})
			chain.EXPECT().PostChainEvents(gomock.Any(), gomock.Any()).DoAndReturn(func(events []interface{}, _ []*types.Log) {
				for _, ev := range events {
					if head, ok := ev.(blockchain.ChainHeadEvent); ok {
						headFeed.Send(head)
					}
				}
				close(posted)
			})

			finalizeCh := make(chan *consensus.ExecutionResult)
			mux := new(event.TypeMux)
			statedb, _ := state.New(common.Hash{}, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
			header := &types.Header{Number: big.NewInt(1), Time: big.NewInt(1)}
			w := &worker{
				config:         params.TestChainConfig,
				engine:         engine,
				chain:          chain,
				mux:            mux,
				txsCh:          make(chan blockchain.NewTxsEvent, txChanSize),
				chainHeadCh:    make(chan blockchain.ChainHeadEvent, chainHeadChanSize),
				chainSideCh:    make(chan blockchain.ChainSideEvent, chainSideChanSize),
				finalizeCh:     finalizeCh,
				newSequenceSub: mux.Subscribe(newSequenceEvent{}),
				pendingWork:    &Task{state: statedb, header: header},
			}
			w.txsSub = txsFeed.Subscribe(w.txsCh)
			w.chainHeadSub = headFeed.Subscribe(w.chainHeadCh)
			w.chainSideSub = sideFeed.Subscribe(w.chainSideCh)
			go w.update()
			t.Cleanup(w.chainHeadSub.Unsubscribe)

			block := types.NewBlockWithHeader(header)
			finalizeCh <- &consensus.ExecutionResult{State: statedb, Block: block}
			<-writing
			for i := 0; i < tc.queued; i++ {
				headFeed.Send(blockchain.ChainHeadEvent{Block: block})
			}
			close(release)

			// The next import must be able to post its ChainHeadEvent.
			done := make(chan struct{})
			go func() {
				headFeed.Send(blockchain.ChainHeadEvent{Block: block})
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatalf("update loop deadlocked posting its ChainHeadEvent, chainHeadCh len=%d", len(w.chainHeadCh))
			}
			select {
			case <-posted:
			case <-time.After(time.Second):
				t.Fatal("mined block's chain events weren't posted")
			}
		})
	}
}

type fakeValidator struct {
	blockchain.Validator
	valset valset.ValsetModule
}

func (v *fakeValidator) ValsetModule() valset.ValsetModule { return v.valset }

// Tests that commitNewWork stops before PrepareHeader unless the node is a qualified validator of the next block.
func TestCommitNewWorkQualifiedOnly(t *testing.T) {
	var (
		nodeAddr = common.HexToAddress("0xa01")
		other    = common.HexToAddress("0xa02")
	)
	for _, tc := range []struct {
		name          string
		qualified     []common.Address
		qualifiedErr  error
		prepareHeader bool
	}{
		{"qualified", []common.Address{other, nodeAddr}, nil, true},
		{"not qualified", []common.Address{other}, nil, false},
		{"qualified validators unavailable", nil, errors.New("no state"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mValset := valset_mock.NewMockValsetModule(ctrl)
			mValset.EXPECT().GetQualifiedValidators(uint64(1)).Return(tc.qualified, tc.qualifiedErr)

			chain := mocks.NewMockBlockChain(ctrl)
			chain.EXPECT().CurrentBlock().Return(types.NewBlockWithHeader(&types.Header{Number: big.NewInt(0), Time: big.NewInt(0)})).AnyTimes()
			chain.EXPECT().Validator().Return(&fakeValidator{valset: mValset}).AnyTimes()
			txPool := mocks.NewMockTxPool(ctrl)
			txPool.EXPECT().CurrentBlockNumber().Return(uint64(0)).AnyTimes()
			if tc.prepareHeader {
				txPool.EXPECT().Pending().Return(nil, nil)
				chain.EXPECT().PrepareHeader(gomock.Any()).Return(errors.New("stop"))
			}

			w := &worker{
				config:   &params.ChainConfig{},
				backend:  &testBackend{chain: chain, txPool: txPool},
				chain:    chain,
				nodeAddr: nodeAddr,
			}
			w.commitNewWork()
		})
	}
}

// amberLimitResult is what a block producer kept from the txs it was given.
type amberLimitResult struct {
	txs     int
	cost    uint64 // computation cost of the kept txs
	entries uint64 // entries of the block access list before FinalizeState
	leftOut []*types.Transaction
}

// produceWithLimits builds block 1 with the worker from n txs of one sender,
// each storing a new slot of the store contract, under the given Amber block
// (nil: no Amber) and limits (0: default).
func produceWithLimits(t *testing.T, amber *big.Int, costLimit, entryLimit uint64, n int) amberLimitResult {
	var (
		config   = params.TestKaiaConfig("prague")
		gasPrice = big.NewInt(25 * params.Gkei)
		store    = common.HexToAddress("0x000000000000000000000000000000000000570e")
	)
	config.AmberCompatibleBlock = amber
	config.AmberBlockComputationCostLimit = costLimit
	config.AmberBlockAccessListEntryLimit = entryLimit
	key, _ := crypto.GenerateKey()
	sender := crypto.PubkeyToAddress(key.PublicKey)
	gspec := &blockchain.Genesis{Config: config, Alloc: blockchain.GenesisAlloc{
		store:  {Code: balStoreCode, Balance: common.Big0},
		sender: {Balance: new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.KAIA))},
	}}
	engine := faker.NewFaker()
	db := database.NewMemoryDBManager()
	gspec.MustCommit(db)
	chain, err := blockchain.NewBlockChain(db, nil, config, engine, vm.Config{})
	require.NoError(t, err)
	t.Cleanup(chain.Stop)
	genesis := chain.Genesis()

	genDB := database.NewMemoryDBManager()
	gspec.MustCommit(genDB)
	template, _ := blockchain.GenerateChain(config, genesis, engine, genDB, 1, func(int, *blockchain.BlockGen) {})
	header := types.CopyHeader(template[0].Header())
	header.GasUsed, header.Root, header.BlockAccessListHash = 0, common.Hash{}, nil

	signer := types.LatestSignerForChainID(config.ChainID)
	var all types.Transactions
	for i := range n {
		data := make([]byte, 64)
		data[31], data[63] = byte(i+1), 0x22
		tx, err := types.SignTx(types.NewTransaction(uint64(i), store, common.Big0, 100_000, gasPrice, data), signer, key)
		require.NoError(t, err)
		all = append(all, tx)
	}
	txs := types.NewTransactionsByPriceAndNonce(signer, map[common.Address]types.Transactions{sender: all}, header.BaseFee)

	statedb, err := chain.StateAt(genesis.Header())
	require.NoError(t, err)
	startBlockAccessRecorder(config, statedb, header)
	require.NoError(t, chain.Processor().InitializeState(header, statedb))
	task := NewTask(config, signer, statedb, header)
	task.ApplyTransactions(txs, chain, sender, nil)

	entries, _ := statedb.BALStats()
	res := amberLimitResult{txs: len(task.Transactions()), cost: task.computationCost, entries: entries}
	res.leftOut = all[res.txs:]

	// The block is valid: another node imports it.
	block, err := chain.Processor().FinalizeState(header, statedb, task.Transactions(), task.Receipts())
	require.NoError(t, err)
	importer := database.NewMemoryDBManager()
	gspec.MustCommit(importer)
	validator, err := blockchain.NewBlockChain(importer, nil, config, engine, vm.Config{})
	require.NoError(t, err)
	t.Cleanup(validator.Stop)
	_, err = validator.InsertChain(types.Blocks{block})
	require.NoError(t, err)

	// Validators get the same computation cost from Process.
	replayed, err := validator.StateAt(genesis.Header())
	require.NoError(t, err)
	_, _, _, _, stats, err := validator.Processor().Process(context.Background(), block, replayed, vm.Config{})
	require.NoError(t, err)
	if amber != nil && config.IsAmberForkEnabled(block.Number()) {
		require.Equal(t, res.cost, stats.ComputationCost)
	}
	require.NotZero(t, stats.ComputationCost)
	return res
}

// TestProducerAmberLimits checks that a block producer from the Amber hardfork
// keeps a tx that makes the block reach a limit exactly, leaves out the tx
// that would cross it by one and closes the block, and applies no limit
// before Amber.
func TestProducerAmberLimits(t *testing.T) {
	amber := common.Big0

	// The cost and the entries of the first two txs.
	two := produceWithLimits(t, amber, 0, 0, 2)
	require.Equal(t, 2, two.txs)
	require.NotZero(t, two.cost)
	one := produceWithLimits(t, amber, 0, 0, 1)
	require.Less(t, one.cost, two.cost)
	require.Less(t, one.entries, two.entries)

	t.Run("computation cost", func(t *testing.T) {
		res := produceWithLimits(t, amber, two.cost, 0, 3)
		require.Equal(t, 2, res.txs, "exactly the limit")
		require.Equal(t, two.cost, res.cost)
		for _, tx := range res.leftOut {
			require.False(t, tx.IsMarkedUnexecutable(), "a tx left out by a block limit stays executable")
		}

		res = produceWithLimits(t, amber, two.cost-1, 0, 3)
		require.Equal(t, 1, res.txs, "the second tx crosses the limit by one")
		require.Equal(t, one.cost, res.cost)
	})

	t.Run("block access list entries", func(t *testing.T) {
		// The producer leaves room for FinalizeState.
		res := produceWithLimits(t, amber, 0, two.entries+amberFinalizeEntryReserve, 3)
		require.Equal(t, 2, res.txs, "exactly the limit")
		require.Equal(t, two.entries, res.entries)

		res = produceWithLimits(t, amber, 0, two.entries+amberFinalizeEntryReserve-1, 3)
		require.Equal(t, 1, res.txs, "the second tx crosses the limit by one")
	})

	t.Run("before Amber", func(t *testing.T) {
		res := produceWithLimits(t, big.NewInt(100), one.cost-1, one.entries, 3)
		require.Equal(t, 3, res.txs)
		require.Zero(t, res.cost, "not counted before Amber")
		res = produceWithLimits(t, nil, one.cost-1, one.entries, 3)
		require.Equal(t, 3, res.txs)
	})
}

// balStoreCode stores calldata[32:64] at slot calldata[0:32] after reading it.
var balStoreCode = []byte{
	byte(vm.PUSH1), 0x00, byte(vm.CALLDATALOAD), byte(vm.SLOAD), byte(vm.POP),
	byte(vm.PUSH1), 0x20, byte(vm.CALLDATALOAD),
	byte(vm.PUSH1), 0x00, byte(vm.CALLDATALOAD),
	byte(vm.SSTORE),
	byte(vm.STOP),
}

// TestProducerBlockAccessList builds an Amber block with the worker, from txs
// among which one cannot be included, and inserts it into another chain, which
// re-executes it and checks the hash of the whole list, reads included.
func TestProducerBlockAccessList(t *testing.T) {
	var (
		config   = params.TestKaiaConfig("prague")
		gasPrice = big.NewInt(25 * params.Gkei)
		funds    = new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.KAIA))
		store    = common.HexToAddress("0x000000000000000000000000000000000000570e")
		keys     []*ecdsa.PrivateKey
		addrs    []common.Address
	)
	config.AmberCompatibleBlock = common.Big0
	alloc := blockchain.GenesisAlloc{store: {Code: balStoreCode, Balance: common.Big0}}
	for i := range 3 {
		key, _ := crypto.GenerateKey()
		keys, addrs = append(keys, key), append(addrs, crypto.PubkeyToAddress(key.PublicKey))
		balance := funds
		if i == 2 {
			balance = big.NewInt(1) // cannot pay for gas
		}
		alloc[addrs[i]] = blockchain.GenesisAccount{Balance: balance}
	}
	gspec := &blockchain.Genesis{Config: config, Alloc: alloc}
	engine := faker.NewFaker()
	newChain := func() *blockchain.BlockChain {
		db := database.NewMemoryDBManager()
		gspec.MustCommit(db)
		chain, err := blockchain.NewBlockChain(db, nil, config, engine, vm.Config{})
		require.NoError(t, err)
		t.Cleanup(chain.Stop)
		return chain
	}
	producerChain, validatorChain := newChain(), newChain()
	genesis := producerChain.Genesis()

	// The header of block 1 as the chain maker builds it, before execution.
	genDB := database.NewMemoryDBManager()
	gspec.MustCommit(genDB)
	template, _ := blockchain.GenerateChain(config, genesis, engine, genDB, 1, func(int, *blockchain.BlockGen) {})
	header := types.CopyHeader(template[0].Header())
	header.GasUsed, header.Root, header.BlockAccessListHash = 0, common.Hash{}, nil

	signer := types.LatestSignerForChainID(config.ChainID)
	slotData := func(slot, value byte) []byte {
		data := make([]byte, 64)
		data[31], data[63] = slot, value
		return data
	}
	sign := func(from int, nonce uint64, to common.Address, data []byte) *types.Transaction {
		tx, err := types.SignTx(types.NewTransaction(nonce, to, common.Big1, 100_000, gasPrice, data), signer, keys[from])
		require.NoError(t, err)
		return tx
	}
	// The tx of addrs[2] fails for lack of funds and is left out. It is the
	// highest priced, so it runs first and loads the store contract and its slot.
	failing, err := types.SignTx(types.NewTransaction(0, store, common.Big0, 100_000, new(big.Int).Mul(gasPrice, big.NewInt(2)), slotData(1, 0x11)), signer, keys[2])
	require.NoError(t, err)
	txs := types.NewTransactionsByPriceAndNonce(signer, map[common.Address]types.Transactions{
		addrs[0]: {sign(0, 0, store, slotData(1, 0x22)), sign(0, 1, addrs[1], nil)},
		addrs[1]: {sign(1, 0, store, slotData(2, 0x33))},
		addrs[2]: {failing},
	}, header.BaseFee)

	statedb, err := producerChain.StateAt(genesis.Header())
	require.NoError(t, err)
	exec := NewDefaultExecutor(config, producerChain, addrs[0], vm.Config{})
	// In the order of the worker: the recorder, InitializeState (EIP-2935
	// writes the parent hash), then the executor of the consensus engine.
	startBlockAccessRecorder(config, statedb, header)
	require.NoError(t, producerChain.Processor().InitializeState(header, statedb))
	require.NoError(t, exec.ResetWithState(statedb, header))
	task := NewTask(config, signer, statedb, header)
	task.ApplyTransactions(txs, producerChain, addrs[0], nil)
	require.Len(t, task.Transactions(), 3, "the failing tx is left out")
	block, err := producerChain.Processor().FinalizeState(header, statedb, task.Transactions(), task.Receipts())
	require.NoError(t, err)
	require.NotNil(t, block.Header().BlockAccessListHash)
	produced, err := statedb.BAL().Encode()
	require.NoError(t, err)
	for _, a := range statedb.BAL().Accounts {
		require.NotEqual(t, addrs[2], a.Address, "the sender of the dropped tx is recorded")
	}

	// The validator re-executes the block and checks its list hash.
	_, err = validatorChain.InsertChain(types.Blocks{block})
	require.NoError(t, err)
	validated, err := validatorChain.StateAt(genesis.Header())
	require.NoError(t, err)
	validated.StartBAL(0)
	_, _, _, _, _, err = validatorChain.Processor().Process(context.Background(), block, validated, vm.Config{})
	require.NoError(t, err)
	validated.IntermediateRoot(true)
	replayed, err := validated.BAL().Encode()
	require.NoError(t, err)
	require.Equal(t, replayed, produced)
}
