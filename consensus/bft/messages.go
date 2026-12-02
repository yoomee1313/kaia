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

// Package bft hosts wire-level BFT consensus types shared by Istanbul and
// KaiaBFT engines. Any change to these types is a wire-protocol change and must
// be considered against backward compatibility with deployed nodes.
package bft

import (
	"fmt"
	"io"
	"math/big"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
)

// Proposal supports retrieving height and serialized block to be used during BFT consensus.
type Proposal interface {
	// Number retrieves the sequence number of this proposal.
	Number() *big.Int

	// Hash retrieves the hash of this proposal.
	Hash() common.Hash

	EncodeRLP(w io.Writer) error

	DecodeRLP(s *rlp.Stream) error

	String() string

	ParentHash() common.Hash

	Header() *types.Header

	WithSeal(header *types.Header) *types.Block
}

// Request wraps a proposal to be processed by a BFT engine. From the Amber
// hardfork a block producer adds the block access list hint of the proposal,
// the hash of its whole block access list, reads included, and the fragments
// it sends the proposal in, if it made them while executing it.
type Request struct {
	Proposal       Proposal
	AccessList     []byte
	AccessListHash common.Hash
	Fragments      []*ProposalFragment
}

// View includes a round number and a sequence number.
//
// Sequence is the block number we'd like to commit.
// Each round has a number and is composed by 3 steps: preprepare, prepare and commit.
//
// If the given block is not accepted by validators, a round change will occur
// and the validators start a new round with round+1.
type View struct {
	Round    *big.Int
	Sequence *big.Int
}

// EncodeRLP serializes a View into the Kaia RLP format.
func (v *View) EncodeRLP(w io.Writer) error {
	return rlp.Encode(w, []any{v.Round, v.Sequence})
}

// DecodeRLP deserializes a View from a Kaia RLP stream.
func (v *View) DecodeRLP(s *rlp.Stream) error {
	var view struct {
		Round    *big.Int
		Sequence *big.Int
	}
	if err := s.Decode(&view); err != nil {
		return err
	}
	v.Round, v.Sequence = view.Round, view.Sequence
	return nil
}

func (v *View) String() string {
	return fmt.Sprintf("{Round: %d, Sequence: %d}", v.Round.Uint64(), v.Sequence.Uint64())
}

// Cmp compares v and y and returns:
//
//	-1 if v < y
//	 0 if v == y
//	+1 if v > y
func (v *View) Cmp(y *View) int {
	sdiff := v.Sequence.Cmp(y.Sequence)
	if sdiff != 0 {
		return sdiff
	}
	rdiff := v.Round.Cmp(y.Round)
	if rdiff != 0 {
		return rdiff
	}
	return 0
}

// ConsensusMsg is the envelope used by p2p for forwarded consensus messages.
type ConsensusMsg struct {
	PrevHash common.Hash
	Payload  []byte
}

// Preprepare is the message sent by the proposer to propose a new block.
//
// A PRE-PREPARE above round 0 is justified by RoundChangeCertificate, a quorum
// of signed ROUND CHANGE messages for its view stripped of their Evidence. When
// any of them claims a prepared value, PreparedMessages are the PREPARE/COMMIT
// votes proving the highest claim for Proposal. The prepared block is therefore
// sent once, as the Proposal itself, instead of once per ROUND CHANGE.
//
// From the Amber hardfork it carries Parts, typed payloads that new kinds of
// content can be added to without a new message. Its Proposal has no txs: the
// proposer sends them ahead in ProposalFragment messages, and validators
// assemble the block from those. The parts are covered by the signature of the
// message, so the proposer answers for them; they are not part of the block. A
// node ignores the parts of a kind it does not know: kinds that a node needs to
// get the block are enabled by a hardfork. Before Amber there are none and
// they are not encoded, so the message is the same as before.
type Preprepare struct {
	View                   *View
	Proposal               Proposal
	RoundChangeCertificate []*Message
	PreparedMessages       []*Message
	Parts                  []Part
}

// Kinds of the parts of a PRE-PREPARE.
const (
	// PartAccessListHash is the keccak256 of the RLP of the block access list
	// of the proposal, reads included. The header commits the writes only.
	PartAccessListHash uint64 = 1
)

// Part is a typed payload of a PRE-PREPARE.
type Part struct {
	Kind uint64
	Data []byte
}

// ProposalFragment is a part of the txs of a proposal, which the proposer
// sends from the Amber hardfork while it executes them, before PRE-PREPARE.
// The fragments of a proposal have the indexes 0 to the one of the fragment
// with Last, and their txs, in index order, are the txs of the block. The
// first fragment carries Context. BAL is the block access list hint of the
// steps of the fragment: a validator prefetches its keys and merges the hints
// of the fragments to execute the block in parallel.
type ProposalFragment struct {
	View    *View
	Index   uint32
	Last    bool
	Context *BlockContext `rlp:"nil"`
	Txs     types.Transactions
	BAL     []byte
}

// BlockContext holds the header fields that execution reads and that only
// the proposer chooses. The header of the proposal must hold them.
type BlockContext struct {
	Time         *big.Int
	RandomReveal []byte
}

// Part returns the data of the first part of the given kind, nil if none.
func (b *Preprepare) Part(kind uint64) []byte {
	for _, p := range b.Parts {
		if p.Kind == kind {
			return p.Data
		}
	}
	return nil
}

// AccessListHash returns the hash of the whole block access list of the
// proposal, and false if the PRE-PREPARE has none or a malformed one.
func (b *Preprepare) AccessListHash() (common.Hash, bool) {
	data := b.Part(PartAccessListHash)
	if len(data) != common.HashLength {
		return common.Hash{}, false
	}
	return common.BytesToHash(data), true
}

// WithPart returns the parts with the part of the given kind set to data, or
// removed if data is empty.
func WithPart(parts []Part, kind uint64, data []byte) []Part {
	out := make([]Part, 0, len(parts)+1)
	for _, p := range parts {
		if p.Kind != kind {
			out = append(out, p)
		}
	}
	if len(data) != 0 {
		out = append(out, Part{Kind: kind, Data: data})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// WithAccessListHash returns the parts with the hash of the whole block access
// list set to hash, removed if hash is zero.
func WithAccessListHash(parts []Part, hash common.Hash) []Part {
	if hash == (common.Hash{}) {
		return WithPart(parts, PartAccessListHash, nil)
	}
	return WithPart(parts, PartAccessListHash, hash.Bytes())
}

// EncodeRLP serializes a Preprepare into the Kaia RLP format.
func (b *Preprepare) EncodeRLP(w io.Writer) error {
	return rlp.Encode(w, struct {
		View                   *View
		Proposal               Proposal
		RoundChangeCertificate []*Message `rlp:"optional"`
		PreparedMessages       []*Message `rlp:"optional"`
		Parts                  []Part     `rlp:"optional"`
	}{b.View, b.Proposal, b.RoundChangeCertificate, b.PreparedMessages, b.Parts})
}

// DecodeRLP deserializes a Preprepare from a Kaia RLP stream.
// Proposal is decoded as a *types.Block, which is the only concrete Proposal
// implementation exchanged on the wire.
func (b *Preprepare) DecodeRLP(s *rlp.Stream) error {
	var preprepare struct {
		View                   *View
		Proposal               *types.Block
		RoundChangeCertificate []*Message `rlp:"optional"`
		PreparedMessages       []*Message `rlp:"optional"`
		Parts                  []Part     `rlp:"optional"`
	}
	if err := s.Decode(&preprepare); err != nil {
		return err
	}
	b.View, b.Proposal = preprepare.View, preprepare.Proposal
	b.RoundChangeCertificate, b.PreparedMessages = preprepare.RoundChangeCertificate, preprepare.PreparedMessages
	b.Parts = preprepare.Parts
	return nil
}

// PreparedCertificate proves that a proposal reached the prepared state in a
// prior round. Messages are the signed PREPARE/COMMIT envelopes that form the
// quorum; carrying the complete envelopes lets receivers authenticate every
// voter without persisting the certificate in the block header. It travels as
// ROUND CHANGE Evidence and is never signed by the ROUND CHANGE sender.
type PreparedCertificate struct {
	View     *View
	Proposal *types.Block
	Messages []*Message
}

// PreparedClaim is the signed summary of the PreparedCertificate a ROUND
// CHANGE sender holds: the round in which it prepared, the proposal hash, and
// the Keccak-256 hash of the encoded certificate attached as Evidence. Evidence
// stays outside the signature so that a PRE-PREPARE can embed the ROUND CHANGE
// without it; EvidenceHash binds the Evidence to its signer, so a relay cannot
// substitute different Evidence for a signed claim.
type PreparedClaim struct {
	Round        *big.Int
	Digest       common.Hash
	EvidenceHash common.Hash
}

// Prepare is the PREPARE payload.
type Prepare struct {
	View   *View
	Digest common.Hash
}

// Commit is the COMMIT payload. Its committed seal is part of Msg and is
// therefore authenticated by the outer Message signature.
type Commit struct {
	View          *View
	Digest        common.Hash
	CommittedSeal []byte
}

// RoundChange is the ROUND-CHANGE payload. The certificate proving Prepared is
// carried once as the outer Message Evidence.
type RoundChange struct {
	View     *View
	Prepared *PreparedClaim `rlp:"optional,nilList"`
}
