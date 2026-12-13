-- +goose Up
-- +goose StatementBegin
ALTER TABLE request_logs
    ADD COLUMN settlement_state TEXT NOT NULL DEFAULT 'legacy',
    ADD COLUMN settlement JSONB,
    ADD COLUMN settlement_usd NUMERIC,
    ADD CONSTRAINT valid_settlement_state CHECK (settlement_state IN
        ('legacy','not_required','required','skipped','unknown','confirmed','duplicate','conflict')),
    ADD CONSTRAINT receipt_before_revenue CHECK (
        (settlement_state <> 'confirmed' AND settlement_usd IS NULL)
        OR (settlement_state = 'confirmed' AND COALESCE(
            payment_required AND payment_completed AND payment_completed_at IS NOT NULL
            AND payment_channel_id IS NOT NULL AND payment_channel_asset_id IS NOT NULL
            AND settlement_usd > 0 AND settlement_usd < 'Infinity'::numeric
            AND settlement->>'network' ~ '^eip155:[1-9][0-9]{0,31}$'
            AND settlement->>'reference' ~ '^0x[0-9a-f]{64}$'
            AND settlement->>'asset' ~ '^0x[0-9a-f]{40}$'
            AND settlement->>'recipient' ~ '^0x[0-9a-f]{40}$'
            AND settlement->>'amount' ~ '^[1-9][0-9]{0,77}$', FALSE))
    );

-- The same on-chain transfer cannot be booked through two different protocols.
CREATE UNIQUE INDEX one_confirmed_transfer ON request_logs
    ((settlement->>'network'), (settlement->>'reference'))
    WHERE settlement_state = 'confirmed';

-- Preserve the original amount_usd and payment_completed fields as historical
-- claims. All dashboard aggregation reads this projection instead.
CREATE VIEW request_accounting AS
SELECT id, project_id, outbound_route_id, request_id, method, path, created_at,
       upstream_status_code, final_status_code, payment_channel_id, payment_required,
       (settlement_state = 'confirmed') AS payment_completed, settlement_usd AS amount_usd
FROM request_logs;

CREATE VIEW settlement_review AS
SELECT id, project_id, request_id, created_at, settlement_state, upstream_status_code,
       final_status_code, settlement, settlement_usd,
       CASE
           WHEN settlement_state = 'confirmed' THEN 'paid_delivery_failed'
           WHEN settlement_state IN ('duplicate','conflict') THEN settlement_state
           ELSE 'evidence_missing'
       END::TEXT AS reason
FROM request_logs
WHERE (settlement_state = 'confirmed' AND
      (upstream_status_code IS NULL OR upstream_status_code >= 400 OR final_status_code IS NULL OR final_status_code >= 400))
   OR settlement_state IN ('unknown','duplicate','conflict')
   OR (settlement_state = 'legacy' AND
      (payment_completed OR payment_completed_at IS NOT NULL OR amount_usd IS NOT NULL OR status = 'payment_completed'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Reverting a populated ledger would discard evidence. Archive and migrate it
-- explicitly before removing these columns.
LOCK TABLE request_logs IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM request_logs WHERE settlement_state <> 'legacy') THEN
        RAISE EXCEPTION 'Cannot remove a populated settlement ledger';
    END IF;
END $$;
DROP VIEW settlement_review;
DROP VIEW request_accounting;
DROP INDEX one_confirmed_transfer;
ALTER TABLE request_logs DROP CONSTRAINT receipt_before_revenue,
    DROP CONSTRAINT valid_settlement_state, DROP COLUMN settlement,
    DROP COLUMN settlement_state, DROP COLUMN settlement_usd;
-- +goose StatementEnd
