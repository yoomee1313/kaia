# consensus/kaiabft

KaiaBFT is the BFT consensus engine of Kaia consensus nodes (CN). It replaces the Istanbul runtime ([consensus/istanbul](../istanbul/README.md)) behind the same `consensus.Engine` interface and is selected with `--consensus.engine` (`kaiabft` by default, see [consensus/engine](../engine/README.md)).

Its messages are the BFT wire types of [consensus/bft](../bft/messages.go), shared with Istanbul. The validator-query RPCs stay under the `istanbul_*` namespace. Round-change recovery after the Permissionless hardfork follows KIP-334 and is specified at the top of [recovery.go](recovery.go).

This document describes how KaiaBFT implements the Amber hardfork. The normative specs are two KIP drafts, both on the [`kip-bal` branch of kaiachain/kips](https://github.com/kaiachain/kips/tree/kip-bal):

- **BAL KIP**, `kip-draft_kaia_bal.md` (Kaia Block Access List): the BAL, its hash in the header, its size limit, and agreement on the full BAL in consensus.
- **Fragments KIP**, `kip-draft_kaia_proposal_fragments.md` (Proposal Fragments in KaiaBFT): sending the proposal in parts ahead of PRE-PREPARE.

Where the code and the KIPs differ, see [Differences from the KIPs](#differences-from-the-kips).

## Runtime

- `backend` implements `consensus.Engine`. It owns the chain, the p2p broadcast, the executor that builds blocks, and the speculative execution of proposals.
- `machine` is the BFT state machine. It runs on a single goroutine (`runLoop`), and every state change happens there. Other goroutines reach it only through events on the event mux: worker requests, received messages, timers, execution results, and fragments to send.
- A validator starts executing a proposal as soon as it accepts the PRE-PREPARE. `InsertChain` then takes the result from `blockchain.SpeculativeResultCache` instead of executing the block again.

## Terms

| KIP | Code |
|---|---|
| `FORK_BLOCK` | `AmberCompatibleBlock`, checked with `ChainConfig.IsAmberForkEnabled` |
| step `i`, block access index | phase, `BlockAccessIndex`: `0` is `InitializeState`, `1..n` are the txs, `n+1` is `FinalizeState` |
| BAL (writes only) | `BlockAccessList.Writes()` |
| BAL hash, `BlockAccessListHash` | `BlockAccessList.Hash()`, `Header.BlockAccessListHash` |
| full BAL (BAL plus reads) | the list recorded by `state.StateDB`, reads included |
| `full_bal_hash` | keccak256 of the RLP of the recorded list, carried in `bft.PartAccessListHash` |

An Amber chain config requires KaiaBFT: `engine.CheckEngine` refuses to start Istanbul on it.

## Block rules (BAL KIP: Validation)

Every node that executes an Amber block checks these rules, so a block that breaks one is invalid.

- **Header.** `Header.BlockAccessListHash` must equal the hash of the BAL that executing the block produces (`BlockValidator.validateBlockAccessListHash`). A block inserted together with its BAL is checked by `checkBlockAccessList` before that BAL is applied. The producer sets the field in `StateProcessor.setBlockAccessListHash`.
- **Size.** The BAL has at most `AmberBlockAccessListEntryLimit` write entries: one per changed account, plus one per written slot. The default is `32,768`. It is checked in `CheckBlockAccessListEntries`.
- **Computation cost.** The opcode computation costs of all txs add up to at most `AmberBlockComputationCostLimit`, default `400,000,000` (`CheckBlockComputationCost`). This rule is not in either KIP.

The block producer (`work.Task.checkAmberLimits`) leaves out any tx that would break a limit. It holds back 64 entries for `FinalizeState`.

## Consensus (BAL KIP: Consensus)

Validators agree on the full BAL of a proposal, so they can load state ahead and execute the txs in parallel.

### What the proposer sends

The proposer sends the txs of the block in `ProposalFragment` messages (see [Fragments](#fragments-fragments-kip)). Each fragment carries the BAL hint of its own steps. The PRE-PREPARE follows with the header and no txs. Its `Parts` ([bft/messages.go](../bft/messages.go)) are typed payloads covered by the message signature:

| Kind | Name | Content |
|---|---|---|
| 1 | `PartAccessListHash` | `full_bal_hash` |

A node ignores any part kind it does not know. A kind that nodes need in order to get the block must be enabled by a hardfork. Before Amber, `Parts` is empty and is not encoded, so the message is the same as before.

There is no separate `FullBAL` message. The BAL data a validator uses is the merged hint of the fragments.

### BAL hint

The proposer does not send the full BAL. It sends a hint that leaves out what validators can work out from the txs themselves ([blockchain/bal_hint.go](../../blockchain/bal_hint.go)).

- A tx that runs no EVM code, such as a value transfer, changes accounts in a way the tx, the header and the state at the start of its step fully determine.
- The proposer drops every change that this prediction reproduces (`FragmentHinter` for fragments, `BlockChain.AccessListHint` for a whole block).
- A validator adds the predicted changes back step by step, on the state the list gives at the start of each step (`BlockChain.RebuildAccessList`). Both sides predict from the same state, so by induction over the steps the validator rebuilds the proposer's full BAL exactly.
- Before sending the last fragment, the proposer checks that the hints rebuild its own list. If they do not, it sends them anyway. A wrong hint only makes validators execute the block in order.

The hint is an optimization. Validators agree only on `full_bal_hash`, which they compare with the full BAL their own execution records.

### On receipt

A PRE-PREPARE that breaks any of these rules is not voted for in its round (`checkProposalAccessList`). The block can still be proposed again in a later round.

- An Amber PRE-PREPARE has `PartAccessListHash`. A PRE-PREPARE before Amber has no parts.
- The merged hint has at most `DefaultAmberAccessListHintEntryLimit` entries, counting accounts plus slots, read or written. That is twice the block write limit.
- The RLP size of the txs plus the RLP size of the fragment hints is at most `params.MaxProposalSize`, which is `11,534,336` bytes, or `ProtocolMaxMsgSize` minus 1 MiB.

### Execute before COMMIT

The KIP leaves execution to the client. KaiaBFT does it as follows:

1. On accepting the PRE-PREPARE, the validator sends PREPARE as before and starts executing the proposal. Execution therefore overlaps the PREPARE round.
2. It first executes the block in parallel with the rebuilt list (`BlockChain.ExecuteWithAccessList`). It uses that result only if the result is valid and records the same list. Otherwise the block runs again in order. **Only the in-order run can decide that a proposal is invalid**, so neither a wrong hint nor a local failure rejects a proposal by itself.
3. It checks the result against the header and the block rules (`verifyExecution`).
4. Once PREPARED, it sends COMMIT only if the proposal is valid and the recorded full BAL hashes to `full_bal_hash` (`trySendCommit`).

| Outcome | Action |
|---|---|
| Valid, hash matches | Send COMMIT, and hand the list to `InsertChain` (`ProvideAccessList`) |
| Invalid | Refuse the proposal for the sequence (`markInvalid`) and send ROUND CHANGE. Record no bad block, because the proposal was never committed. A refused proposal is never committed, voted for, or kept locked. |
| Valid, hash differs | Do not commit in this round and move to the next. The full BAL is a function of the block, so a wrong hash is a fault the proposer signed. It counts in the proposer's PFS (`kaiax/vrank`). |
| Local failure (missing parent or state, read error) | Do not vote. If the others commit, catch up by sync. |

A proposer that re-proposes a locked block, or the value of a round-change certificate (`proposeVerified`), sends the hint and hash from its own execution. If it has not executed that block yet, it executes it first and proposes when the result comes.

## Fragments (Fragments KIP)

From Amber, every proposal is sent in fragments, so validators can prefetch state before the proposal is complete.

```go
type ProposalFragment struct {
    View    *View
    Index   uint32
    Last    bool
    Context *BlockContext // in the fragment with Index 0 only
    Txs     types.Transactions
    BAL     []byte        // the BAL hint of the steps of the fragment
}

type BlockContext struct {
    Time         *big.Int
    RandomReveal []byte
}
```

- **Message.** A fragment is its own consensus message, `bft.MsgFragment` (code 5). It is signed in the consensus envelope like other messages. It changes no consensus state.
- **Proposer.** The executor reports the txs it keeps through `DefaultExecutor.SetCommitHook`. The proposer sends a fragment each time it has kept 512 txs or 1 MiB of txs. When the block is done, it sends the last fragment, which holds the remaining txs, the hint of the remaining steps including `FinalizeState`, and `Last`. It then sends the PRE-PREPARE. A block the proposer did not cut while executing, such as a locked block it proposes again, is cut the same way, with the hint of the whole block in the first fragment (`makeFragments`). In a new view, every fragment is sent again.
- **Receipt.** A validator keeps fragments signed by the proposer of their view, for the current and the next sequence. It accepts one fragment per index, at most one last fragment, and no index after the last one. `Context` must appear in fragment 0 and nowhere else. The txs and hints of one view must fit in `MaxProposalSize` together. The validator prefetches the keys of each fragment's txs and hint, and relays the fragment.
- **Assembly.** When the PRE-PREPARE arrives, the validator assembles the block from fragments `0` to `Last` and merges their hints. The txs must produce the header's `TxHash`, and `Context` must match the header's `Time` and `RandomReveal`. If they do not, the proposal is invalid for the round. If a fragment is missing, the PRE-PREPARE waits for it until the round times out. A PRE-PREPARE that itself carries txs is invalid.

## Propagation to other nodes (BAL KIP: Propagation)

Nodes that are not CNs never see the PRE-PREPARE ([datasync/balsync](../../datasync/balsync/sync.go)).

- **Past blocks:** `BALsRequest` and `BALs` from `kaia/69`, as in the KIP.
- **New blocks:** `NewBlockBALMsg` carries the slim receipts and the BAL of a block. A node sends it before it inserts the block. It sends either the BAL that was propagated to it, or the one it recorded while executing the block (`BlockChain.RecentBALWrites`, an LRU of recent blocks). A receiver uses it only after it matches `BlockAccessListHash` (`Sync.PropagatedWrites`). It then executes the block in parallel with it (`ExecuteWithAccessListWrites`).

## Differences from the KIPs

| # | KIP | Code | Status |
|---|---|---|---|
| 1 | `AccountRecord` has `BlockAccessIndex`, `Type`, `HumanReadable`, `Key` and `CodeInfo` | `AccountRecord` holds the whole serialized account, and an optional `StorageRoot` decodes in `AccountChanges` | To be fixed in the code, in the BAL base |
| 2 | A node MAY pre-execute fragments with `Context` before PRE-PREPARE | Validators only prefetch keys before PRE-PREPARE | Not implemented |
| 3 | The new-block BAL message is to be defined | `NewBlockBALMsg` carries slim receipts and the BAL writes | The code is ahead of the KIP |

## Metrics

| Metric | Meaning |
|---|---|
| `consensus/kaiabft/proposal/invalid` | proposals refused for their sequence after execution |
| `consensus/kaiabft/proposal/accesslist/mismatch` | valid proposals whose `full_bal_hash` differed from this node's execution |

## Code map

| Concern | Location |
|---|---|
| Activation and limits | `params/config.go`, `params/protocol_params.go` |
| BAL type, hash, merge | `blockchain/types/bal.go` |
| BAL recording and replay on the state | `blockchain/state/bal.go` |
| Block rules | `blockchain/block_validator.go` |
| BAL hint, fragment hints | `blockchain/bal_hint.go` |
| Parallel execution with a list | `blockchain/block_execution.go` |
| Producer limits, commit hook | `work/worker.go`, `work/execution.go` |
| `ProposalFragment`, `MsgFragment` | `consensus/bft/messages.go`, `consensus/bft/codec.go` |
| Execute before COMMIT, fragments | `consensus/kaiabft/amber.go`, `consensus/kaiabft/backend.go` |
| Propagation | `datasync/balsync/sync.go`, `node/cn/handler.go` |
