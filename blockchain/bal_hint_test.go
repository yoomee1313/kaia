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
	"fmt"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/stretchr/testify/require"
)

// checkHint checks that the hint of every block rebuilds its list, and
// returns the encoded sizes of the lists and of their hints.
func checkHint(t *testing.T, chain *BlockChain, blocks []*types.Block, lists []*types.BlockAccessList) (full, hinted int) {
	for i, block := range blocks {
		parent := chain.GetHeaderByHash(block.ParentHash())
		require.NotNil(t, parent)
		hint, err := chain.AccessListHint(block, lists[i])
		require.NoError(t, err)
		rebuilt, err := chain.RebuildAccessList(block, parent, hint)
		require.NoError(t, err)
		want, err := lists[i].Encode()
		require.NoError(t, err)
		got, err := rebuilt.Encode()
		require.NoError(t, err)
		require.Equal(t, want, got, "block %d: the hint rebuilds the list", block.NumberU64())
		enc, err := hint.Encode()
		require.NoError(t, err)
		full, hinted = full+len(want), hinted+len(enc)
	}
	return full, hinted
}

// The hint of blocks of value transfers leaves out their changes and reads:
// it does not grow with the txs, while the list does.
func TestAccessListHintValueTransfers(t *testing.T) {
	sizes := func(n int) (full, hinted int, hint *types.BlockAccessList, txs int) {
		env := newBALTestEnv(t, "prague", 8)
		chain, blocks := env.generate(2, func(i int, b *BlockGen) {
			b.SetRewardbase(common.Address{0xbe})
			for j := range n {
				to := env.addrs[(j+1)%8]
				b.AddTx(env.legacyTx(b, j%8, &to, big.NewInt(int64(100*i+j+1)), nil))
			}
		})
		lists := checkBAL(t, chain, blocks)
		full, hinted = checkHint(t, chain, blocks[1:], lists[1:])
		hint, err := chain.AccessListHint(blocks[1], lists[1])
		require.NoError(t, err)
		return full, hinted, hint, len(blocks[1].Transactions())
	}
	smallFull, smallHint, _, _ := sizes(8)
	bigFull, bigHint, hint, txs := sizes(64)
	t.Logf("value transfers: 8 txs list %d B hint %d B, 64 txs list %d B hint %d B", smallFull, smallHint, bigFull, bigHint)
	require.Greater(t, bigFull, 3*smallFull, "the list grows with the txs")
	require.Less(t, bigHint, smallHint+64, "the hint does not")

	// What is left is what InitializeState and FinalizeState change.
	for _, a := range hint.Accounts {
		for _, c := range a.BalanceChanges {
			require.Contains(t, []uint32{0, uint32(txs + 1)}, c.BlockAccessIndex, "account %s", a.Address.Hex())
		}
		require.Empty(t, a.NonceChanges, "account %s", a.Address.Hex())
	}
}

// A contract call, which the prediction leaves alone, before value transfers
// of the same accounts: the hint keeps the call and rebuilds the rest from it.
func TestAccessListHintMixed(t *testing.T) {
	c := newAmberListChain(t, "prague")
	checkHint(t, c.chain, c.blocks, c.lists)

	env := newAmberTestEnv(t)
	chain, blocks := env.generate(4, func(i int, b *BlockGen) {
		// addrs[1] calls the store contract, then sends value twice.
		b.AddTx(env.legacyTx(b, 1, &balStoreAddr, common.Big0, balSlotData(byte(i), 7)))
		b.AddTx(env.legacyTx(b, 1, &env.addrs[0], big.NewInt(params.KAIA), nil))
		b.AddTx(env.legacyTx(b, 0, &env.addrs[1], big.NewInt(3), nil))
		b.AddTx(env.legacyTx(b, 1, &env.addrs[0], big.NewInt(5), nil))
	})
	checkHint(t, chain, blocks, checkBAL(t, chain, blocks))
}

// InsertChain executes a block in parallel with the hint of its proposal,
// which it rebuilds into the list.
func TestInsertChainWithAccessListHint(t *testing.T) {
	env := newAmberTestEnv(t)
	src, blocks := env.generate(4, func(i int, b *BlockGen) {
		b.AddTx(env.legacyTx(b, 1, &balStoreAddr, common.Big0, balSlotData(byte(i), 7)))
		b.AddTx(env.legacyTx(b, 1, &env.addrs[0], big.NewInt(params.KAIA), nil))
		b.AddTx(env.legacyTx(b, 0, &env.addrs[1], big.NewInt(3), nil))
	})
	lists := checkBAL(t, src, blocks)
	imported := newImportChain(t, env)
	amber := 0
	for i, block := range blocks {
		if !env.config.IsAmberForkEnabled(block.Number()) {
			continue
		}
		hint, err := src.AccessListHint(block, lists[i])
		require.NoError(t, err)
		hintEnc, err := hint.Encode()
		require.NoError(t, err)
		listEnc, err := lists[i].Encode()
		require.NoError(t, err)
		require.Less(t, len(hintEnc), len(listEnc), "block %d: the hint leaves changes out", block.NumberU64())
		imported.ProvideAccessList(block.Hash(), hint)
		amber++
	}
	parallel, failed := parallelBlockCounter.Count(), parallelFailedCounter.Count()
	_, err := imported.InsertChain(blocks)
	require.NoError(t, err)
	require.Equal(t, int64(amber), parallelBlockCounter.Count()-parallel, "every Amber block runs in parallel")
	require.Equal(t, int64(0), parallelFailedCounter.Count()-failed)
	require.Equal(t, blocks[len(blocks)-1].Hash(), imported.CurrentBlock().Hash())
}

// The hints of the fragments a producer makes while it executes a block give
// the changes of the hint of the block, phase by phase, and every key read by
// the block that the hint of the block reads too. With the hint of the final
// message they rebuild the list of the block.
func TestFragmentHinter(t *testing.T) {
	c := newAmberListChain(t, "prague")
	for i, block := range c.blocks {
		parent := c.chain.GetHeaderByHash(block.ParentHash())
		s, err := c.chain.StateAt(parent)
		require.NoError(t, err)
		s.StartBAL(0)
		header := block.Header()
		hinter, err := c.chain.NewFragmentHinter(header)
		require.NoError(t, err)
		require.NoError(t, c.chain.Processor().InitializeState(header, s))
		author, _ := c.chain.Sealer().Author(header)

		var (
			frags   []*types.BlockAccessList
			usedGas uint64
			txs     = block.Transactions()
		)
		for j, tx := range txs {
			s.SetTxContext(tx.Hash(), block.Hash(), j)
			_, _, err := c.chain.ApplyTransaction(c.chain.Config(), &author, s, header, tx, &usedGas, &vm.Config{})
			require.NoError(t, err)
			if j%2 == 1 || j == len(txs)-1 {
				frag, err := hinter.Next(s.BAL(), txs[:j+1])
				require.NoError(t, err)
				frags = append(frags, frag)
			}
		}

		hint, err := c.chain.AccessListHint(block, c.lists[i])
		require.NoError(t, err)
		// The changes of the phases before FinalizeState.
		changes := func(l *types.BlockAccessList) map[string]bool {
			m := make(map[string]bool)
			for _, a := range l.Accounts {
				for _, ch := range a.BalanceChanges {
					if int(ch.BlockAccessIndex) <= len(txs) {
						m[fmt.Sprintf("%s b%d %s", a.Address.Hex(), ch.BlockAccessIndex, ch.PostBalance)] = true
					}
				}
				for _, ch := range a.NonceChanges {
					if int(ch.BlockAccessIndex) <= len(txs) {
						m[fmt.Sprintf("%s n%d %d", a.Address.Hex(), ch.BlockAccessIndex, ch.NewNonce)] = true
					}
				}
				for _, w := range a.StorageChanges {
					for _, ch := range w.Changes {
						if int(ch.BlockAccessIndex) <= len(txs) {
							m[fmt.Sprintf("%s s%x %d %x", a.Address.Hex(), w.Slot, ch.BlockAccessIndex, ch.NewValue)] = true
						}
					}
				}
			}
			return m
		}
		got := make(map[string]bool)
		reads := make(map[string]bool)
		for _, f := range frags {
			for k := range changes(f) {
				require.False(t, got[k], "block %d: %s given twice", block.NumberU64(), k)
				got[k] = true
			}
			for _, a := range f.Accounts {
				for _, slot := range a.StorageReads {
					k := a.Address.Hex() + slot.Hex()
					require.False(t, reads[k], "block %d: read %s given twice", block.NumberU64(), k)
					reads[k] = true
				}
			}
		}
		require.Equal(t, changes(hint), got, "block %d", block.NumberU64())
		for _, a := range hint.Accounts {
			for _, slot := range a.StorageReads {
				require.True(t, reads[a.Address.Hex()+slot.Hex()], "block %d: read of %s", block.NumberU64(), a.Address.Hex())
			}
		}

		// The final message carries the phases after the fragments, and all
		// the hints merged rebuild the list of the block.
		tail, err := hinter.Final(c.chain.Config(), block, c.lists[i])
		require.NoError(t, err, "block %d", block.NumberU64())
		for k := range changes(tail) {
			require.False(t, got[k], "block %d: %s given again in the final hint", block.NumberU64(), k)
		}
		rebuilt, err := c.chain.RebuildAccessList(block, parent, types.MergeBAL(append(frags, tail)...))
		require.NoError(t, err)
		want, err := c.lists[i].Encode()
		require.NoError(t, err)
		gotEnc, err := rebuilt.Encode()
		require.NoError(t, err)
		require.Equal(t, want, gotEnc, "block %d", block.NumberU64())
	}
}

// BenchmarkAccessListHint measures the block access list hint of an Amber
// proposal on synthetic blocks: the bytes it saves in the PRE-PREPARE, the time
// the proposer takes to make it (strip and the check that it rebuilds the
// list), the time a validator takes to rebuild the list before it executes the
// block, with the senders of the txs cached or recovered again, the time the
// proposer takes to make the hints of its fragments, and the parallel
// execution with the hint against the one with the whole list and against
// executing the block in order:
//
//	go test ./blockchain -run '^$' -bench BenchmarkAccessListHint -benchtime 5x
func BenchmarkAccessListHint(b *testing.B) {
	cases := []struct {
		name string
		spec benchBlockSpec
	}{
		{"payment-known-10000", benchBlockSpec{payments: 10_000, known: true}},
		{"payment-new-10000", benchBlockSpec{payments: 10_000}},
		{"token-5000", benchBlockSpec{tokens: 5000}},
		{"mix-known", benchBlockSpec{tokens: 2000, payments: 8000, known: true}},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			bb := makeBenchBlock(b, c.spec)
			hint, err := bb.chain.AccessListHint(bb.block, bb.list)
			require.NoError(b, err)
			listEnc, err := bb.list.Encode()
			require.NoError(b, err)
			hintEnc, err := hint.Encode()
			require.NoError(b, err)
			blockEnc, err := rlp.EncodeToBytes(bb.block)
			require.NoError(b, err)
			b.Logf("%s: %d txs, block %d B, list %d B (%d entries), hint %d B (%d entries), PRE-PREPARE %d B -> %d B",
				c.name, len(bb.block.Transactions()), len(blockEnc), len(listEnc), bb.list.EntryCount(), len(hintEnc), hint.EntryCount(),
				len(blockEnc)+len(listEnc), len(blockEnc)+len(hintEnc))

			report := func(b *testing.B) {
				b.ReportMetric(float64(len(listEnc)), "list-B")
				b.ReportMetric(float64(len(hintEnc)), "hint-B")
			}
			// Executing in order, as a validator does without a list: with the
			// recorder an Amber block needs, and without one.
			b.Run("in-order", func(b *testing.B) { benchInOrder(b, bb) })
			b.Run("in-order-no-bal", func(b *testing.B) {
				for b.Loop() {
					sdb, err := bb.chain.StateAt(bb.parent)
					require.NoError(b, err)
					_, _, _, _, _, err = bb.chain.Processor().Process(context.Background(), bb.block, sdb, vm.Config{})
					require.NoError(b, err)
					require.Equal(b, bb.block.Root(), sdb.IntermediateRoot(true))
				}
			})
			b.Run("hint", func(b *testing.B) {
				for b.Loop() {
					_, err := bb.chain.AccessListHint(bb.block, bb.list)
					require.NoError(b, err)
				}
				report(b)
			})
			b.Run("rebuild", func(b *testing.B) {
				for b.Loop() {
					_, err := bb.chain.RebuildAccessList(bb.block, bb.parent, hint)
					require.NoError(b, err)
				}
			})
			b.Run("rebuild-cold-senders", func(b *testing.B) {
				for range b.N {
					b.StopTimer()
					var fresh types.Block
					require.NoError(b, rlp.DecodeBytes(blockEnc, &fresh))
					b.StartTimer()
					_, err := bb.chain.RebuildAccessList(&fresh, bb.parent, hint)
					require.NoError(b, err)
				}
			})
			b.Run(fmt.Sprintf("fragments-%d", 512), func(b *testing.B) {
				txs := bb.block.Transactions()
				for b.Loop() {
					hinter, err := bb.chain.NewFragmentHinter(bb.block.Header())
					require.NoError(b, err)
					for end := 512; ; end += 512 {
						end = min(end, len(txs))
						_, err := hinter.Next(bb.list, txs[:end])
						require.NoError(b, err)
						if end == len(txs) {
							break
						}
					}
				}
			})
			for _, given := range []struct {
				name string
				list *types.BlockAccessList
			}{{"parallel-with-hint", hint}, {"parallel-with-list", bb.list}} {
				b.Run(given.name, func(b *testing.B) {
					for b.Loop() {
						res, err := bb.chain.ExecuteWithAccessList(context.Background(), bb.block, bb.parent, given.list)
						require.NoError(b, err)
						require.Equal(b, bb.block.Root(), res.State.IntermediateRoot(true))
					}
				})
			}
		})
	}
}
