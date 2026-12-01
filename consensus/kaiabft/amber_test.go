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

package kaiabft

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus"
	"github.com/kaiachain/kaia/consensus/bft"
	"github.com/kaiachain/kaia/consensus/istanbul"
	"github.com/kaiachain/kaia/consensus/mocks"
	"github.com/kaiachain/kaia/crypto"
	valset_mock "github.com/kaiachain/kaia/kaiax/valset/mock"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

func amberConfig() *params.ChainConfig {
	return &params.ChainConfig{PermissionlessCompatibleBlock: big.NewInt(0), AmberCompatibleBlock: big.NewInt(0)}
}

// amberBlock returns a block at number whose header commits the writes hash of
// a BAL, and the RLP of the BAL with a read.
func amberBlock(t *testing.T, number int64) (*types.Block, []byte) {
	list := &types.BlockAccessList{Accounts: []types.AccountChanges{
		{Address: common.HexToAddress("0x01"), StorageReads: []common.Hash{common.HexToHash("0x11")}},
		{Address: common.HexToAddress("0x02"), BalanceChanges: []types.BalanceChange{{BlockAccessIndex: 1, PostBalance: big.NewInt(5)}}},
		{Address: common.HexToAddress("0x03"), BalanceChanges: []types.BalanceChange{{BlockAccessIndex: 1, PostBalance: big.NewInt(7)}}},
	}}
	hash, err := list.Hash()
	require.NoError(t, err)
	enc, err := list.Encode()
	require.NoError(t, err)
	// An istanbul extra without committed seals, as a proposal has.
	extra, err := rlp.EncodeToBytes(&istanbul.IstanbulExtra{})
	require.NoError(t, err)
	header := &types.Header{
		Number: big.NewInt(number), ParentHash: common.Hash{1}, Time: big.NewInt(0), BlockAccessListHash: &hash,
		Extra: append(make([]byte, istanbul.IstanbulExtraVanity), extra...),
	}
	return types.NewBlockWithHeader(header), enc
}

// newAmberMachine returns a machine of this node at (10, round) in the
// Prepared state with block accepted from a PRE-PREPARE carrying accessList.
func newAmberMachine(t *testing.T, cfg *params.ChainConfig, block *types.Block, accessList []byte) (*machine, common.Address) {
	chain := &fakeChain{cfg: cfg, current: newEmptyBlock(0, common.Hash{})}
	b, key := newTestBackend(t, chain)
	self := crypto.PubkeyToAddress(key.PublicKey)
	ctrl := gomock.NewController(t)
	mValset := valset_mock.NewMockValsetModule(ctrl)
	other := common.HexToAddress("0xbeef")
	mValset.EXPECT().GetProposer(gomock.Any(), gomock.Any()).Return(other, nil).AnyTimes()
	b.valsetModule = mValset
	m := newTestMachine(b, 10, 0, block, []common.Address{self})
	m.preprepare.Parts = amberParts(accessList)
	m.state = statePrepared
	m.proposer = other
	return m, self
}

func requireCode(t *testing.T, msg *wireMessage, code uint64) {
	t.Helper()
	require.Equal(t, code, msg.Code)
}

func TestCheckProposalAccessList(t *testing.T) {
	block, enc := amberBlock(t, 10)
	view := &bft.View{Sequence: big.NewInt(10), Round: big.NewInt(0)}
	pp := func(b *types.Block, list []byte) *bft.Preprepare {
		return &bft.Preprepare{View: view, Proposal: b, Parts: amberParts(list)}
	}
	check := func(cfg *params.ChainConfig, pp *bft.Preprepare) error {
		_, err := checkProposalAccessList(cfg, pp, len(pp.AccessList()))
		return err
	}

	list, err := checkProposalAccessList(amberConfig(), pp(block, enc), len(enc))
	require.NoError(t, err)
	got, err := list.Encode()
	require.NoError(t, err)
	require.Equal(t, enc, got)
	list, err = checkProposalAccessList(permissionlessConfig(), pp(newEmptyBlock(10, common.Hash{1}), nil), 0)
	require.NoError(t, err)
	require.Nil(t, list)

	require.NoError(t, check(amberConfig(), pp(block, enc)))
	require.ErrorIs(t, check(amberConfig(), pp(block, nil)), errMissingAccessList)
	require.ErrorIs(t, check(permissionlessConfig(), pp(block, enc)), errUnexpectedAccessList)
	require.NoError(t, check(permissionlessConfig(), pp(newEmptyBlock(10, common.Hash{1}), nil)))
	require.Error(t, check(amberConfig(), pp(block, []byte{0x01})), "not a list")

	// The hash of the whole BAL is required from Amber and refused before.
	noHash := &bft.Preprepare{View: view, Proposal: block, Parts: bft.WithAccessList(nil, enc)}
	require.ErrorIs(t, check(amberConfig(), noHash), errMissingAccessListHash)
	hashOnly := &bft.Preprepare{View: view, Proposal: newEmptyBlock(10, common.Hash{1}), Parts: bft.WithAccessListHash(nil, common.Hash{1})}
	require.ErrorIs(t, check(permissionlessConfig(), hashOnly), errUnexpectedAccessList)

	// A hint is not checked against the header: it leaves out what the
	// validators predict, and they check their own list.
	other, otherEnc := amberBlock(t, 10)
	header := other.Header()
	header.BlockAccessListHash = &common.Hash{9}
	require.NoError(t, check(amberConfig(), pp(types.NewBlockWithHeader(header), otherEnc)))

	// The consensus limit of a hint counts reads and writes: 3 accounts and
	// one read slot.
	defer func(limit uint64) { accessListHintEntryLimit = limit }(accessListHintEntryLimit)
	accessListHintEntryLimit = 4
	require.NoError(t, check(amberConfig(), pp(block, enc)))
	accessListHintEntryLimit = 3
	require.ErrorIs(t, check(amberConfig(), pp(block, enc)), errAccessListHintEntryLimit)
	accessListHintEntryLimit = uint64(params.DefaultAmberAccessListHintEntryLimit)

	// The size limit of the txs and the hint together; the header is not
	// counted.
	limit := uint64(params.MaxProposalSize - len(enc))
	require.NoError(t, check(amberConfig(), pp(withTxsSize(t, block.Header(), limit), enc)))
	require.ErrorIs(t, check(amberConfig(), pp(withTxsSize(t, block.Header(), limit+1), enc)), blockchain.ErrProposalSizeLimit)
	bigHeader := types.CopyHeader(block.Header())
	bigHeader.Extra = make([]byte, params.MaxProposalSize)
	require.NoError(t, check(amberConfig(), pp(types.NewBlockWithHeader(bigHeader), enc)))
}

// withSize returns a block with header whose RLP is size bytes, padded with
// extra data.
// amberParts returns the parts of an Amber PRE-PREPARE with list as the hint
// and its hash as the hash of the whole BAL, nil if list is empty.
func amberParts(list []byte) []bft.Part {
	if len(list) == 0 {
		return nil
	}
	return bft.WithAccessListHash(bft.WithAccessList(nil, list), crypto.Keccak256Hash(list))
}

// withTxsSize returns a block with header and one tx of size bytes.
func withTxsSize(t *testing.T, header *types.Header, size uint64) *types.Block {
	n := int64(size)
	for range 5 {
		tx := types.NewTransaction(0, common.Address{1}, common.Big0, 21000, common.Big1, make([]byte, n))
		diff := int64(size) - int64(tx.Size())
		if diff == 0 {
			return types.NewBlockWithHeader(header).WithBody(types.Transactions{tx})
		}
		n += diff
		require.GreaterOrEqual(t, n, int64(0))
	}
	t.Fatalf("no tx of %d bytes", size)
	return nil
}

// From Amber the COMMIT waits for the execution, and goes out once the
// execution verified the proposal with the BAL of the PRE-PREPARE.
func TestAmberCommitWaitsForExecution(t *testing.T) {
	block, enc := amberBlock(t, 10)
	m, _ := newAmberMachine(t, amberConfig(), block, enc)
	msgs, stop := captureMessages(m.b)
	defer stop()

	m.trySendCommit()
	expectNoMessage(t, msgs)
	require.True(t, m.commitPending)

	// An outcome of another height is ignored.
	m.handleExecResult(execResultEvent{Number: 11, Hash: block.Hash(), AccessList: enc, ListHash: crypto.Keccak256Hash(enc)})
	expectNoMessage(t, msgs)

	m.handleExecResult(execResultEvent{Number: 10, Hash: block.Hash(), AccessList: enc, ListHash: crypto.Keccak256Hash(enc)})
	requireCode(t, recvMessage(t, msgs), bft.MsgCommit)
	require.False(t, m.commitPending)

	// A later PREPARE quorum path sends it at once.
	m.trySendCommit()
	requireCode(t, recvMessage(t, msgs), bft.MsgCommit)
}

// Before Amber the COMMIT is sent at once, as before.
func TestCommitBeforeAmberDoesNotWait(t *testing.T) {
	block := newEmptyBlock(10, common.Hash{1})
	m, _ := newAmberMachine(t, permissionlessConfig(), block, nil)
	msgs, stop := captureMessages(m.b)
	defer stop()
	m.trySendCommit()
	requireCode(t, recvMessage(t, msgs), bft.MsgCommit)
}

// A valid block whose PRE-PREPARE carries another BAL hash than the one of
// this node's execution is not committed in that round: the BAL, reads
// included, is a function of the block, so a different hash is the proposer's
// fault, which the failed round counts in its PFS. The block stays valid and
// locked, and commits with the right hash.
func TestAmberAccessListHashMismatchStartsNextRound(t *testing.T) {
	block, enc := amberBlock(t, 10)
	wrong := append([]byte{}, enc...)
	wrong[len(wrong)-1] ^= 1
	m, _ := newAmberMachine(t, amberConfig(), block, wrong)
	m.lockedHash = block.Hash()
	msgs, stop := captureMessages(m.b)
	defer stop()

	m.trySendCommit()
	m.handleExecResult(execResultEvent{Number: 10, Hash: block.Hash(), AccessList: enc, ListHash: crypto.Keccak256Hash(enc)})
	requireCode(t, recvMessage(t, msgs), bft.MsgRoundChange)
	expectNoMessage(t, msgs)
	require.False(t, m.commitPending)
	require.True(t, m.isHashLocked())
	require.False(t, m.isInvalidProposal(block.Hash()))
	require.False(t, m.needsExecution(block.Hash()))

	// The same block with the hash of this node commits.
	m.preprepare.Parts = amberParts(enc)
	m.trySendCommit()
	requireCode(t, recvMessage(t, msgs), bft.MsgCommit)
}

// A proposal found invalid by execution is not committed, releases the lock
// and is rejected when proposed again in the sequence.
func TestAmberInvalidExecutionReleasesLock(t *testing.T) {
	block, enc := amberBlock(t, 10)
	m, _ := newAmberMachine(t, amberConfig(), block, enc)
	m.lockedHash = block.Hash()
	msgs, stop := captureMessages(m.b)
	defer stop()

	m.trySendCommit()
	m.handleExecResult(execResultEvent{Number: 10, Hash: block.Hash(), Err: errors.New("invalid merkle root")})
	requireCode(t, recvMessage(t, msgs), bft.MsgRoundChange)
	expectNoMessage(t, msgs)
	require.False(t, m.isHashLocked())
	require.True(t, m.isInvalidProposal(block.Hash()))
	require.False(t, m.needsExecution(block.Hash()))

	// The next round, whose proposer proposes it again.
	m.state, m.waitingForRoundChange = stateAcceptRequest, false
	m.proposer = m.b.address
	pp := &bft.Preprepare{View: m.currentView(), Proposal: block, Parts: amberParts(enc)}
	require.ErrorIs(t, m.handlePreprepare(&wireMessage{Code: bft.MsgPreprepare, Msg: mustEncode(t, pp)}, m.b.address), errRejectedProposal)
}

// A failure of this node, such as a state read error, is neither a vote nor a
// rejection.
func TestAmberLocalFailureDoesNotVote(t *testing.T) {
	block, enc := amberBlock(t, 10)
	m, _ := newAmberMachine(t, amberConfig(), block, enc)
	m.lockedHash = block.Hash()
	msgs, stop := captureMessages(m.b)
	defer stop()

	m.trySendCommit()
	m.handleExecResult(execResultEvent{Number: 10, Hash: block.Hash(), Err: errors.New("missing trie node"), Local: true})
	expectNoMessage(t, msgs)
	require.True(t, m.isHashLocked())
	require.False(t, m.isInvalidProposal(block.Hash()))
	require.True(t, m.commitPending)
}

// A locked block proposed again carries the BAL of this node's execution; if
// the node has not verified it yet, it proposes it once verified.
func TestAmberReproposeLockedWithOwnAccessList(t *testing.T) {
	block, enc := amberBlock(t, 10)
	wrong := append([]byte{}, enc...)
	wrong[len(wrong)-1] ^= 1
	m, self := newAmberMachine(t, amberConfig(), block, wrong)
	m.lockedHash = block.Hash()
	m.proposer = self
	m.state = stateAcceptRequest
	msgs, stop := captureMessages(m.b)
	defer stop()

	m.reproposeLocked()
	expectNoMessage(t, msgs)
	require.NotNil(t, m.reproposal)

	m.handleExecResult(execResultEvent{Number: 10, Hash: block.Hash(), AccessList: enc, ListHash: crypto.Keccak256Hash(enc)})
	msg := recvMessage(t, msgs)
	requireCode(t, msg, bft.MsgPreprepare)
	var pp *bft.Preprepare
	require.NoError(t, msg.Decode(&pp))
	require.Equal(t, enc, pp.AccessList(), "its own BAL, not the one it received")
	require.Nil(t, m.reproposal)

	// Verified already: proposed at once.
	m.reproposeLocked()
	msg = recvMessage(t, msgs)
	require.NoError(t, msg.Decode(&pp))
	require.Equal(t, enc, pp.AccessList())
}

// A round change keeps the execution of the locked block only.
func TestCancelSpeculativeExecutionExcept(t *testing.T) {
	b, _ := newTestBackend(t, &fakeChain{cfg: amberConfig()})
	cancelled := false
	b.specHash, b.specCancel = common.Hash{1}, func() { cancelled = true }
	b.cancelSpeculativeExecutionExcept(common.Hash{1})
	require.False(t, cancelled)
	b.cancelSpeculativeExecutionExcept(common.Hash{2})
	require.True(t, cancelled)
}

// verifyExecution returns the BAL of the execution and checks the Amber limits.
func TestVerifyExecution(t *testing.T) {
	statedb, err := state.New(common.Hash{}, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
	require.NoError(t, err)
	statedb.StartBAL(0)
	statedb.GetState(common.HexToAddress("0x01"), common.HexToHash("0x11"))
	statedb.AddBalance(common.HexToAddress("0x02"), big.NewInt(5))
	statedb.AddBalance(common.HexToAddress("0x03"), big.NewInt(7))
	statedb.IntermediateRoot(true)
	block := newEmptyBlock(10, common.Hash{1})
	res := &blockchain.SpeculativeResult{State: statedb, ProcessStats: blockchain.ProcessStats{ComputationCost: 1000}}

	cfg := amberConfig()
	cfg.AmberBlockComputationCostLimit = 1000
	enc, local, err := verifyExecution(cfg, nil, block, res)
	require.NoError(t, err)
	require.False(t, local)
	want, err := statedb.BAL().Encode()
	require.NoError(t, err)
	require.Equal(t, want, enc)

	cfg.AmberBlockComputationCostLimit = 999
	_, local, err = verifyExecution(cfg, nil, block, res)
	require.ErrorIs(t, err, blockchain.ErrBlockComputationCostLimit)
	require.False(t, local, "the proposal is invalid")

	cfg.AmberBlockComputationCostLimit = 0
	cfg.AmberBlockAccessListEntryLimit = statedb.BAL().WriteEntryCount() - 1
	_, local, err = verifyExecution(cfg, nil, block, res)
	require.ErrorIs(t, err, blockchain.ErrBlockAccessListEntryLimit)
	require.False(t, local)
}

// specChain is a fakeChain that serves the state and the tx lookup of a
// speculative execution.
type specChain struct {
	*fakeChain
}

func (c *specChain) States() *state.Manager {
	db := database.NewMemoryDBManager()
	m, err := state.NewManager(state.NewDatabase(db), db, state.ManagerConfig{})
	if err != nil {
		panic(err)
	}
	return m
}

func (c *specChain) TxLookup() func(common.Hash) *types.Transaction { return nil }

// fakeParallel returns a given outcome for the parallel execution, and keeps
// the outcome the machine gets.
type fakeParallel struct {
	res      *blockchain.SpeculativeResult
	err      error
	calls    int
	provided map[common.Hash]*types.BlockAccessList
}

// AccessListHint returns the list itself.
func (p *fakeParallel) AccessListHint(_ *types.Block, list *types.BlockAccessList) (*types.BlockAccessList, error) {
	return list, nil
}

func (p *fakeParallel) ExecuteWithAccessList(context.Context, *types.Block, *types.Header, *types.BlockAccessList) (*blockchain.SpeculativeResult, error) {
	p.calls++
	return p.res, p.err
}

func (p *fakeParallel) ProvideAccessList(hash common.Hash, list *types.BlockAccessList) {
	if p.provided == nil {
		p.provided = make(map[common.Hash]*types.BlockAccessList)
	}
	p.provided[hash] = list
}

// parallelResult is a valid speculative result whose execution recorded list.
func parallelResult(t *testing.T, list *types.BlockAccessList, cost uint64) *blockchain.SpeculativeResult {
	sdb, err := state.New(common.Hash{}, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
	require.NoError(t, err)
	sdb.StartBAL(0)
	sdb.SetMergedBAL(list)
	return &blockchain.SpeculativeResult{State: sdb, ProcessStats: blockchain.ProcessStats{ComputationCost: cost}}
}

// runSpeculative executes block with list and returns the outcome posted to
// the machine.
func runSpeculative(t *testing.T, cfg *params.ChainConfig, block *types.Block, list *types.BlockAccessList, parallel *fakeParallel, inOrder func(*mocks.MockExecutor)) execResultEvent {
	return runSpeculativeOn(t, newSpecBackend(t, cfg, block, parallel), block, list, inOrder)
}

// newSpecBackend returns a backend that can execute block speculatively.
func newSpecBackend(t *testing.T, cfg *params.ChainConfig, block *types.Block, parallel *fakeParallel) *backend {
	parent := &types.Header{Number: block.Number(), Time: block.Time()}
	parent.Number.Sub(parent.Number, common.Big1)
	chain := &specChain{&fakeChain{cfg: cfg, current: newEmptyBlock(0, common.Hash{}), headers: map[common.Hash]*types.Header{block.ParentHash(): parent}}}
	b, _ := newTestBackend(t, chain)
	b.specCache = blockchain.NewSpeculativeResultCache()
	b.parallel = parallel
	return b
}

// runSpeculativeOn executes block with list on b and returns the outcome
// posted to the machine.
func runSpeculativeOn(t *testing.T, b *backend, block *types.Block, list *types.BlockAccessList, inOrder func(*mocks.MockExecutor)) execResultEvent {
	ctrl := gomock.NewController(t)
	// The in-order executor fails the test on any call it does not expect.
	executor, clone := mocks.NewMockExecutor(ctrl), mocks.NewMockExecutor(ctrl)
	executor.EXPECT().Clone().Return(clone)
	if inOrder != nil {
		inOrder(clone)
	}
	b.executor = executor

	sub := b.eventMux.Subscribe(execResultEvent{})
	defer sub.Unsubscribe()
	b.startSpeculativeExecution(block, list)
	b.specWg.Wait()
	select {
	case ev := <-sub.Chan():
		return ev.Data.(execResultEvent)
	case <-time.After(2 * time.Second):
		t.Fatal("no execution result")
		return execResultEvent{}
	}
}

// From Amber a proposal runs in parallel with the BAL of its PRE-PREPARE. Its
// result is taken only if valid; otherwise the proposal runs in order, which
// alone rejects it.
func TestSpeculativeExecutionWithAccessList(t *testing.T) {
	block, enc := amberBlock(t, 10)
	list, err := types.DecodeBAL(enc)
	require.NoError(t, err)
	inOrderFails := func(e *mocks.MockExecutor) {
		e.EXPECT().ResetWithState(gomock.Any(), gomock.Any()).Return(nil)
		e.EXPECT().ProcessBlock(gomock.Any(), gomock.Any()).Return(nil, errors.New("invalid tx"))
	}

	t.Run("valid parallel result", func(t *testing.T) {
		parallel := &fakeParallel{res: parallelResult(t, list, 1)}
		ev := runSpeculative(t, amberConfig(), block, list, parallel, nil)
		require.Equal(t, 1, parallel.calls)
		require.NoError(t, ev.Err)
		require.Equal(t, enc, ev.AccessList)
	})

	t.Run("parallel failure runs in order", func(t *testing.T) {
		parallel := &fakeParallel{err: blockchain.ErrAccessListMismatch}
		ev := runSpeculative(t, amberConfig(), block, list, parallel, inOrderFails)
		require.Equal(t, 1, parallel.calls)
		require.EqualError(t, ev.Err, "invalid tx")
		require.False(t, ev.Local)
	})

	t.Run("invalid parallel result runs in order", func(t *testing.T) {
		cfg := amberConfig()
		cfg.AmberBlockComputationCostLimit = 10
		parallel := &fakeParallel{res: parallelResult(t, list, 11)}
		ev := runSpeculative(t, cfg, block, list, parallel, inOrderFails)
		require.Equal(t, 1, parallel.calls)
		require.EqualError(t, ev.Err, "invalid tx")
	})

	t.Run("in-order result over a limit", func(t *testing.T) {
		cfg := amberConfig()
		cfg.AmberBlockComputationCostLimit = 10
		parallel := &fakeParallel{err: errors.New("missing trie node")}
		ev := runSpeculative(t, cfg, block, list, parallel, func(e *mocks.MockExecutor) {
			e.EXPECT().ResetWithState(gomock.Any(), gomock.Any()).Return(nil)
			e.EXPECT().ProcessBlock(gomock.Any(), gomock.Any()).Return(&consensus.ExecutionResult{State: parallelResult(t, list, 11).State, ComputationCost: 11}, nil)
		})
		require.ErrorIs(t, ev.Err, blockchain.ErrBlockComputationCostLimit)
		require.False(t, ev.Local)
	})

	t.Run("local failure in order is not a rejection", func(t *testing.T) {
		parallel := &fakeParallel{err: errors.New("missing trie node")}
		ev := runSpeculative(t, amberConfig(), block, list, parallel, func(e *mocks.MockExecutor) {
			e.EXPECT().ResetWithState(gomock.Any(), gomock.Any()).Return(errors.New("closed"))
		})
		require.Error(t, ev.Err)
		require.True(t, ev.Local)
	})

	t.Run("no list runs in order", func(t *testing.T) {
		parallel := &fakeParallel{res: parallelResult(t, list, 1)}
		ev := runSpeculative(t, amberConfig(), block, nil, parallel, inOrderFails)
		require.Zero(t, parallel.calls)
		require.Error(t, ev.Err)
	})
}

// A check of an in-order result that fails for a reason of this node leaves
// no usable result, so the block is executed again when it is proposed again.
func TestSpeculativeExecutionRetriesAfterLocalFailure(t *testing.T) {
	block, enc := amberBlock(t, 10)
	list, err := types.DecodeBAL(enc)
	require.NoError(t, err)
	parallel := &fakeParallel{}
	b := newSpecBackend(t, amberConfig(), block, parallel)
	inOrder := func(sdb *state.StateDB) func(*mocks.MockExecutor) {
		return func(e *mocks.MockExecutor) {
			e.EXPECT().ResetWithState(gomock.Any(), gomock.Any()).Return(nil)
			e.EXPECT().ProcessBlock(gomock.Any(), gomock.Any()).Return(&consensus.ExecutionResult{State: sdb}, nil)
		}
	}

	// Without a recorded BAL the result cannot be checked.
	unrecorded, err := state.New(common.Hash{}, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
	require.NoError(t, err)
	ev := runSpeculativeOn(t, b, block, nil, inOrder(unrecorded))
	require.True(t, ev.Local)
	require.False(t, b.specCache.HasUsable(block.Hash()))
	require.Nil(t, b.specCache.TryGet(block.Hash(), 0))

	ev = runSpeculativeOn(t, b, block, nil, inOrder(parallelResult(t, list, 1).State))
	require.NoError(t, ev.Err)
	require.Equal(t, enc, ev.AccessList)
	require.True(t, b.specCache.HasUsable(block.Hash()))
}

// An accepted PRE-PREPARE gives its checked BAL to the chain for InsertChain.
func TestPreprepareProvidesAccessList(t *testing.T) {
	proposal, enc := amberBlock(t, 10)
	parent := newEmptyBlock(9, common.Hash{})
	header := proposal.Header()
	header.ParentHash = parent.Hash()
	block := types.NewBlock(header, nil, nil)
	chain := &fakeChain{cfg: amberConfig(), current: parent, headers: map[common.Hash]*types.Header{parent.Hash(): parent.Header()}}
	b, key := newTestBackend(t, chain)
	parallel := &fakeParallel{}
	b.parallel = parallel
	self := crypto.PubkeyToAddress(key.PublicKey)
	proposerKey, err := crypto.GenerateKey()
	require.NoError(t, err)
	proposer := crypto.PubkeyToAddress(proposerKey.PublicKey)

	m := newTestMachine(b, 10, 0, nil, []common.Address{self, proposer})
	defer m.stopTimer()
	m.state = stateAcceptRequest
	m.proposer = proposer
	pp := &bft.Preprepare{View: &bft.View{Sequence: big.NewInt(10), Round: big.NewInt(0)}, Proposal: block, Parts: amberParts(enc)}
	require.NoError(t, m.handlePreprepare(&wireMessage{Code: bft.MsgPreprepare, Msg: mustEncode(t, pp)}, proposer))
	got, err := parallel.provided[block.Hash()].Encode()
	require.NoError(t, err)
	require.Equal(t, enc, got)
}

// fragmentEnv is a validator at (10, 0) whose proposer sends block in
// fragments.
type fragmentEnv struct {
	m        *machine
	self     common.Address
	proposer common.Address
	block    *types.Block
	hint     []byte
}

func newFragmentEnv(t *testing.T) *fragmentEnv {
	proposal, hint := amberBlock(t, 10)
	parent := newEmptyBlock(9, common.Hash{})
	header := proposal.Header()
	header.ParentHash = parent.Hash()
	var txs types.Transactions
	txKey, err := crypto.GenerateKey()
	require.NoError(t, err)
	signer := types.LatestSignerForChainID(big.NewInt(1))
	for i := range 5 {
		tx, err := types.SignTx(types.NewTransaction(uint64(i), common.HexToAddress("0x0a"), common.Big1, 21000, common.Big1, nil), signer, txKey)
		require.NoError(t, err)
		txs = append(txs, tx)
	}
	block := types.NewBlock(header, txs, nil)

	chain := &fakeChain{cfg: amberConfig(), current: parent, headers: map[common.Hash]*types.Header{parent.Hash(): parent.Header()}}
	b, key := newTestBackend(t, chain)
	b.parallel = &fakeParallel{}
	self := crypto.PubkeyToAddress(key.PublicKey)
	proposerKey, err := crypto.GenerateKey()
	require.NoError(t, err)
	proposer := crypto.PubkeyToAddress(proposerKey.PublicKey)
	mValset := valset_mock.NewMockValsetModule(gomock.NewController(t))
	mValset.EXPECT().GetProposer(gomock.Any(), gomock.Any()).Return(proposer, nil).AnyTimes()
	mValset.EXPECT().GetCommittee(gomock.Any(), gomock.Any()).Return([]common.Address{self, proposer}, nil).AnyTimes()
	b.valsetModule = mValset

	m := newTestMachine(b, 10, 0, nil, []common.Address{self, proposer})
	t.Cleanup(m.stopTimer)
	m.state = stateAcceptRequest
	m.proposer = proposer
	return &fragmentEnv{m: m, self: self, proposer: proposer, block: block, hint: hint}
}

// fragment returns the part of a fragment of the txs [start, end) of the block.
func (e *fragmentEnv) fragment(t *testing.T, start, end int) bft.Part {
	empty, err := (&types.BlockAccessList{}).Encode()
	require.NoError(t, err)
	data, err := rlp.EncodeToBytes(&bft.Fragment{Start: uint64(start), Txs: e.block.Transactions()[start:end], Hint: empty})
	require.NoError(t, err)
	return bft.Part{Kind: bft.PartFragment, Data: data}
}

func (e *fragmentEnv) fragmentMsg(t *testing.T, seq int64, part bft.Part) *wireMessage {
	pp := &bft.Preprepare{View: &bft.View{Sequence: big.NewInt(seq), Round: big.NewInt(0)}, Proposal: fragmentStub(uint64(seq), e.block.ParentHash()), Parts: []bft.Part{part}}
	return &wireMessage{Code: bft.MsgPreprepare, Msg: mustEncode(t, pp)}
}

func (e *fragmentEnv) finalMsg(t *testing.T, txCount int, parts ...bft.Part) *wireMessage {
	hashes := make([]common.Hash, len(parts))
	for i, p := range parts {
		hashes[i] = crypto.Keccak256Hash(p.Data)
	}
	final, err := rlp.EncodeToBytes(&bft.Final{TxCount: uint64(txCount), Fragments: hashes})
	require.NoError(t, err)
	pp := &bft.Preprepare{
		View:     &bft.View{Sequence: big.NewInt(10), Round: big.NewInt(0)},
		Proposal: types.NewBlockWithHeader(e.block.Header()),
		Parts:    bft.WithAccessListHash(bft.WithAccessList([]bft.Part{{Kind: bft.PartFinal, Data: final}}, e.hint), crypto.Keccak256Hash(e.hint)),
	}
	return &wireMessage{Code: bft.MsgPreprepare, Msg: mustEncode(t, pp)}
}

// A fragment is kept and changes no state; one of another sender, or of a
// sequence too far, is refused.
func TestFragmentChangesNoState(t *testing.T) {
	e := newFragmentEnv(t)
	msgs, stop := captureMessages(e.m.b)
	defer stop()

	part := e.fragment(t, 0, 2)
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, part), e.proposer))
	require.Equal(t, stateAcceptRequest, e.m.state)
	require.Nil(t, e.m.preprepare)
	require.Len(t, e.m.fragments[fragmentKey{10, 0}].byHash, 1)
	expectNoMessage(t, msgs)

	// The next sequence, before this node gets there.
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 11, part), e.proposer))
	require.Len(t, e.m.fragments[fragmentKey{11, 0}].byHash, 1)

	require.ErrorIs(t, e.m.handlePreprepare(e.fragmentMsg(t, 12, part), e.proposer), errFragmentView)
	require.ErrorIs(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, part), e.self), errFragmentNotFromProposer)

	// Fragments of the past sequences go with a new sequence.
	e.m.sequence = big.NewInt(11)
	e.m.clearFragments()
	require.NotContains(t, e.m.fragments, fragmentKey{10, 0})
	require.Contains(t, e.m.fragments, fragmentKey{11, 0})
}

// The final message is accepted as the PRE-PREPARE of the block assembled from
// its fragments.
func TestFinalAssemblesProposal(t *testing.T) {
	e := newFragmentEnv(t)
	first, second := e.fragment(t, 0, 2), e.fragment(t, 2, 5)
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, second), e.proposer))
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, first), e.proposer))

	require.NoError(t, e.m.handlePreprepare(e.finalMsg(t, 5, first, second), e.proposer))
	require.Equal(t, statePreprepared, e.m.state)
	require.Equal(t, e.block.Hash(), e.m.preprepare.Proposal.Hash())
	require.Len(t, e.m.preprepare.Proposal.(*types.Block).Transactions(), 5)
	require.Equal(t, e.hint, e.m.preprepare.AccessList())
}

// A final message waits for a missing fragment, and is handled again when it
// comes.
func TestFinalWaitsForMissingFragment(t *testing.T) {
	e := newFragmentEnv(t)
	first, second := e.fragment(t, 0, 2), e.fragment(t, 2, 5)
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, first), e.proposer))

	final := e.finalMsg(t, 5, first, second)
	require.ErrorIs(t, e.m.handlePreprepare(final, e.proposer), errFragmentsMissing)
	require.Equal(t, stateAcceptRequest, e.m.state)
	require.NotNil(t, e.m.fragments[fragmentKey{10, 0}].pending)

	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, second), e.proposer))
	require.Nil(t, e.m.fragments[fragmentKey{10, 0}].pending, "the final message is posted again")
	require.NoError(t, e.m.handlePreprepare(final, e.proposer))
	require.Equal(t, statePreprepared, e.m.state)
}

// Fragments that do not make the txs of the final message are refused.
func TestFinalWithWrongFragments(t *testing.T) {
	e := newFragmentEnv(t)
	first, overlap := e.fragment(t, 0, 2), e.fragment(t, 1, 5)
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, first), e.proposer))
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, overlap), e.proposer))
	require.ErrorIs(t, e.m.handlePreprepare(e.finalMsg(t, 5, first, overlap), e.proposer), errFragmentsInvalid)

	e2 := newFragmentEnv(t)
	all := e2.fragment(t, 0, 5)
	require.NoError(t, e2.m.handlePreprepare(e2.fragmentMsg(t, 10, all), e2.proposer))
	require.ErrorIs(t, e2.m.handlePreprepare(e2.finalMsg(t, 4, all), e2.proposer), errFragmentsInvalid)
	require.Equal(t, stateAcceptRequest, e2.m.state)
}

// The hint entry limit counts the hint of the whole block once, merged from
// the hints of the fragments and of the final message.
func TestFragmentHintsNotCountedTwice(t *testing.T) {
	defer func(limit uint64) { accessListHintEntryLimit = limit }(accessListHintEntryLimit)
	e := newFragmentEnv(t)
	hint, err := types.DecodeBAL(e.hint)
	require.NoError(t, err)
	part := e.fragment(t, 0, 5)
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, part), e.proposer))

	accessListHintEntryLimit = hint.EntryCount()
	require.NotErrorIs(t, e.m.handlePreprepare(e.finalMsg(t, 5, part), e.proposer), errAccessListHintEntryLimit)

	e = newFragmentEnv(t)
	part = e.fragment(t, 0, 5)
	require.NoError(t, e.m.handlePreprepare(e.fragmentMsg(t, 10, part), e.proposer))
	accessListHintEntryLimit = hint.EntryCount() - 1
	require.ErrorIs(t, e.m.handlePreprepare(e.finalMsg(t, 5, part), e.proposer), errAccessListHintEntryLimit)
	require.Equal(t, stateAcceptRequest, e.m.state)
}

// A proposer sends its proposal as a final message only if it sent all its
// fragments in the current view.
func TestFinalPartsNeedSentFragments(t *testing.T) {
	e := newFragmentEnv(t)
	e.m.proposer = e.self
	first, second := e.fragment(t, 0, 2), e.fragment(t, 2, 5)
	request := &bft.Request{Proposal: e.block, AccessList: e.hint, AccessListHash: crypto.Keccak256Hash(e.hint), Fragments: []bft.Part{first, second}, FinalHint: e.hint}
	require.Nil(t, e.m.finalParts(request))

	e.m.sendFragment(fragmentEvent{Number: 10, Parent: e.block.ParentHash(), Part: first})
	require.Nil(t, e.m.finalParts(request), "the second fragment is not sent")
	e.m.sendFragment(fragmentEvent{Number: 10, Parent: e.block.ParentHash(), Part: second})
	parts := e.m.finalParts(request)
	require.NotNil(t, parts)
	pp := &bft.Preprepare{Parts: parts}
	require.Equal(t, e.hint, pp.AccessList())
	var final bft.Final
	require.NoError(t, rlp.DecodeBytes(pp.Part(bft.PartFinal), &final))
	require.Equal(t, uint64(5), final.TxCount)
	require.Equal(t, []common.Hash{crypto.Keccak256Hash(first.Data), crypto.Keccak256Hash(second.Data)}, final.Fragments)

	// A fragment of another sequence is not sent.
	e.m.sendFragment(fragmentEvent{Number: 11, Parent: e.block.ParentHash(), Part: first})
	require.Len(t, e.m.sentFragments, 2)
}
