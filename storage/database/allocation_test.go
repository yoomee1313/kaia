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

package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCheckAllocations(t *testing.T) {
	assert.NoError(t, checkAllocations([]allocation{{MiscDB, "aa", "x"}, {MiscDB, "ab", "y"}}))
	assert.Error(t, checkAllocations([]allocation{{MiscDB, "aa", "x"}, {MiscDB, "aa", "y"}}))
	assert.Error(t, checkAllocations([]allocation{{MiscDB, "aab", "x"}, {MiscDB, "aa", "y"}}))
	assert.Error(t, checkAllocations([]allocation{{MiscDB, "aa", "x"}, {bridgeServiceDB, "aab", "y"}}), "a single DB shares one key space")
	assert.Error(t, checkAllocations([]allocation{{MiscDB, "", "x"}}))
}
