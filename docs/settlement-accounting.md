# Settlement evidence and request statistics

The original log stored a payment flag and an amount supplied by the
gateway. Neither the HTTP result nor the earlier flag uniquely identifies a
settled transfer. Preserve historical rows for comparison.

| Transition | Evidence | Control |
| --- | --- | --- |
| Challenge or skipped settlement | Terminal request and HTTP result | No recognized amount |
| Ambiguous result | Missing or inconsistent receipt | Reconciliation queue |
| Confirmed settlement | Network, transaction, scheme, destination, contract, atomic amount and channel binding | Validate against the project and its payment asset before recognition |
| Same attempt retransmitted | Same ID, project, request and evidence | Return the existing row without another payment |
| Same transfer on another attempt | Unique chain and transaction key | Preserve delivery, classify a replay or conflicting evidence and exclude a second amount |
| Late legacy update | No modern evidence on the target row | Retain for historical review only |
| Confirmed payment and failed upstream | Independent payment and delivery fields | Include in confirmed billings and in the exception report |
| Missing historical proof | Earlier reported payment | Preserve the original values. Do not reconstruct a transfer from a price or status. |

Every HTTP attempt is counted separately. Payment success is measured against
payment-required attempts, including challenges. Periods use the request's
ingestion time, as before. Amounts use the configured billing denomination
from route resolution. The atomic receipt and asset remain available for
independent valuation. Billing totals do not estimate token market prices.

Deploy the migration and receiving API before the gateway. The gateway sends
one terminal POST. Modern records cannot be patched through the legacy PUT.
Database checks use a separate PostgreSQL instance. Test concurrent delivery,
old and new senders, disputed records, subject scope, summaries and replay.
Nothing in this reporting path signs, broadcasts, retries or reverses a payment.

## Boundary checks

| Boundary | Invariant | Failure handling |
| --- | --- | --- |
| Resolved offer and cached rule | Check the receipt's original asset decimals against the project binding. Tempo uses the project's chain and RPC configuration. | A missing or changed binding leaves a reconciliation record. |
| Request identity | Keep the submitted route independently of its nullable reference. Retain the original completion evidence before classification. | Identical retries return the first result. Conflicting submissions return 409. A deleted route cannot erase an attempt. |
| Concurrent settlement | The first confirmed row owns the transfer. Other attempts keep separate identities. | After any uniqueness race, reread the attempt before returning a conflict. |
| Rollback | Lock writes before checking for a populated ledger. | A committed modern attempt blocks removal of evidence. |
| History | Compare independent transfers with the recorded project, recipient, asset and amount. | A conflicting transaction is never a match. |
| Delivery | Use observed codes. Keep missing delivery status distinct from success and failure. | A confirmed payment can have an interrupted delivery. An unknown claim is unverified. |

A project's Tempo configuration accepts a CAIP-2 `network`. Requests through
a custom RPC need this field or a method-level network. The gateway reads
the chain from that endpoint and checks the binding. Without an explicit
RPC, the SDK selects the configured chain or its mainnet default. A verified
zero-amount proof records `proof` without recognizing a transfer. For paid
routes, positive prices below half a base unit are rejected.

The original `reported_route_id` survives removal of the live route.
Reconciliation includes submitted evidence alongside any derived state.
Missing final HTTP evidence appears as an unknown status. Verified upstream
errors and interrupted deliveries remain failures.

For a successful x402 usage-based settlement of zero, the original proof
keeps the authorized quote, the effective and reported zeros and the
absence of a transfer. Only a consistent no-charge report may accompany
this proof. A report alone cannot authorize revenue.

## Historical comparison

Run [compare_legacy.sql](../control-api/ops/compare_legacy.sql) on a read-only
connection. Bind three parameters in order.

1. The project UUID.
2. A JSON array of independent links. Each row contains `request_id`, `network`
   and `reference` (the transaction hash). An IP, path or timestamp cannot
   establish this link.
3. A JSON array of independently verified transfers. Each row contains
   `network`, `reference`, `amount` as a positive base-unit string, `recipient`
   and `asset`. Only a single attributable payment per transaction is supported.
   A shared or batched transaction requires separate reconciliation.

The result identifies missing links, missing receipts, ambiguity, conflicts
with recorded asset details, amount differences and already recognized
transactions. A match does not rewrite history or prove delivery. The query
uses current method bindings to check the legacy record. A changed binding
requires manual reconciliation against the original record.

## Browser checks

Build the admin panel with Yarn. Run `yarn install --immutable` and `yarn test`
from `frontend/layout` with Playwright Chromium installed. The layout suite
uses synthetic, local responses. It checks precise amounts, disclosure of
unverified claims, delivery failures and the two-hour chart interval.

## Upgrade and compatibility boundaries

| State | Writer and consumer | Invariant |
| --- | --- | --- |
| Version 14 or 15 | Migration 16, retry lookup and total revenue | Preserve the known route before making its live reference nullable. Compare older attempts using the evidence actually stored. Preserve an earlier recognized amount even without receipt decimals. Never substitute current settings. |
| New POST | Gateway and request log | Persist the original evidence and payment identity before classification. A conflicting facilitator report is unverified even if it contains a transaction reference. |
| Older gateway PUT | Request log and reconciliation endpoint | Preserve the original submission. Report the subsequent payment claim separately and never promote a legacy claim to revenue. |
| Project binding creation or reactivation | Settings API, SQL relationship and route resolver | Use the asset owned by this method. Validate retained settings alongside replacements. A paid route needs a usable enabled channel. |
| Tempo binding | Project settings, route lookup and receipt validation | Use one positive signed 64-bit chain ID. Without an RPC only built-in Tempo networks are available. With a custom RPC, verify the declared network at gateway setup. |
| Rollback | Database owner | Lock before checking retained evidence. Refuse a downgrade that could erase a claim or the original route identity. |

Run `go test ./internal/http/handlers -run 'Test(UpgradePopulatedRequestLedger|EmptyLedgerRollback)'`
from `control-api` with `CONTROL_TEST_DSN` set to an isolated database. The
tests use separate schemas. They check both a clean rollback and preservation
of version 14 attempts and version 15 receipts across migrations 16 to 20.
The empty-ledger test downgrades to version 14, then reapplies every step.
A pre-capture timestamp is compared as the recorded wall clock. An older
duplicate or conflict keeps the server classification even when the gateway
replays the original confirmed claim. A changed receipt still conflicts.

The reconciliation endpoint shows the initial POST under `submitted`. A
subsequent payment claim from the old PUT protocol appears under
`legacy_claim`. A delivery update that only repeats the completion flag
cannot overwrite the amount, time and channel evidence. A disputed x402
result appears under
`submitted.reported_settlement`, with the reported network and amount beside
the expected values. The quoted maximum, effective amount and failed
submission flag are preserved separately. These fields are for investigation only.

A project binding, a route lookup and a receipt lookup all use the same
network resolver. Migration 18 validates the authority separately from the
chain selection. It accepts scoped IPv6 literals, validates the optional
port and inspects only the parsed host for built-in chains. Invalid settings
resolve to no network. Downgrade restores the previous validator without
rewriting the original binding. The two services exercise the same authority
cases in TestTempoRPCAuthority. Migration 19 rejects abbreviated embedded
IPv4 addresses in IPv6 hosts, without examining paths, queries or zones.
Migration 20 applies the same optional prefix rule to the stored Tempo
token and payout address for both current and historical matching.
Receipts still supply complete, prefixed addresses.
