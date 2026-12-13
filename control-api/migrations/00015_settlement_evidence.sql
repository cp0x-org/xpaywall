-- +goose Up
-- +goose StatementBegin
-- A global Tempo method can serve projects on different networks. Resolve
-- the binding once for route discovery, ingestion and historical comparison.
CREATE FUNCTION billing_network(protocol TEXT, method_chain TEXT, settings JSONB)
RETURNS TEXT LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE
    configured TEXT := NULLIF(settings->>'network','');
    rpc TEXT := lower(trim(COALESCE(settings->>'rpc_url','')));
    origin_host TEXT;
    known TEXT;
BEGIN
    IF protocol <> 'mpp' THEN RETURN method_chain; END IF;
    IF configured IS NOT NULL AND method_chain IS NOT NULL AND configured <> method_chain THEN
        RETURN NULL;
    END IF;
    configured := COALESCE(configured, method_chain);
    IF configured IS NOT NULL AND configured !~ '^eip155:[1-9][0-9]{0,18}$' THEN RETURN NULL; END IF;
    IF rpc = '' THEN RETURN COALESCE(configured, 'eip155:4217'); END IF;
    origin_host := substring(rpc from '^https?://([^:/?#@]+)');
    known := CASE origin_host
        WHEN 'rpc.tempo.xyz' THEN 'eip155:4217'
        WHEN 'rpc.moderato.tempo.xyz' THEN 'eip155:42431'
        WHEN 'rpc.testnet.tempo.xyz' THEN 'eip155:42431'
        ELSE NULL END;
    IF known IS NOT NULL AND configured IS NOT NULL AND known <> configured THEN RETURN NULL; END IF;
    RETURN COALESCE(known, configured);
END $$;

ALTER TABLE request_logs
    DROP CONSTRAINT request_logs_outbound_route_id_fkey,
    ADD FOREIGN KEY (outbound_route_id) REFERENCES routes(id) ON DELETE SET NULL,
    ADD COLUMN reported_route_id UUID,
    ADD COLUMN submitted_evidence JSONB,
    ADD COLUMN settlement_state TEXT NOT NULL DEFAULT 'legacy',
    ADD COLUMN settlement JSONB,
    ADD COLUMN settlement_usd NUMERIC,
    ADD CONSTRAINT valid_settlement_state CHECK (settlement_state IN
        ('legacy','not_required','required','skipped','proof','unknown','confirmed','duplicate','conflict')),
    ADD CONSTRAINT receipt_before_revenue CHECK (
        (settlement_state <> 'confirmed' AND settlement_usd IS NULL)
        OR (settlement_state = 'confirmed' AND COALESCE(
            payment_required AND payment_completed AND payment_completed_at IS NOT NULL
            AND payment_channel_id IS NOT NULL AND payment_channel_asset_id IS NOT NULL
            AND settlement_usd > 0 AND settlement_usd < 'Infinity'::numeric
            AND jsonb_typeof(settlement->'decimals')='number'
            AND settlement->>'decimals' ~ '^[0-9]{1,3}$'
            AND (settlement->>'decimals')::integer BETWEEN 0 AND 255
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
       final_status_code, settlement, settlement_usd, reported_route_id, submitted_evidence,
       CASE
           WHEN settlement_state = 'confirmed' AND
               (upstream_status_code >= 400 OR final_status_code >= 400 OR error_type = 'delivery_interrupted')
               THEN 'paid_delivery_failed'
           WHEN settlement_state = 'confirmed' THEN 'delivery_unknown'
           WHEN settlement_state IN ('duplicate','conflict') THEN settlement_state
           ELSE 'evidence_missing'
       END::TEXT AS reason
FROM request_logs
WHERE (settlement_state = 'confirmed' AND
      (upstream_status_code IS NULL OR upstream_status_code >= 400 OR final_status_code IS NULL OR final_status_code >= 400 OR error_type = 'delivery_interrupted'))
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
DROP FUNCTION billing_network(TEXT, TEXT, JSONB);
ALTER TABLE request_logs
    DROP CONSTRAINT request_logs_outbound_route_id_fkey,
    ADD FOREIGN KEY (outbound_route_id) REFERENCES routes(id),
    DROP COLUMN reported_route_id, DROP COLUMN submitted_evidence,
    DROP CONSTRAINT receipt_before_revenue,
    DROP CONSTRAINT valid_settlement_state, DROP COLUMN settlement,
    DROP COLUMN settlement_state, DROP COLUMN settlement_usd;
-- +goose StatementEnd
