# storage

This package is the persistent layer of a Kaia node. It answers three questions: which data structures a node stores, where each one is stored, and how long it is kept.

## Data structures

| Data structure | What it is | Rebuilt from |
|---|---|---|
| Header | the block header | – |
| Body | the transactions of a block | – |
| Receipts | the results of the transactions of a block | executing the block |
| BAL | the block access list: what a block changed and read | executing the block |
| State trie | the accounts and storage slots after a block, as trie nodes; plus contract code | executing the chain |
| Snapshot | the head state, flat, for fast reads | the state trie |
| Tx lookup | the block of a transaction | bodies |
| Bloom bits | which blocks may hold a log, for log filters | headers |
| BAL index | which blocks changed an account field or slot | BALs |
| Metadata | head markers, chain config, progress of background work | – |

Only headers and bodies cannot be rebuilt. Everything else is kept so that the node does not have to re-execute or rescan the chain to answer.

## Where they are stored

```
fast disk (chaindata/)                         slow disk (<ancient>/)
+-----------------------------------------+     +----------------------+
| header   body   receipts   bal          | --> | chain                |
|                                         |     |   headers, bodies,   |
| statetrie   snapshot                    |     |   receipts, BALs     |
|                                         |     |                      |
| txlookup   misc (metadata, bloom bits)  |     | pruning              |
+-----------------------------------------+     |   pruning marks      |
| balindex                                |     +----------------------+
+-----------------------------------------+
```

- Each data structure has its own key-value database under `chaindata/` (LevelDB by default). `misc` holds what has no database of its own.
- Old blocks move to the block freezer, an append-only file per data structure where item `n` is block `n`. It is read by number, so it can sit on a slow, large disk (`--datadir.ancient`).
- The rest of the node reads through `DBManager` and does not know which of the two a block comes from.

## How long they are kept

Follow one block as it ages:

1. **Written.** Its header, body, receipts, tx lookups and, on a history node, its BAL go to the fast disk. Its state stays in memory as trie nodes.
2. **Flushed.** Every N blocks (`--state.block-interval`) the trie nodes in memory are written to `statetrie`. An archive node writes every block.
3. **Pruned.** With live pruning, once the block is older than W blocks (`--state.live-pruning-retention`), the trie nodes only its state used are deleted. Its state is gone; on a [history node](../blockchain/state/README.md#history-node) it can still be read from the BALs.
4. **Frozen.** Once the block is older than T blocks (`--db.freezer.threshold`, 172,800 by default), it moves to the freezer, and its tx lookups and bloom bits are rewritten smaller. It is never deleted.

A rewind undoes this from the top: everything above the target block is cut.

Storage applies these windows, but it cannot tell on its own what to remove. The chain tells it:

- which trie nodes a block made obsolete (pruning marks, collected when the trie is committed);
- when to flush the state;
- which trie nodes must survive pruning (the nodes a history node rebuilt from BALs);
- where a rewind ends.

## Keys

`num` is a big-endian uint64 unless noted; `@` names the database.

```
header           @header     "h" || num || hash            => RLP(Header)
canonical hash   @header     "h" || num || "n"             => hash
hash to number   @header     "H" || hash                   => num
body             @body       "b" || num || hash            => RLP(Body)
receipts         @receipts   "r" || num || hash            => receipts
BAL              @bal        "j" / "J" || num || hash      => writes / reads
trie node        @statetrie  hash, or ExtHash with live pruning => RLP(node)
code             @statetrie  "c" || codeHash               => code
snapshot         @snapshot   "a" || accountHash, "o" || accountHash || slotHash
tx lookup        @txlookup   "l" || txHash                 => block hash, num, index
bloom bits       @misc       "B" || bit || section [|| sectionHead]
pruning mark     @misc       "Pruning-" || num || ExtHash
BAL index        @balindex   kind || address [|| slot] || ^first
head markers     @header     "LastHeader", "LastBlock", "LastFast"
chain config     @misc       "klay-config-" || genesisHash

freezer          chain/{hashes, headers, bodies, receipts, accesslists, accesslistreads}[num]
                 pruning/marks[i]
```

The full list is in [`database/schema.go`](./database/schema.go) and the `db_manager_*.go` files beside it. The kaiax modules keep their data in `misc` under keys listed in their own READMEs.
