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
	"fmt"
	"strings"
)

// An allocation gives the keys under a prefix, in the database of one entry
// type, to the package that owns the data stored there. The owner declares its
// tables with NewTable and reads and writes them through Bind; storage only
// keeps the key space apart.
type allocation struct {
	db     DBEntryType
	prefix string
	owner  string
}

// allocations is the key space given to the owners outside storage. A prefix is
// never reused: when an owner stops using one, its row stays.
var allocations = []allocation{
	{MiscDB, "chaindatafetcherCheckpoint", "datasync/chaindatafetcher"},
}

func init() {
	if err := checkAllocations(allocations); err != nil {
		panic(err)
	}
}

// checkAllocations returns an error if two prefixes are equal or one starts with
// the other. Prefixes of different databases are compared too, since the
// databases share one key space in a single DB.
func checkAllocations(rows []allocation) error {
	for i, a := range rows {
		if a.prefix == "" || a.owner == "" {
			return fmt.Errorf("storage: allocation %d has no prefix or owner", i)
		}
		for _, b := range rows[i+1:] {
			if strings.HasPrefix(a.prefix, b.prefix) || strings.HasPrefix(b.prefix, a.prefix) {
				return fmt.Errorf("storage: key prefix %q of %s overlaps %q of %s", a.prefix, a.owner, b.prefix, b.owner)
			}
		}
	}
	return nil
}

// allocated returns the allocation of prefix. It panics unless prefix is
// allocated to owner.
func allocated(owner, prefix string) allocation {
	for _, a := range allocations {
		if a.prefix != prefix {
			continue
		}
		if a.owner != owner {
			panic(fmt.Sprintf("storage: key prefix %q is allocated to %s, not %s", prefix, a.owner, owner))
		}
		return a
	}
	panic(fmt.Sprintf("storage: key prefix %q of %s is not allocated", prefix, owner))
}
