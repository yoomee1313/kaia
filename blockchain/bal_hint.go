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
	"errors"
	"math/big"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
)

// The block access list hint of an Amber proposal.
//
// The fragments of a proposal carry a hint of the block access list, not the
// list: a validator records its own list while executing the block and checks
// its writes against the header, so the hint only says what to prefetch and
// where each phase starts. The hint leaves out what a validator knows from the txs:
// the changes and reads of a tx that runs no EVM code, such as a value
// transfer, are predicted from the tx, the header and the state at the start
// of its phase.
//
// The rule is "leave out what the prediction gets right": the producer drops
// every change of its list that the prediction reproduces, and a validator
// adds the predicted changes the hint does not have, phase by phase, on the
// state the list gives at the start of each phase. By induction on the phases
// the validator rebuilds the list of the producer: before a phase both have the
// same state, so they predict the same, and a change the prediction gets wrong
// is in the hint. The producer checks this by rebuilding the list from its
// hint, and sends the whole list if it does not get it back.

var errNoParentHeader = errors.New("no parent header")

var emptyCodeHashBytes = crypto.Keccak256Hash(nil)

// predictedAccount is the state of an account at the end of a phase as a tx
// that runs no EVM code leaves it: nil fields are not predicted.
type predictedAccount struct {
	balance *big.Int
	nonce   *uint64
}

// hintPredictor predicts the changes of the txs of one block.
type hintPredictor struct {
	config      *params.ChainConfig
	header      *types.Header
	rules       params.Rules
	signer      types.Signer
	number      uint64
	deferredFee bool
	precompiles map[common.Address]struct{}
}

func newHintPredictor(config *params.ChainConfig, header *types.Header) *hintPredictor {
	rules := config.Rules(header.Number)
	p := &hintPredictor{
		config:      config,
		header:      header,
		rules:       rules,
		signer:      types.MakeSigner(config, header.Number),
		number:      header.Number.Uint64(),
		deferredFee: config.Governance != nil && config.Governance.DeferredTxFee(),
		precompiles: make(map[common.Address]struct{}),
	}
	for _, addr := range vm.ActivePrecompiles(rules) {
		p.precompiles[addr] = struct{}{}
	}
	return p
}

// predictable reports whether predict may predict the tx, by its type only.
func predictable(tx *types.Transaction) bool {
	switch tx.Type() {
	case types.TxTypeLegacyTransaction:
		return len(tx.Data()) == 0 && tx.To() != nil
	case types.TxTypeValueTransfer, types.TxTypeValueTransferMemo,
		types.TxTypeFeeDelegatedValueTransfer, types.TxTypeFeeDelegatedValueTransferMemo:
		return true
	}
	return false
}

// recoverSigners recovers in parallel the signers of the txs a prediction
// validates, which the txs cache, so that the phases, which run in order, do
// not recover them one by one.
func (p *hintPredictor) recoverSigners(txs types.Transactions) {
	var (
		wg   sync.WaitGroup
		next atomic.Int64
	)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(txs); i = int(next.Add(1) - 1) {
				tx := txs[i]
				if !predictable(tx) {
					continue
				}
				if tx.IsEthereumTransaction() {
					types.Sender(p.signer, tx)
					continue
				}
				types.SenderPubkey(p.signer, tx)
				if tx.IsFeeDelegatedTransaction() {
					types.SenderFeePayerPubkey(p.signer, tx)
				}
			}
		})
	}
	wg.Wait()
}

// predict returns the changes of a tx on s, the state at the start of its
// phase (see phaseView), and the accounts it reads, or nothing if the tx runs EVM code or its
// effect is not known without running it. It mirrors StateTransition for a
// value transfer: the fee of the gas used, which is the intrinsic gas with the
// signature validation gas and the floor data gas, is paid by the sender or the
// fee payer, the value goes from the sender to the recipient, the sender nonce
// is incremented and the fee is credited to the rewardbase, half of it burnt
// from the Permissionless hardfork.
func (p *hintPredictor) predict(tx *types.Transaction, s predictState) (map[common.Address]*predictedAccount, []common.Address) {
	if !predictable(tx) {
		return nil, nil
	}
	if !p.rules.IsMagma || p.header.BaseFee == nil {
		return nil, nil
	}
	to := tx.To()
	if to == nil {
		return nil, nil
	}
	if _, ok := p.precompiles[*to]; ok {
		return nil, nil
	}
	// A new or empty recipient gets a whole account record or is deleted as
	// touched; a recipient with code runs it.
	if !s.Exist(*to) || s.Empty(*to) || s.GetCodeHash(*to) != emptyCodeHashBytes {
		return nil, nil
	}

	gasFrom, err := tx.ValidateSender(p.signer, s, p.number)
	if err != nil {
		return nil, nil
	}
	from := tx.ValidatedSender()
	feePayer, gasFeePayer := from, uint64(0)
	if tx.IsFeeDelegatedTransaction() {
		if gasFeePayer, err = tx.ValidateFeePayer(p.signer, s, p.number); err != nil {
			return nil, nil
		}
		feePayer = tx.ValidatedFeePayer()
	}
	intrinsic, err := tx.IntrinsicGas(p.number)
	if err != nil {
		return nil, nil
	}
	gas := intrinsic + gasFrom + gasFeePayer
	if p.rules.IsPrague {
		floor, err := FloorDataGas(tx.Type(), tx.Data(), gasFrom+gasFeePayer)
		if err != nil {
			return nil, nil
		}
		gas = max(gas, floor)
	}
	if gas > tx.Gas() {
		return nil, nil
	}
	fee := new(big.Int).Mul(new(big.Int).SetUint64(gas), tx.EffectiveGasPrice(p.header, p.config))

	out := make(map[common.Address]*predictedAccount)
	balance := func(addr common.Address) *big.Int {
		a := out[addr]
		if a == nil {
			a = &predictedAccount{}
			out[addr] = a
		}
		if a.balance == nil {
			a.balance = new(big.Int).Set(s.GetBalance(addr))
		}
		return a.balance
	}
	balance(feePayer).Sub(balance(feePayer), fee)
	balance(from).Sub(balance(from), tx.Value())
	balance(*to).Add(balance(*to), tx.Value())
	reads := []common.Address{from, *to, feePayer}
	if !p.deferredFee {
		credited := fee
		if p.rules.IsPermissionless {
			credited = new(big.Int).Sub(fee, new(big.Int).Div(fee, big.NewInt(2)))
		}
		rewardbase := p.header.Rewardbase
		balance(rewardbase).Add(balance(rewardbase), credited)
		reads = append(reads, rewardbase)
	}
	nonce := s.GetNonce(from) + 1
	out[from].nonce = &nonce
	for _, a := range out {
		if a.balance != nil && a.balance.Sign() < 0 {
			return nil, nil // the tx could not have run
		}
	}
	return out, reads
}

// predictState is the state a prediction reads, at the start of a phase.
type predictState interface {
	types.AccountKeyPicker
	Empty(addr common.Address) bool
	GetCodeHash(addr common.Address) common.Hash
	GetBalance(addr common.Address) *big.Int
	GetNonce(addr common.Address) uint64
}

// hintList is a block access list by account, which rebuildAccessList adds
// predicted changes to.
type hintList struct {
	accounts map[common.Address]*types.AccountChanges
}

// newHintList indexes list by account. With copied set the accounts are
// copies, to be changed; otherwise they are the ones of list, to be read.
func newHintList(list *types.BlockAccessList, copied bool) *hintList {
	h := &hintList{accounts: make(map[common.Address]*types.AccountChanges, len(list.Accounts))}
	for i := range list.Accounts {
		a := &list.Accounts[i]
		if copied {
			a = copyAccountAccess(a)
		}
		h.accounts[a.Address] = a
	}
	return h
}

func (h *hintList) account(addr common.Address) *types.AccountChanges {
	a := h.accounts[addr]
	if a == nil {
		a = &types.AccountChanges{Address: addr}
		h.accounts[addr] = a
	}
	return a
}

// phaseView reads the state at the start of phase k of a block: an account
// as the last of its changes before k in the list leaves it, or as the parent
// state has it if none. It changes neither, so the phases of a block are
// predicted without applying the list to a state.
type phaseView struct {
	base *state.StateDB
	h    *hintList
	k    uint32
}

func (v *phaseView) before(addr common.Address) *state.OverlayAccount {
	a := v.h.accounts[addr]
	if a == nil {
		return nil
	}
	return state.AccountBefore(a, v.k)
}

// record decodes the whole account record of o, nil if it has none or it does
// not decode.
func (v *phaseView) record(o *state.OverlayAccount) account.Account {
	if o == nil || o.Record == nil {
		return nil
	}
	ser := account.NewAccountSerializer()
	if err := rlp.DecodeBytes(o.Record, ser); err != nil {
		return nil
	}
	return ser.GetAccount()
}

func (v *phaseView) Exist(addr common.Address) bool {
	o := v.before(addr)
	switch {
	case o == nil:
		return v.base.Exist(addr)
	case o.Deleted:
		return false
	case o.Record != nil:
		return true
	}
	return v.base.Exist(addr)
}

func (v *phaseView) GetBalance(addr common.Address) *big.Int {
	o := v.before(addr)
	switch {
	case o == nil:
		return v.base.GetBalance(addr)
	case o.Deleted:
		return new(big.Int)
	case o.Balance != nil:
		return o.Balance
	}
	if acc := v.record(o); acc != nil {
		return acc.GetBalance()
	}
	return v.base.GetBalance(addr)
}

func (v *phaseView) GetNonce(addr common.Address) uint64 {
	o := v.before(addr)
	switch {
	case o == nil:
		return v.base.GetNonce(addr)
	case o.Deleted:
		return 0
	case o.Nonce != nil:
		return *o.Nonce
	}
	if acc := v.record(o); acc != nil {
		return acc.GetNonce()
	}
	return v.base.GetNonce(addr)
}

func (v *phaseView) GetCodeHash(addr common.Address) common.Hash {
	o := v.before(addr)
	switch {
	case o == nil:
		return v.base.GetCodeHash(addr)
	case o.Deleted:
		return emptyCodeHashBytes
	case o.HasCode:
		return crypto.Keccak256Hash(o.Code)
	}
	if acc := v.record(o); acc != nil {
		if pa := account.GetProgramAccount(acc); pa != nil {
			return common.BytesToHash(pa.GetCodeHash())
		}
		return emptyCodeHashBytes
	}
	return v.base.GetCodeHash(addr)
}

func (v *phaseView) GetKey(addr common.Address) accountkey.AccountKey {
	o := v.before(addr)
	if o != nil && o.Deleted {
		return accountkey.NewAccountKeyLegacy()
	}
	if acc := v.record(o); acc != nil {
		if ak := account.GetAccountWithKey(acc); ak != nil {
			return ak.GetKey()
		}
		return accountkey.NewAccountKeyLegacy()
	}
	return v.base.GetKey(addr)
}

func (v *phaseView) Empty(addr common.Address) bool {
	return !v.Exist(addr) || (v.GetBalance(addr).Sign() == 0 && v.GetNonce(addr) == 0 && v.GetCodeHash(addr) == emptyCodeHashBytes)
}

func (h *hintList) list() *types.BlockAccessList {
	out := &types.BlockAccessList{Accounts: make([]types.AccountChanges, 0, len(h.accounts))}
	for _, a := range h.accounts {
		out.Accounts = append(out.Accounts, *a)
	}
	slices.SortFunc(out.Accounts, func(x, y types.AccountChanges) int { return bytes.Compare(x.Address[:], y.Address[:]) })
	return out
}

func copyAccountAccess(a *types.AccountChanges) *types.AccountChanges {
	c := *a
	c.StorageChanges = slices.Clone(a.StorageChanges)
	c.StorageReads = slices.Clone(a.StorageReads)
	c.BalanceChanges = slices.Clone(a.BalanceChanges)
	c.NonceChanges = slices.Clone(a.NonceChanges)
	c.CodeChanges = slices.Clone(a.CodeChanges)
	c.AccountRecords = slices.Clone(a.AccountRecords)
	c.Deleted = slices.Clone(a.Deleted)
	c.StorageCleared = slices.Clone(a.StorageCleared)
	return &c
}

func balanceAt(a *types.AccountChanges, k uint32) (int, bool) {
	i := sort.Search(len(a.BalanceChanges), func(i int) bool { return a.BalanceChanges[i].BlockAccessIndex >= k })
	return i, i < len(a.BalanceChanges) && a.BalanceChanges[i].BlockAccessIndex == k
}

func nonceAt(a *types.AccountChanges, k uint32) (int, bool) {
	i := sort.Search(len(a.NonceChanges), func(i int) bool { return a.NonceChanges[i].BlockAccessIndex >= k })
	return i, i < len(a.NonceChanges) && a.NonceChanges[i].BlockAccessIndex == k
}

// isEmptyAccess reports whether an account entry holds nothing, so that it
// only says that the account was read.
func isEmptyAccess(a *types.AccountChanges) bool {
	return !a.Changed() && len(a.StorageReads) == 0
}

// stripAccessList returns the hint of list: list without the changes and the
// reads the prediction gets right. s is the parent state of the block.
func stripAccessList(config *params.ChainConfig, block *types.Block, s *state.StateDB, list *types.BlockAccessList) (*types.BlockAccessList, error) {
	h := newHintList(list, false)
	p := newHintPredictor(config, block.Header())
	v := &phaseView{base: s, h: h}
	type key struct {
		addr  common.Address
		nonce bool
		k     uint32
	}
	strip := make(map[key]struct{})
	predictedReads := make(map[common.Address]struct{})
	for i, tx := range block.Transactions() {
		k := uint32(i + 1)
		v.k = k
		preds, reads := p.predict(tx, v)
		for addr, pa := range preds {
			a := h.accounts[addr]
			if a == nil {
				continue
			}
			if j, ok := balanceAt(a, k); ok && pa.balance != nil && a.BalanceChanges[j].PostBalance.Cmp(pa.balance) == 0 {
				strip[key{addr, false, k}] = struct{}{}
			}
			if j, ok := nonceAt(a, k); ok && pa.nonce != nil && a.NonceChanges[j].NewNonce == *pa.nonce {
				strip[key{addr, true, k}] = struct{}{}
			}
		}
		for _, addr := range reads {
			predictedReads[addr] = struct{}{}
		}
	}

	hint := &types.BlockAccessList{Accounts: make([]types.AccountChanges, 0, len(list.Accounts))}
	for i := range list.Accounts {
		a := list.Accounts[i]
		a.BalanceChanges = slices.DeleteFunc(slices.Clone(a.BalanceChanges), func(c types.BalanceChange) bool {
			_, ok := strip[key{a.Address, false, c.BlockAccessIndex}]
			return ok
		})
		a.NonceChanges = slices.DeleteFunc(slices.Clone(a.NonceChanges), func(c types.NonceChange) bool {
			_, ok := strip[key{a.Address, true, c.BlockAccessIndex}]
			return ok
		})
		if _, read := predictedReads[a.Address]; read && isEmptyAccess(&a) {
			continue
		}
		hint.Accounts = append(hint.Accounts, a)
	}
	return hint, nil
}

// rebuildAccessList returns the list a hint stands for: the hint with the
// changes and the reads the prediction gives where the hint has none. s is the
// parent state of the block.
func rebuildAccessList(config *params.ChainConfig, block *types.Block, s *state.StateDB, hint *types.BlockAccessList) (*types.BlockAccessList, error) {
	h := newHintList(hint, true)
	p := newHintPredictor(config, block.Header())
	p.recoverSigners(block.Transactions())
	v := &phaseView{base: s, h: h}
	for i, tx := range block.Transactions() {
		k := uint32(i + 1)
		v.k = k
		preds, reads := p.predict(tx, v)
		for addr, pa := range preds {
			// The values before the change: a change of phase k is not seen at k.
			var preBalance *big.Int
			var preNonce uint64
			if pa.balance != nil {
				preBalance = v.GetBalance(addr)
			}
			if pa.nonce != nil {
				preNonce = v.GetNonce(addr)
			}
			a := h.account(addr)
			if pa.balance != nil {
				if j, ok := balanceAt(a, k); !ok && pa.balance.Cmp(preBalance) != 0 {
					a.BalanceChanges = slices.Insert(a.BalanceChanges, j, types.BalanceChange{BlockAccessIndex: k, PostBalance: pa.balance})
				}
			}
			if pa.nonce != nil {
				if j, ok := nonceAt(a, k); !ok && *pa.nonce != preNonce {
					a.NonceChanges = slices.Insert(a.NonceChanges, j, types.NonceChange{BlockAccessIndex: k, NewNonce: *pa.nonce})
				}
			}
		}
		for _, addr := range reads {
			h.account(addr)
		}
	}
	return h.list(), nil
}

// AccessListHint returns the block access list hint that an Amber proposal
// carries for list, the list recorded while producing block: list without what
// a validator predicts from the txs. It returns list itself if a validator
// would not rebuild list from the hint.
func (bc *BlockChain) AccessListHint(block *types.Block, list *types.BlockAccessList) (*types.BlockAccessList, error) {
	parent := bc.GetHeaderByHash(block.ParentHash())
	if parent == nil {
		return list, errNoParentHeader
	}
	s, err := bc.states.Open(parent, state.ForTrie)
	if err != nil {
		return list, err
	}
	hint, err := stripAccessList(bc.chainConfig, block, s, list)
	if err != nil {
		return list, err
	}
	rebuilt, err := bc.RebuildAccessList(block, parent, hint)
	if err != nil {
		return list, nil
	}
	want, err := list.Encode()
	if err != nil {
		return list, err
	}
	got, err := rebuilt.Encode()
	if err != nil || !bytes.Equal(got, want) {
		accessListHintFallbackCounter.Inc(1)
		return list, nil
	}
	return hint, nil
}

// RebuildAccessList returns the block access list that the hint of an Amber
// proposal stands for, see AccessListHint, from the state of parent.
func (bc *BlockChain) RebuildAccessList(block *types.Block, parent *types.Header, hint *types.BlockAccessList) (*types.BlockAccessList, error) {
	s, err := bc.states.Open(parent, state.ForTrie)
	if err != nil {
		return nil, err
	}
	return rebuildAccessList(bc.chainConfig, block, s, hint)
}

// FragmentHinter makes the block access list hints of the fragments of an
// Amber proposal while the producer executes it, see bft.ProposalFragment. The
// hint of a fragment holds the changes of its phases and the keys first read
// in them, without what the prediction gets right, as AccessListHint leaves
// them out. Validators prefetch the keys of each fragment as it comes, and
// execute the block with the hints merged. The last fragment carries the hint
// of the phases after the others, see Final.
type FragmentHinter struct {
	p     *hintPredictor
	s     *state.StateDB // the parent state, read only
	done  int            // phases already given, from 0: InitializeState
	sent  map[common.Address]map[common.Hash]struct{}
	given []*types.BlockAccessList
}

// errFragmentHints is returned by FragmentHinter.Final when the hints of the
// fragments do not rebuild the list of the block.
var errFragmentHints = errors.New("fragment hints do not rebuild the block access list")

// NewFragmentHinter returns a FragmentHinter for a block with header, built on
// the state of its parent.
func (bc *BlockChain) NewFragmentHinter(header *types.Header) (*FragmentHinter, error) {
	parent := bc.GetHeaderByHash(header.ParentHash)
	if parent == nil {
		return nil, errNoParentHeader
	}
	s, err := bc.states.Open(parent, state.ForTrie)
	if err != nil {
		return nil, err
	}
	return &FragmentHinter{
		p:    newHintPredictor(bc.chainConfig, header),
		s:    s,
		done: -1,
		sent: make(map[common.Address]map[common.Hash]struct{}),
	}, nil
}

// Next returns the hint of the txs applied after the last call, given list,
// the block access list recorded so far, and txs, every tx applied so far. The
// first call gives InitializeState too.
func (f *FragmentHinter) Next(list *types.BlockAccessList, txs []*types.Transaction) (*types.BlockAccessList, error) {
	return f.next(list, txs, uint32(len(txs)))
}

// Final returns the hint of the phases of block after the fragments made so
// far: the txs not sent yet and FinalizeState, given list, the block access
// list of the whole block. The hints of the fragments and this one, merged,
// should rebuild list (see RebuildAccessList); if they do not, it returns the
// hint with errFragmentHints, and validators execute the block in order.
func (f *FragmentHinter) Final(config *params.ChainConfig, block *types.Block, list *types.BlockAccessList) (*types.BlockAccessList, error) {
	txs := block.Transactions()
	tail, err := f.next(list, txs, uint32(len(txs))+1)
	if err != nil {
		return nil, err
	}
	rebuilt, err := rebuildAccessList(config, block, f.s, types.MergeBAL(f.given...))
	if err != nil {
		return nil, err
	}
	got, err := rebuilt.Encode()
	if err != nil {
		return nil, err
	}
	want, err := list.Encode()
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(got, want) {
		return tail, errFragmentHints
	}
	return tail, nil
}

// next returns the hint of the phases from the last call up to to.
func (f *FragmentHinter) next(list *types.BlockAccessList, txs []*types.Transaction, to uint32) (*types.BlockAccessList, error) {
	h := newHintList(list, false)
	v := &phaseView{base: f.s, h: h}
	from := uint32(f.done + 1)
	type key struct {
		addr  common.Address
		nonce bool
		k     uint32
	}
	strip := make(map[key]struct{})
	predictedReads := make(map[common.Address]struct{})
	for k := max(f.done+1, 1); k <= len(txs); k++ {
		v.k = uint32(k)
		preds, reads := f.p.predict(txs[k-1], v)
		for addr, pa := range preds {
			a := h.accounts[addr]
			if a == nil {
				continue
			}
			if j, ok := balanceAt(a, uint32(k)); ok && pa.balance != nil && a.BalanceChanges[j].PostBalance.Cmp(pa.balance) == 0 {
				strip[key{addr, false, uint32(k)}] = struct{}{}
			}
			if j, ok := nonceAt(a, uint32(k)); ok && pa.nonce != nil && a.NonceChanges[j].NewNonce == *pa.nonce {
				strip[key{addr, true, uint32(k)}] = struct{}{}
			}
		}
		for _, addr := range reads {
			predictedReads[addr] = struct{}{}
		}
	}
	f.done = int(to)

	inRange := func(k uint32) bool { return k >= from && k <= to }
	out := &types.BlockAccessList{}
	for i := range list.Accounts {
		a := &list.Accounts[i]
		frag := types.AccountChanges{Address: a.Address}
		for _, w := range a.StorageChanges {
			var changes []types.StorageChange
			for _, c := range w.Changes {
				if inRange(c.BlockAccessIndex) {
					changes = append(changes, c)
				}
			}
			if len(changes) > 0 {
				frag.StorageChanges = append(frag.StorageChanges, types.SlotChanges{Slot: w.Slot, Changes: changes})
			}
		}
		for _, c := range a.BalanceChanges {
			if _, s := strip[key{a.Address, false, c.BlockAccessIndex}]; inRange(c.BlockAccessIndex) && !s {
				frag.BalanceChanges = append(frag.BalanceChanges, c)
			}
		}
		for _, c := range a.NonceChanges {
			if _, s := strip[key{a.Address, true, c.BlockAccessIndex}]; inRange(c.BlockAccessIndex) && !s {
				frag.NonceChanges = append(frag.NonceChanges, c)
			}
		}
		for _, c := range a.CodeChanges {
			if inRange(c.BlockAccessIndex) {
				frag.CodeChanges = append(frag.CodeChanges, c)
			}
		}
		for _, c := range a.AccountRecords {
			if inRange(c.BlockAccessIndex) {
				frag.AccountRecords = append(frag.AccountRecords, c)
			}
		}
		for _, k := range a.Deleted {
			if inRange(k) {
				frag.Deleted = append(frag.Deleted, k)
			}
		}
		for _, k := range a.StorageCleared {
			if inRange(k) {
				frag.StorageCleared = append(frag.StorageCleared, k)
			}
		}
		sent, known := f.sent[a.Address]
		for _, slot := range a.StorageReads {
			if _, ok := sent[slot]; !ok {
				frag.StorageReads = append(frag.StorageReads, slot)
			}
		}
		if !known {
			sent = make(map[common.Hash]struct{})
			f.sent[a.Address] = sent
		}
		for _, slot := range frag.StorageReads {
			sent[slot] = struct{}{}
		}
		if isEmptyAccess(&frag) {
			// A read of the account is given once, and not at all if the
			// prediction gives it.
			if _, predicted := predictedReads[a.Address]; known || predicted {
				continue
			}
		}
		out.Accounts = append(out.Accounts, frag)
	}
	f.given = append(f.given, out)
	return out, nil
}
