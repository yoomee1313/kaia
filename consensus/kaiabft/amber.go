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
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/bft"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/rcrowley/go-metrics"
)

// From the Amber hardfork the proposer sends the txs of a proposal ahead in
// fragments, each with a hint of the block access list (BAL) of its steps, and
// the PRE-PREPARE carries the hash of the whole BAL, reads included. A
// validator sends its COMMIT only after it executed the proposal and found it
// valid: the state, the receipts and the BAL hash of the writes match the
// header, and the block is within the Amber limits. The BAL of its own
// execution, reads included, must also have the hash of the PRE-PREPARE, which
// the proposer signs. PREPARE is sent as before and execution starts on the
// PRE-PREPARE, so execution overlaps the PREPARE round.

var (
	errMissingAccessListHash  = errors.New("proposal without a block access list hash")
	errUnexpectedAccessList   = errors.New("block access list before the Amber hardfork")
	errAccessListHashMismatch = errors.New("block access list hash mismatch")
	errRejectedProposal       = errors.New("proposal found invalid by execution")

	// invalidProposalCounter counts the proposals this node refused for their
	// sequence after executing them, which consensus no longer records as
	// bad blocks.
	invalidProposalCounter = metrics.NewRegisteredCounter("consensus/kaiabft/proposal/invalid", nil)
	// accessListHashMismatchCounter counts valid proposals whose block access
	// list hash differs from the one of this node's execution, which this node
	// does not commit in their round.
	accessListHashMismatchCounter = metrics.NewRegisteredCounter("consensus/kaiabft/proposal/accesslist/mismatch", nil)

	// accessListHintEntryLimit is the consensus limit of the accounts plus
	// the storage slots, read or written, of the block access list hint of a
	// proposal. A proposal over it is not voted for in its round.
	accessListHintEntryLimit    = uint64(params.DefaultAmberAccessListHintEntryLimit)
	errAccessListHintEntryLimit = errors.New("block access list hint entry limit exceeded")
)

// execResultEvent is the outcome of the speculative execution of an Amber
// proposal, posted to the machine.
type execResultEvent struct {
	Number     uint64
	Hash       common.Hash
	AccessList []byte      // RLP of the hint of the BAL of this node's execution, if valid
	ListHash   common.Hash // hash of the RLP of that BAL, reads included
	Err        error       // why the proposal is invalid, or why execution failed
	Local      bool        // Err is a failure of this node, not of the proposal
}

// verifiedProposal is a proposal this node verified by executing it, or built:
// the hint it proposes the block with, and the hash of its BAL.
type verifiedProposal struct {
	hint     []byte
	listHash common.Hash
}

func (b *backend) isAmberAt(num uint64) bool {
	return b.chain.Config().IsAmberForkEnabled(new(big.Int).SetUint64(num))
}

// checkProposalAccessList checks the block access list hint of a proposal,
// merged from its fragments, and the hash of its whole BAL in the PRE-PREPARE,
// without executing the proposal: the hash present from Amber and no parts
// before, the hint well formed, within the consensus entry limit of a hint,
// and within the size limit together with the txs of the block. Neither is
// checked against the header here: the hint leaves out what validators
// predict from the txs (see blockchain.AccessListHint), and each validator
// checks the BAL of its own execution against the header and the hash after
// executing the block. A failure is not a property of the block, so the
// proposal is not voted for in its round only. It returns the hint, nil
// before Amber.
//
// hintBytes are the bytes of the hints of the fragments, which the size limit
// counts.
func checkProposalAccessList(config *params.ChainConfig, pp *bft.Preprepare, hintEnc []byte, hintBytes int) (*types.BlockAccessList, error) {
	number := pp.Proposal.Number()
	if !config.IsAmberForkEnabled(number) {
		if len(pp.Parts) != 0 || hintEnc != nil {
			return nil, errUnexpectedAccessList
		}
		return nil, nil
	}
	if _, ok := pp.AccessListHash(); !ok {
		return nil, errMissingAccessListHash
	}
	hint, err := types.DecodeBAL(hintEnc)
	if err != nil {
		return nil, fmt.Errorf("block access list: %w", err)
	}
	if entries := hint.EntryCount(); entries > accessListHintEntryLimit {
		return nil, fmt.Errorf("%w: %d > %d", errAccessListHintEntryLimit, entries, accessListHintEntryLimit)
	}
	block, ok := pp.Proposal.(*types.Block)
	if !ok {
		return nil, errors.New("kaiabft: invalid proposal type")
	}
	if err := blockchain.CheckProposalSize(config, number, blockchain.TxsSize(block.Transactions()), uint64(hintBytes)); err != nil {
		return nil, err
	}
	return hint, nil
}

// verifyExecution checks the speculative result of an Amber proposal against
// the header and the limits of the block, which the state processors and the
// block validator also check, and returns the RLP of the BAL of the execution.
// The size limit counts the hint the proposal carries, which
// checkProposalAccessList checks on receipt. local reports that the check
// failed for a reason of this node, a state access failure, which says nothing
// about the proposal.
func verifyExecution(config *params.ChainConfig, validator blockchain.Validator, block *types.Block, res *blockchain.SpeculativeResult) (accessList []byte, local bool, err error) {
	if err := res.State.Error(); err != nil {
		return nil, true, err
	}
	if validator != nil {
		if err := validator.ValidateStateWithCache(block, res); err != nil {
			if dbErr := res.State.Error(); dbErr != nil {
				return nil, true, fmt.Errorf("%w (state access failed: %v)", err, dbErr)
			}
			return nil, false, err
		}
	}
	if err := blockchain.CheckBlockComputationCost(config, block.Number(), res.ProcessStats.ComputationCost); err != nil {
		return nil, false, err
	}
	enc, err := encodeAccessList(res.State)
	if err != nil {
		return nil, true, err
	}
	list, err := types.DecodeBAL(enc)
	if err != nil {
		return nil, true, err
	}
	if err := blockchain.CheckBlockAccessListEntries(config, block.Number(), list.WriteEntryCount()); err != nil {
		return nil, false, err
	}
	return enc, false, nil
}

// encodeAccessList returns the RLP of the BAL recorded in statedb, reads
// included. The list is complete after IntermediateRoot of the block.
func encodeAccessList(statedb *state.StateDB) ([]byte, error) {
	list := statedb.BAL()
	if list == nil {
		return nil, errors.New("block access list not recorded")
	}
	return list.Encode()
}

// ---------------------------------------------------------------------------
// Machine side
// ---------------------------------------------------------------------------

// isInvalidProposal reports whether this node found the proposal invalid by
// executing it in this sequence, or found the block invalid on import, which
// records a bad block. Such a proposal is never committed, voted for or kept
// locked. A proposal is refused for its sequence only: consensus records no
// bad block, as the proposal is not committed.
func (m *machine) isInvalidProposal(hash common.Hash) bool {
	if _, ok := m.invalid[hash]; ok {
		return true
	}
	return m.b.hasBadProposal(hash)
}

// markInvalid refuses a proposal for this sequence for the given reason.
func (m *machine) markInvalid(hash common.Hash, err error) {
	if _, ok := m.invalid[hash]; !ok {
		invalidProposalCounter.Inc(1)
	}
	m.invalid[hash] = err
}

// trySendCommit sends the COMMIT of the accepted proposal. From Amber it waits
// until this node verified the proposal by executing it; handleExecResult
// sends it then. The hash of the whole BAL in the PRE-PREPARE must be the one
// of this node's execution: the BAL, reads included, is a function of the
// block, so a different hash is the proposer's signed fault. The block is
// valid, so it is not refused, but this round does not commit it and starts
// the next one; the failed round counts in the proposer's PFS (see
// kaiax/vrank).
func (m *machine) trySendCommit() {
	if m.preprepare == nil || !m.b.isAmberAt(m.sequence.Uint64()) {
		m.sendCommit()
		return
	}
	v, ok := m.verified[m.preprepare.Proposal.Hash()]
	if !ok {
		m.commitPending = true
		return
	}
	m.commitPending = false
	if !m.accessListHashMatches(v.listHash) {
		m.refuseAccessListHash()
		return
	}
	m.sendCommit()
}

// accessListHashMatches reports whether the PRE-PREPARE carries hash as the
// hash of the whole BAL of its proposal.
func (m *machine) accessListHashMatches(hash common.Hash) bool {
	got, ok := m.preprepare.AccessListHash()
	return ok && got == hash
}

// refuseAccessListHash starts the next round for a proposal whose BAL hash
// differs from the one of this node's execution.
func (m *machine) refuseAccessListHash() {
	accessListHashMismatchCounter.Inc(1)
	logger.Warn("Block access list hash of the proposal differs from the execution", "number", m.sequence, "hash", m.preprepare.Proposal.Hash())
	m.sendNextRoundChange("execution: block access list hash mismatch")
}

// handleExecResult takes the outcome of the speculative execution of an Amber
// proposal.
func (m *machine) handleExecResult(ev execResultEvent) {
	if m.sequence == nil || ev.Number != m.sequence.Uint64() {
		return
	}
	if ev.Local {
		// This node cannot tell; it does not vote, and catches up by sync if
		// the others commit.
		logger.Warn("Failed to verify the proposal by execution", "number", ev.Number, "hash", ev.Hash, "err", ev.Err)
		return
	}
	current := m.preprepare != nil && m.preprepare.Proposal.Hash() == ev.Hash
	if ev.Err != nil {
		logger.Warn("Proposal is invalid by execution", "number", ev.Number, "hash", ev.Hash, "err", ev.Err)
		m.markInvalid(ev.Hash, ev.Err)
		m.reproposal = nil
		if current {
			m.commitPending = false
			m.sendNextRoundChange("execution: invalid proposal")
		}
		return
	}
	m.verified[ev.Hash] = verifiedProposal{hint: ev.AccessList, listHash: ev.ListHash}

	if m.reproposal != nil && ev.Hash == m.reproposal.Hash() && m.isProposer() {
		proposal := m.reproposal
		m.reproposal = nil
		m.sendPreprepare(&bft.Request{Proposal: proposal, AccessList: ev.AccessList, AccessListHash: ev.ListHash})
		return
	}
	if !current {
		return
	}
	if !m.accessListHashMatches(ev.ListHash) {
		m.commitPending = false
		m.refuseAccessListHash()
		return
	}
	if m.commitPending && m.state == statePrepared {
		m.trySendCommit()
	}
}

// reproposeLocked proposes the locked block again in a new round, see
// proposeVerified.
func (m *machine) reproposeLocked() {
	m.proposeVerified(m.preprepare.Proposal)
}

// proposeVerified proposes a block again in a new round: the locked block, or
// from the Permissionless hardfork the value a round-change certificate proves.
// From Amber it carries the BAL of this node's own execution; if this node has
// not executed the block yet, it executes it and proposes it when the result
// comes.
func (m *machine) proposeVerified(proposal bft.Proposal) {
	if !m.b.isAmberAt(m.sequence.Uint64()) {
		m.sendPreprepare(&bft.Request{Proposal: proposal})
		return
	}
	if v, ok := m.verified[proposal.Hash()]; ok {
		m.sendPreprepare(&bft.Request{Proposal: proposal, AccessList: v.hint, AccessListHash: v.listHash})
		return
	}
	m.reproposal = proposal
	m.b.startSpeculativeExecution(proposal, nil)
}

// needsExecution reports whether this node must still execute an Amber
// proposal before it can commit it.
func (m *machine) needsExecution(hash common.Hash) bool {
	if !m.b.isAmberAt(m.sequence.Uint64()) {
		return false
	}
	_, ok := m.verified[hash]
	return !ok && !m.isInvalidProposal(hash)
}

// Fragments of an Amber proposal.
//
// The proposer sends the txs of its block in ProposalFragment messages while
// it executes them, each with the block access list hint of its steps, and
// then the PRE-PREPARE: the header of the block, without the txs, and the
// hash of the whole block access list. The first fragment carries the header
// fields that execution reads and that only the proposer chooses, and the last
// one has Last set. A fragment changes no state of the consensus: a validator
// keeps it, prefetches the keys of its txs and of its hint, and relays it. The
// PRE-PREPARE is handled as before once the block is assembled from the
// fragments, with their hints merged; if one is missing it waits for it, until
// the round times out.

const (
	// A proposer puts fragmentTxs txs in a fragment, or fewer if their size
	// reaches fragmentBytes, so a fragment stays far below the size limit of
	// a p2p message.
	fragmentTxs   = 512
	fragmentBytes = 1 << 20
	// fragmentPrefetchTimeout bounds the prefetch of the keys of a fragment.
	fragmentPrefetchTimeout = 2 * time.Second
)

var (
	errFragmentNotFromProposer = errors.New("fragment not from the proposer of its view")
	errFragmentView            = errors.New("fragment of a view this node does not keep")
	errFragmentConflict        = errors.New("fragment conflicts with one of the same view")
	errFragmentLimit           = errors.New("fragments of a view exceed the proposal size limit")
	errFragmentsMissing        = errors.New("fragments of the proposal are missing")
	errFragmentsInvalid        = errors.New("fragments do not make the proposal")
)

// fragmentEvent carries a fragment a proposer made, for the machine to sign
// and send.
type fragmentEvent struct {
	Number   uint64
	Parent   common.Hash
	Fragment *bft.ProposalFragment
}

type fragmentKey struct{ seq, round uint64 }

// fragmentSet holds the fragments of one view by index, the index of the last
// one once known, and a PRE-PREPARE waiting for some of them.
type fragmentSet struct {
	byIndex map[uint32]*bft.ProposalFragment
	hashes  map[uint32]common.Hash
	last    int // -1 until the fragment with Last comes
	size    uint64
	pending *backlogEvent
}

func newFragmentSet() *fragmentSet {
	return &fragmentSet{byIndex: make(map[uint32]*bft.ProposalFragment), hashes: make(map[uint32]common.Hash), last: -1}
}

// fragmentHash identifies the content of a fragment, whatever its view.
func fragmentHash(f *bft.ProposalFragment) common.Hash {
	c := *f
	c.View = nil
	enc, err := rlp.EncodeToBytes(&c)
	if err != nil {
		return common.Hash{}
	}
	return crypto.Keccak256Hash(enc)
}

// fragmentSize is what a fragment counts in the proposal size limit: its txs
// and its hint.
func fragmentSize(f *bft.ProposalFragment) uint64 {
	return blockchain.TxsSize(f.Txs) + uint64(len(f.BAL))
}

// blockContext returns the context of the first fragment of a block.
func blockContext(header *types.Header) *bft.BlockContext {
	return &bft.BlockContext{Time: new(big.Int).Set(header.Time), RandomReveal: common.CopyBytes(header.RandomReveal)}
}

// ---------------------------------------------------------------------------
// Proposer side
// ---------------------------------------------------------------------------

// fragmentHinter makes the hints of the fragments of a proposal, as
// *blockchain.BlockChain does.
type fragmentHinter interface {
	NewFragmentHinter(header *types.Header) (*blockchain.FragmentHinter, error)
}

// commitHooker is an executor that tells the txs it keeps, as
// *work.DefaultExecutor does.
type commitHooker interface {
	SetCommitHook(hook func(txs []*types.Transaction))
}

// fragmenter cuts the txs a proposer keeps into fragments and posts them.
type fragmenter struct {
	b       *backend
	header  *types.Header
	statedb *state.StateDB
	hinter  *blockchain.FragmentHinter
	applied []*types.Transaction
	start   int    // index of the first tx of the next fragment
	size    uint64 // size of the txs from start
	frags   []*bft.ProposalFragment
}

// newFragmenter returns a fragmenter for an Amber block the node proposes, or
// nil if the chain cannot make the hints of fragments. The proposal is then
// cut into fragments once it is built, see makeFragments.
func (b *backend) newFragmenter(header *types.Header, statedb *state.StateDB) *fragmenter {
	if !b.isAmberAt(header.Number.Uint64()) {
		return nil
	}
	fh, ok := b.parallel.(fragmentHinter)
	if !ok {
		return nil
	}
	hinter, err := fh.NewFragmentHinter(header)
	if err != nil {
		logger.Debug("Proposing without fragments made in execution", "number", header.Number, "err", err)
		return nil
	}
	return &fragmenter{b: b, header: header, statedb: statedb, hinter: hinter}
}

// commit takes the txs the executor kept and sends a fragment once
// fragmentTxs txs or fragmentBytes bytes of txs are kept.
func (f *fragmenter) commit(txs []*types.Transaction) {
	for _, tx := range txs {
		f.applied = append(f.applied, tx)
		f.size += uint64(tx.Size())
		if len(f.applied)-f.start >= fragmentTxs || f.size >= fragmentBytes {
			f.flush()
		}
	}
}

// flush sends the txs kept since the last fragment, if any.
func (f *fragmenter) flush() {
	if len(f.applied) == f.start {
		return
	}
	list := f.statedb.BAL()
	if list == nil {
		return
	}
	hint, err := f.hinter.Next(list, f.applied)
	if err != nil {
		logger.Debug("Failed to make the hint of a fragment", "number", f.header.Number, "err", err)
		return
	}
	hintEnc, err := hint.Encode()
	if err != nil {
		return
	}
	frag := f.fragment(f.applied[f.start:], hintEnc)
	f.start, f.size = len(f.applied), 0
	// Posted before the proposal, so the machine sends the fragments first.
	f.b.eventMux.Post(fragmentEvent{Number: f.header.Number.Uint64(), Parent: f.header.ParentHash, Fragment: frag})
}

func (f *fragmenter) fragment(txs []*types.Transaction, hint []byte) *bft.ProposalFragment {
	frag := &bft.ProposalFragment{Index: uint32(len(f.frags)), Txs: txs, BAL: hint}
	if frag.Index == 0 {
		frag.Context = blockContext(f.header)
	}
	f.frags = append(f.frags, frag)
	return frag
}

// fragments returns every fragment of block: the ones sent while it was
// executed and the last one, with the txs not sent yet and the hint of the
// phases after the others. It returns nil if the fragments sent do not hold
// the first txs of block, and the machine then cuts the block into fragments.
func (f *fragmenter) fragments(block *types.Block) []*bft.ProposalFragment {
	txs := block.Transactions()
	if len(f.applied) != len(txs) {
		return nil
	}
	for i, tx := range txs {
		if f.applied[i].Hash() != tx.Hash() {
			return nil
		}
	}
	list := f.statedb.BAL()
	if list == nil {
		return nil
	}
	tail, err := f.hinter.Final(f.b.chain.Config(), block, list)
	if tail == nil {
		logger.Debug("Failed to make the hint of the last fragment", "number", block.Number(), "err", err)
		return nil
	}
	if err != nil {
		// Validators execute the block in order.
		logger.Debug("Fragment hints do not rebuild the block access list", "number", block.Number(), "err", err)
	}
	tailEnc, err := tail.Encode()
	if err != nil {
		return nil
	}
	last := f.fragment(txs[f.start:], tailEnc)
	last.Last = true
	return f.frags
}

// makeFragments cuts block into fragments as a fragmenter does, with hint,
// the hint of the whole block, in the first one. A proposer uses it for a
// block it did not cut while executing it, such as a locked block it proposes
// again.
func makeFragments(block *types.Block, hint []byte) []*bft.ProposalFragment {
	txs := block.Transactions()
	frags := []*bft.ProposalFragment{{Context: blockContext(block.Header()), BAL: hint}}
	var size uint64
	for i, tx := range txs {
		frag := frags[len(frags)-1]
		frag.Txs = append(frag.Txs, tx)
		size += uint64(tx.Size())
		if (len(frag.Txs) >= fragmentTxs || size >= fragmentBytes) && i < len(txs)-1 {
			frags = append(frags, &bft.ProposalFragment{Index: uint32(len(frags))})
			size = 0
		}
	}
	frags[len(frags)-1].Last = true
	return frags
}

// sendFragment signs and sends a fragment of the proposal of this node for the
// current view, if it was not sent in this view yet. It changes no state of
// the consensus. The node keeps it as if it had received it, for its own
// PRE-PREPARE.
func (m *machine) sendFragment(ev fragmentEvent) {
	if m.sequence == nil || m.sequence.Uint64() != ev.Number || !m.isProposer() || m.waitingForRoundChange {
		return
	}
	view := m.currentView()
	if m.sentFragmentsView == nil || m.sentFragmentsView.Cmp(view) != 0 {
		m.sentFragmentsView, m.sentFragments = view, make(map[uint32]common.Hash)
	}
	hash := fragmentHash(ev.Fragment)
	if sent, ok := m.sentFragments[ev.Fragment.Index]; ok && sent == hash {
		return
	}
	frag := *ev.Fragment
	frag.View = view
	encoded, err := bft.Encode(&frag)
	if err != nil {
		return
	}
	msg := &wireMessage{Hash: ev.Parent, Code: bft.MsgFragment, Msg: encoded}
	payload := m.signPayload(msg)
	if payload == nil {
		return
	}
	if consensusP2PMessageSize(payload) > maxConsensusP2PMessageBytes {
		logger.Error("Consensus message exceeds P2P size limit", "code", msg.Code, "bytes", consensusP2PMessageSize(payload))
		return
	}
	m.sentFragments[frag.Index] = hash
	if err := m.keepFragment(&frag); err != nil {
		logger.Debug("Failed to keep an own fragment", "view", view, "index", frag.Index, "err", err)
	}
	m.b.gossipSubPeer(msg.Hash, payload)
}

// sendFragments sends the fragments of a proposal of this node in the current
// view before its PRE-PREPARE: those not sent in this view yet. Without
// fragments made in execution, it cuts the block into fragments.
func (m *machine) sendFragments(request *bft.Request) {
	block, ok := request.Proposal.(*types.Block)
	if !ok {
		return
	}
	frags := request.Fragments
	if len(frags) == 0 {
		frags = makeFragments(block, request.AccessList)
	}
	for _, frag := range frags {
		m.sendFragment(fragmentEvent{Number: block.NumberU64(), Parent: block.ParentHash(), Fragment: frag})
	}
}

// ---------------------------------------------------------------------------
// Validator side
// ---------------------------------------------------------------------------

// handleFragment keeps a fragment from the proposer of its view, for the
// current or the next sequence, and prefetches its keys. It changes no state
// of the consensus. A PRE-PREPARE waiting for it is handled again.
func (m *machine) handleFragment(msg *wireMessage, src common.Address) error {
	var frag *bft.ProposalFragment
	if err := msg.Decode(&frag); err != nil || frag == nil || frag.View == nil || frag.View.Sequence == nil || frag.View.Round == nil {
		return bft.ErrInvalidMessage
	}
	seq := frag.View.Sequence.Uint64()
	if !m.b.isAmberAt(seq) {
		return bft.ErrInvalidMessage
	}
	if m.sequence == nil || (seq != m.sequence.Uint64() && seq != m.sequence.Uint64()+1) {
		return errFragmentView
	}
	proposer, err := m.b.valsetModule.GetProposer(seq, frag.View.Round.Uint64())
	if err != nil {
		return err
	}
	if proposer != src {
		return errFragmentNotFromProposer
	}
	if err := m.keepFragment(frag); err != nil {
		return err
	}
	if seq > 0 {
		m.b.prefetchFragment(msg.Hash, seq, frag)
	}
	return nil
}

// keepFragment adds a fragment to the set of its view. A fragment of an index
// the set has with other content, a second last fragment, or fragments over the
// proposal size limit are refused: they are the proposer's fault, and the
// PRE-PREPARE fails if it needs them.
func (m *machine) keepFragment(frag *bft.ProposalFragment) error {
	if (frag.Index == 0) != (frag.Context != nil) {
		return bft.ErrInvalidMessage
	}
	key := fragmentKey{frag.View.Sequence.Uint64(), frag.View.Round.Uint64()}
	set := m.fragments[key]
	if set == nil {
		set = newFragmentSet()
		m.fragments[key] = set
	}
	hash := fragmentHash(frag)
	if have, ok := set.hashes[frag.Index]; ok {
		if have == hash {
			return nil
		}
		return errFragmentConflict
	}
	if frag.Last && set.last >= 0 && uint32(set.last) != frag.Index {
		return errFragmentConflict
	}
	if set.last >= 0 && frag.Index > uint32(set.last) {
		return errFragmentConflict
	}
	size := fragmentSize(frag)
	if set.size+size > params.MaxProposalSize {
		return errFragmentLimit
	}
	set.byIndex[frag.Index], set.hashes[frag.Index] = frag, hash
	set.size += size
	if frag.Last {
		set.last = int(frag.Index)
	}
	if pending := set.pending; pending != nil {
		set.pending = nil
		go m.b.eventMux.Post(*pending)
	}
	return nil
}

// assembleProposal returns the block of a PRE-PREPARE with the txs of the
// fragments of its view, the hint of the whole block, which merges their
// hints, and the bytes of those hints, which the size limit counts. It returns
// errFragmentsMissing, keeping the message to be handled again, if some
// fragment has not come yet. The txs must make the transactions root of the
// header, and the first fragment must hold the header's context.
func (m *machine) assembleProposal(pp *bft.Preprepare, msg *wireMessage, src common.Address) (*types.Block, []byte, int, error) {
	block, ok := pp.Proposal.(*types.Block)
	if !ok {
		return nil, nil, 0, errors.New("kaiabft: invalid proposal type")
	}
	if len(block.Transactions()) != 0 {
		return nil, nil, 0, fmt.Errorf("%w: PRE-PREPARE carries txs", errFragmentsInvalid)
	}
	key := fragmentKey{pp.View.Sequence.Uint64(), pp.View.Round.Uint64()}
	set := m.fragments[key]
	if set == nil {
		set = newFragmentSet()
		m.fragments[key] = set
	}
	complete := set.last >= 0
	for i := 0; complete && i <= set.last; i++ {
		_, complete = set.byIndex[uint32(i)]
	}
	if !complete {
		set.pending = &backlogEvent{src: src, msg: msg, Hash: msg.Hash}
		return nil, nil, 0, errFragmentsMissing
	}
	var (
		txs       types.Transactions
		hints     []*types.BlockAccessList
		hintBytes int
	)
	for i := 0; i <= set.last; i++ {
		frag := set.byIndex[uint32(i)]
		txs = append(txs, frag.Txs...)
		if len(frag.BAL) == 0 {
			continue
		}
		hint, err := types.DecodeBAL(frag.BAL)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("%w: hint of fragment %d: %v", errFragmentsInvalid, i, err)
		}
		hints = append(hints, hint)
		hintBytes += len(frag.BAL)
	}
	header := block.Header()
	if ctx := set.byIndex[0].Context; ctx.Time == nil || ctx.Time.Cmp(header.Time) != 0 || !bytes.Equal(ctx.RandomReveal, header.RandomReveal) {
		return nil, nil, 0, fmt.Errorf("%w: context differs from the header", errFragmentsInvalid)
	}
	if root := types.DeriveTransactionsRoot(txs, header.Number); root != header.TxHash {
		return nil, nil, 0, fmt.Errorf("%w: transactions root %x, header %x", errFragmentsInvalid, root, header.TxHash)
	}
	merged, err := types.MergeBAL(hints...).Encode()
	if err != nil {
		return nil, nil, 0, err
	}
	return types.NewBlockWithHeader(header).WithBody(txs), merged, hintBytes, nil
}

// clearFragments drops the fragments of the sequences before the current one.
func (m *machine) clearFragments() {
	for key := range m.fragments {
		if m.sequence == nil || key.seq < m.sequence.Uint64() {
			delete(m.fragments, key)
		}
	}
	m.sentFragmentsView, m.sentFragments = nil, nil
}

// prefetchFragment reads the keys of the txs and of the hint of a fragment
// from the state of the parent of its block, if this node has it.
func (b *backend) prefetchFragment(parentHash common.Hash, number uint64, frag *bft.ProposalFragment) {
	parent := b.chain.GetHeader(parentHash, number-1)
	if parent == nil {
		return
	}
	hint, _ := types.DecodeBAL(frag.BAL)
	signer := types.MakeSigner(b.chain.Config(), new(big.Int).SetUint64(number))
	b.specWg.Add(1)
	go func() {
		defer b.specWg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), fragmentPrefetchTimeout)
		defer cancel()
		if p, ok := b.parallel.(interface {
			PrefetchAccessList(context.Context, *types.Header, *types.BlockAccessList, int)
		}); ok && hint != nil {
			p.PrefetchAccessList(ctx, parent, hint, blockchain.ParallelExecutionWorkers)
		}
		blockchain.PrefetchBlockState(ctx, b.chain, parent, number, frag.Txs, signer)
	}()
}
