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

// From the Amber hardfork a PRE-PREPARE carries a hint of the block access
// list (BAL) of the proposal and the hash of the whole BAL, reads included,
// and a validator sends its COMMIT only after it executed the proposal and
// found it valid: the state, the receipts and the BAL hash of the writes match
// the header, and the block is within the Amber limits. The BAL of its own
// execution, reads included, must also have the hash of the PRE-PREPARE, which
// the proposer signs. PREPARE is sent as before and execution starts on the
// PRE-PREPARE, so execution overlaps the PREPARE round.

var (
	errMissingAccessList      = errors.New("proposal without a block access list")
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

// checkProposalAccessList checks the block access list hint and the hash of
// the whole BAL of a PRE-PREPARE without executing the proposal: present from
// Amber and absent before, well formed, the hint within the consensus entry
// limit of a hint, and within the size limit together with the txs of the
// block. Neither is checked against the header here: the hint leaves out what
// validators predict from the txs (see blockchain.AccessListHint), and each
// validator checks the BAL of its own execution against the header and the
// hash after executing the block. A failure is not a property of the block, so
// the proposal is not voted for in its round only. It returns the hint, nil
// before Amber.
//
// hintBytes are the bytes of the hints the proposal carried, which the size
// limit counts: for a proposal sent in fragments, those of its fragments and
// of its final message, which pp carries merged.
func checkProposalAccessList(config *params.ChainConfig, pp *bft.Preprepare, hintBytes int) (*types.BlockAccessList, error) {
	number := pp.Proposal.Number()
	if !config.IsAmberForkEnabled(number) {
		if len(pp.AccessList()) != 0 || len(pp.Part(bft.PartAccessListHash)) != 0 {
			return nil, errUnexpectedAccessList
		}
		return nil, nil
	}
	if len(pp.AccessList()) == 0 {
		return nil, errMissingAccessList
	}
	if _, ok := pp.AccessListHash(); !ok {
		return nil, errMissingAccessListHash
	}
	hint, err := types.DecodeBAL(pp.AccessList())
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
// While the proposer executes its block it sends the txs it keeps in
// fragments, PRE-PREPAREs with a PartFragment, each with the block access list
// hint of its phases. It then sends the final PRE-PREPARE: the header of the
// block, a PartFinal that names the fragments by hash, the hint of the phases
// after the fragments (the last txs and FinalizeState), and the hash of the
// whole block access list. A fragment changes no state of the consensus: a
// validator keeps it, prefetches the keys of its txs and of its hint, and
// relays it. The final message is a PRE-PREPARE as before once the block is
// assembled from the fragments, with their hints merged; if one is missing it
// waits for it, until the round times out.

const (
	// fragmentTxs is the number of txs a proposer puts in a fragment.
	fragmentTxs = 512
	// maxFragmentBytes bounds the fragments a node keeps for one view.
	maxFragmentBytes = 2 * params.MaxProposalSize
	// fragmentPrefetchTimeout bounds the prefetch of the keys of a fragment.
	fragmentPrefetchTimeout = 2 * time.Second
)

var (
	errFragmentNotFromProposer = errors.New("fragment not from the proposer of its view")
	errFragmentView            = errors.New("fragment of a view this node does not keep")
	errFragmentsMissing        = errors.New("fragments of the proposal are missing")
	errFragmentsInvalid        = errors.New("fragments do not make the txs of the proposal")
)

// fragmentEvent carries a fragment a proposer made, for the machine to sign
// and send.
type fragmentEvent struct {
	Number uint64
	Parent common.Hash
	Part   bft.Part
}

type fragmentKey struct{ seq, round uint64 }

// fragmentSet holds the fragments received for one view, by the hash of their
// part data, and a final message waiting for some of them.
type fragmentSet struct {
	byHash  map[common.Hash]*bft.Fragment
	bytes   int
	pending *backlogEvent
}

// fragmentStub is the Proposal of a fragment message: only the number and the
// parent of the block, which proposalNumberMatchesView and the relay use.
func fragmentStub(number uint64, parent common.Hash) *types.Block {
	return types.NewBlockWithHeader(&types.Header{Number: new(big.Int).SetUint64(number), ParentHash: parent})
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
	start   int // index of the first tx of the next fragment
	parts   []bft.Part
}

// newFragmenter returns a fragmenter for an Amber block the node proposes, or
// nil if the chain or the executor cannot make fragments.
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
		logger.Debug("Proposing without fragments", "number", header.Number, "err", err)
		return nil
	}
	return &fragmenter{b: b, header: header, statedb: statedb, hinter: hinter}
}

// commit takes the txs the executor kept and sends a fragment every
// fragmentTxs txs.
func (f *fragmenter) commit(txs []*types.Transaction) {
	f.applied = append(f.applied, txs...)
	if len(f.applied)-f.start >= fragmentTxs {
		f.flush()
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
	data, err := rlp.EncodeToBytes(&bft.Fragment{Start: uint64(f.start), Txs: f.applied[f.start:], Hint: hintEnc})
	if err != nil {
		return
	}
	part := bft.Part{Kind: bft.PartFragment, Data: data}
	f.parts = append(f.parts, part)
	f.start = len(f.applied)
	// Posted before the proposal, so the machine sends the fragments first.
	f.b.eventMux.Post(fragmentEvent{Number: f.header.Number.Uint64(), Parent: f.header.ParentHash, Part: part})
}

// fragments returns the parts of the fragments sent, after sending the last
// txs, and the hint of the phases after them for the final message, if they
// hold the txs of block in order and their hints rebuild its list; nil
// otherwise, and the proposal is then sent whole.
func (f *fragmenter) fragments(block *types.Block) ([]bft.Part, []byte) {
	f.flush()
	txs := block.Transactions()
	if len(f.parts) == 0 || len(f.applied) != len(txs) {
		return nil, nil
	}
	for i, tx := range txs {
		if f.applied[i].Hash() != tx.Hash() {
			return nil, nil
		}
	}
	list := f.statedb.BAL()
	if list == nil {
		return nil, nil
	}
	tail, err := f.hinter.Final(f.b.chain.Config(), block, list)
	if err != nil {
		logger.Debug("Proposing the block whole", "number", block.Number(), "err", err)
		return nil, nil
	}
	tailEnc, err := tail.Encode()
	if err != nil {
		return nil, nil
	}
	return f.parts, tailEnc
}

// sendFragment signs and sends a fragment of the proposal of this node for the
// current view. It changes no state.
func (m *machine) sendFragment(ev fragmentEvent) {
	if m.sequence == nil || m.sequence.Uint64() != ev.Number || !m.isProposer() || m.waitingForRoundChange {
		return
	}
	view := m.currentView()
	pp := &bft.Preprepare{View: view, Proposal: fragmentStub(ev.Number, ev.Parent), Parts: []bft.Part{ev.Part}}
	encoded, err := bft.Encode(pp)
	if err != nil {
		return
	}
	msg := &wireMessage{Hash: ev.Parent, Code: bft.MsgPreprepare, Msg: encoded}
	payload := m.signPayload(msg)
	if payload == nil {
		return
	}
	if m.sentFragmentsView == nil || m.sentFragmentsView.Cmp(view) != 0 {
		m.sentFragmentsView, m.sentFragments = view, nil
	}
	m.sentFragments = append(m.sentFragments, crypto.Keccak256Hash(ev.Part.Data))
	m.b.gossipSubPeer(msg.Hash, payload)
}

// finalParts returns the parts of the final PRE-PREPARE of a proposal sent in
// fragments in the current view: the Final, the hint of the phases after the
// fragments and the hash of the whole list. It returns nil if the fragments
// were not all sent in this view, and the proposal is then sent whole.
func (m *machine) finalParts(request *bft.Request) []bft.Part {
	if len(request.Fragments) == 0 || request.FinalHint == nil || m.sentFragmentsView == nil || m.sentFragmentsView.Cmp(m.currentView()) != 0 {
		return nil
	}
	hashes := make([]common.Hash, len(request.Fragments))
	for i, part := range request.Fragments {
		hashes[i] = crypto.Keccak256Hash(part.Data)
	}
	sent := make(map[common.Hash]struct{}, len(m.sentFragments))
	for _, h := range m.sentFragments {
		sent[h] = struct{}{}
	}
	for _, h := range hashes {
		if _, ok := sent[h]; !ok {
			return nil
		}
	}
	final, err := rlp.EncodeToBytes(&bft.Final{TxCount: uint64(len(request.Proposal.(*types.Block).Transactions())), Fragments: hashes})
	if err != nil {
		return nil
	}
	parts := bft.WithAccessList([]bft.Part{{Kind: bft.PartFinal, Data: final}}, request.FinalHint)
	return bft.WithAccessListHash(parts, request.AccessListHash)
}

// ---------------------------------------------------------------------------
// Validator side
// ---------------------------------------------------------------------------

// handleFragment keeps a fragment from the proposer of its view, for the
// current or the next sequence, and prefetches its keys. It changes no state
// of the consensus. A final message waiting for it is handled again.
func (m *machine) handleFragment(pp *bft.Preprepare, data []byte, src common.Address) error {
	seq, round := pp.View.Sequence.Uint64(), pp.View.Round.Uint64()
	if m.sequence == nil || (seq != m.sequence.Uint64() && seq != m.sequence.Uint64()+1) {
		return errFragmentView
	}
	proposer, err := m.b.valsetModule.GetProposer(seq, round)
	if err != nil {
		return err
	}
	if proposer != src {
		return errFragmentNotFromProposer
	}
	var frag bft.Fragment
	if err := rlp.DecodeBytes(data, &frag); err != nil {
		return bft.ErrInvalidMessage
	}
	key := fragmentKey{seq, round}
	set := m.fragments[key]
	if set == nil {
		set = &fragmentSet{byHash: make(map[common.Hash]*bft.Fragment)}
		m.fragments[key] = set
	}
	hash := crypto.Keccak256Hash(data)
	if _, ok := set.byHash[hash]; ok {
		return nil
	}
	if set.bytes+len(data) > maxFragmentBytes {
		return errFragmentView
	}
	set.byHash[hash] = &frag
	set.bytes += len(data)

	m.b.prefetchFragment(pp.Proposal.ParentHash(), seq, &frag)

	if pending := set.pending; pending != nil {
		set.pending = nil
		go m.b.eventMux.Post(*pending)
	}
	return nil
}

// assembleProposal returns the proposal of a final PRE-PREPARE with its txs
// from the fragments of its view, the hint of the whole block, which merges the
// hints of the fragments and of the final message, and the bytes of those
// hints, which the size limit counts. It returns errFragmentsMissing, keeping
// the message to be handled again, if some fragment has not come yet.
func (m *machine) assembleProposal(pp *bft.Preprepare, data []byte, msg *wireMessage, src common.Address) (*types.Block, []byte, int, error) {
	var final bft.Final
	if err := rlp.DecodeBytes(data, &final); err != nil {
		return nil, nil, 0, bft.ErrInvalidMessage
	}
	key := fragmentKey{pp.View.Sequence.Uint64(), pp.View.Round.Uint64()}
	set := m.fragments[key]
	var (
		txs          types.Transactions
		hints        []*types.BlockAccessList
		hintBytes    = len(pp.AccessList())
		missing      bool
		header, isOK = pp.Proposal.(*types.Block)
	)
	if !isOK {
		return nil, nil, 0, errors.New("kaiabft: invalid proposal type")
	}
	for _, hash := range final.Fragments {
		var frag *bft.Fragment
		if set != nil {
			frag = set.byHash[hash]
		}
		if frag == nil {
			missing = true
			continue
		}
		if frag.Start != uint64(len(txs)) {
			return nil, nil, 0, fmt.Errorf("%w: fragment starts at %d, not %d", errFragmentsInvalid, frag.Start, len(txs))
		}
		hint, err := types.DecodeBAL(frag.Hint)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("%w: hint: %v", errFragmentsInvalid, err)
		}
		txs = append(txs, frag.Txs...)
		hints = append(hints, hint)
		hintBytes += len(frag.Hint)
	}
	if missing {
		if set == nil {
			set = &fragmentSet{byHash: make(map[common.Hash]*bft.Fragment)}
			m.fragments[key] = set
		}
		set.pending = &backlogEvent{src: src, msg: msg, Hash: msg.Hash}
		return nil, nil, 0, errFragmentsMissing
	}
	if uint64(len(txs)) != final.TxCount {
		return nil, nil, 0, fmt.Errorf("%w: %d txs, the final message says %d", errFragmentsInvalid, len(txs), final.TxCount)
	}
	tail, err := types.DecodeBAL(pp.AccessList())
	if err != nil {
		return nil, nil, 0, fmt.Errorf("%w: final hint: %v", errFragmentsInvalid, err)
	}
	merged, err := types.MergeBAL(append(hints, tail)...).Encode()
	if err != nil {
		return nil, nil, 0, err
	}
	return types.NewBlockWithHeader(header.Header()).WithBody(txs), merged, hintBytes, nil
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
func (b *backend) prefetchFragment(parentHash common.Hash, number uint64, frag *bft.Fragment) {
	if number == 0 {
		return
	}
	parent := b.chain.GetHeader(parentHash, number-1)
	if parent == nil {
		return
	}
	hint, _ := types.DecodeBAL(frag.Hint)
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
