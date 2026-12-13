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
