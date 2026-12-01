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

package state

import (
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

// TestSkipTrieWritesCommitsSlots checks that a slot written before Finalise
// is the committed value of the next tx on a state that skips trie writes.
func TestSkipTrieWritesCommitsSlots(t *testing.T) {
	db := NewDatabase(database.NewMemoryDBManager())
	s, err := New(common.Hash{}, db, nil, nil)
	require.NoError(t, err)
	addr, slot := common.HexToAddress("0x01"), common.HexToHash("0x02")
	s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
	s.SetNonce(addr, 1)
	s.SetState(addr, slot, common.HexToHash("0x03"))
	root, err := s.Commit(false)
	require.NoError(t, err)

	s, err = New(root, db, nil, nil)
	require.NoError(t, err)
	s.SkipTrieWrites()
	s.SetState(addr, slot, common.HexToHash("0x04"))
	require.Equal(t, common.HexToHash("0x03"), s.GetCommittedState(addr, slot))
	s.Finalise(true, false)
	require.Equal(t, common.HexToHash("0x04"), s.GetCommittedState(addr, slot))
	require.Equal(t, common.HexToHash("0x04"), s.GetState(addr, slot))
}
