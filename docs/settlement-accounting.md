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
