// Copyright 2025 The Kaia Authors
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

	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
)

// TestManager_SetUpPruning tests that the live pruning is enabled only on a
// chain that has not advanced, and stays enabled regardless of the config.
func TestManager_SetUpPruning(t *testing.T) {
	db := database.NewMemoryDBManager()

	m := NewManager(db, ManagerConfig{LivePruning: true, LivePruningRetention: 1})
	assert.Error(t, m.SetUpPruning(1))
	assert.False(t, m.LivePruning())

	assert.NoError(t, m.SetUpPruning(0))
	assert.True(t, m.LivePruning())

	m = NewManager(db, ManagerConfig{LivePruningRetention: 1})
	assert.NoError(t, m.SetUpPruning(1))
	assert.True(t, m.LivePruning())

	m = NewManager(db, ManagerConfig{})
	assert.NoError(t, m.SetUpPruning(1))
	assert.False(t, m.LivePruning(), "zero retention")
}
