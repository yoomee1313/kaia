// Copyright 2024 The Kaia Authors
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

package supply

import (
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/kaiachain/kaia/kaiax/supply"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
)

func TestSchema(t *testing.T) {
	db := database.NewMemoryDBManager()
	tb := openTables(db)

	// When data is empty
	assert.Equal(t, uint64(0), ReadLastAccRewardNumber(tb.lastNum))
	assert.Nil(t, ReadAccReward(tb.checkpoints, 100))

	// Test LastAccRewardNumber
	WriteLastAccRewardNumber(tb.lastNum, 100)
	assert.Equal(t, uint64(100), ReadLastAccRewardNumber(tb.lastNum))
	b, err := db.GetMiscDB().Get([]byte("lastSupplyCheckpointNumber"))
	assert.NoError(t, err)
	assert.Equal(t, common.Int64ToByteBigEndian(100), b)

	// Test AccReward
	testcases := []struct {
		Minted           *big.Int
		BurntFee         *big.Int
		expectedEncoding string
	}{
		{big.NewInt(0), big.NewInt(0), "0xc28080"},
		{big.NewInt(10000), big.NewInt(0), "0xc482271080"},
		{big.NewInt(10000), big.NewInt(20000), "0xc6822710824e20"},
	}
	for _, tc := range testcases {
		accReward := &supply.AccReward{
			TotalMinted: tc.Minted,
			BurntFee:    tc.BurntFee,
		}
		// Check read-write round trip
		WriteAccReward(tb.checkpoints, 200, accReward)
		assert.Equal(t, accReward, ReadAccReward(tb.checkpoints, 200))

		// Check encoding
		b, err := db.GetMiscDB().Get(append([]byte("supplyCheckpoint"), common.Int64ToByteBigEndian(200)...))
		assert.NoError(t, err)
		assert.Equal(t, tc.expectedEncoding, hexutil.Encode(b))
	}
}
