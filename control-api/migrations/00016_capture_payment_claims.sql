-- +goose Up
-- +goose StatementBegin
-- Upgrade the original version 15 and retain evidence where its expanded
-- schema has already been tested.
CREATE OR REPLACE FUNCTION billing_network(protocol TEXT, method_chain TEXT, settings JSONB)
RETURNS TEXT LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE
    configured TEXT := NULLIF(settings->>'network','');
    rpc TEXT := lower(COALESCE(settings->>'rpc_url',''));
    origin_host TEXT;
    known TEXT;
BEGIN
    IF protocol <> 'mpp' THEN RETURN method_chain; END IF;
    IF settings IS NOT NULL AND jsonb_typeof(settings) <> 'object' THEN RETURN NULL; END IF;
    IF jsonb_typeof(settings->'network') <> 'string' OR jsonb_typeof(settings->'rpc_url') <> 'string' THEN RETURN NULL; END IF;
    method_chain := NULLIF(method_chain,'');
    IF configured IS NOT NULL AND method_chain IS NOT NULL AND configured <> method_chain THEN
        RETURN NULL;
    END IF;
    configured := COALESCE(configured, method_chain);
    IF configured IS NOT NULL THEN
        IF configured !~ '^eip155:[1-9][0-9]{0,18}$' THEN RETURN NULL; END IF;
        IF substring(configured FROM 8)::numeric > 9223372036854775807 THEN RETURN NULL; END IF;
    END IF;
    IF rpc = '' THEN
        IF configured IS NULL THEN RETURN 'eip155:4217'; END IF;
        IF configured IN ('eip155:4217','eip155:42431') THEN RETURN configured; END IF;
        RETURN NULL;
    END IF;
    IF rpc !~ '^https?://[^[:space:]/?#]+([/?#][^[:space:]]*)?$' THEN RETURN NULL; END IF;
    origin_host := substring(rpc from '^https?://(?:[^/?#@]+@)?([^:/?#@]+)');
    known := CASE origin_host
        WHEN 'rpc.tempo.xyz' THEN 'eip155:4217'
        WHEN 'rpc.moderato.tempo.xyz' THEN 'eip155:42431'
        WHEN 'rpc.testnet.tempo.xyz' THEN 'eip155:42431'
        ELSE NULL END;
    IF known IS NOT NULL AND configured IS NOT NULL AND known <> configured THEN RETURN NULL; END IF;
    RETURN COALESCE(known, configured);
END $$;

-- Keep already-invalid historical bindings visible to their owner. The
-- resolver ignores mismatches and fails if a paid route has no channel.
ALTER TABLE payment_method_assets ADD CONSTRAINT payment_asset_method_pair UNIQUE (payment_method_id,id);
ALTER TABLE project_payment_methods ADD CONSTRAINT binding_asset_method
    FOREIGN KEY (payment_method_id,asset_id) REFERENCES payment_method_assets(payment_method_id,id) NOT VALID;

LOCK TABLE request_logs IN ACCESS EXCLUSIVE MODE;
DROP VIEW settlement_review;
ALTER TABLE request_logs
    DROP CONSTRAINT request_logs_outbound_route_id_fkey,
    ADD FOREIGN KEY (outbound_route_id) REFERENCES routes(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS reported_route_id UUID,
    ADD COLUMN IF NOT EXISTS submitted_evidence JSONB,
    ADD COLUMN legacy_claim JSONB,
    ADD COLUMN pre_capture BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE request_logs SET reported_route_id = COALESCE(reported_route_id, outbound_route_id),
    pre_capture = submitted_evidence IS NULL;

ALTER TABLE request_logs
    DROP CONSTRAINT valid_settlement_state,
    DROP CONSTRAINT receipt_before_revenue,
    ADD CONSTRAINT valid_settlement_state CHECK (settlement_state IN
        ('legacy','not_required','required','skipped','proof','unknown','confirmed','duplicate','conflict')),
    ADD CONSTRAINT receipt_before_revenue CHECK (
        (settlement_state <> 'confirmed' AND settlement_usd IS NULL)
        OR (settlement_state = 'confirmed' AND COALESCE(
            payment_required AND payment_completed AND payment_completed_at IS NOT NULL
            AND payment_channel_id IS NOT NULL AND payment_channel_asset_id IS NOT NULL
            AND settlement_usd > 0 AND settlement_usd < 'Infinity'::numeric
            AND ((pre_capture AND submitted_evidence IS NULL AND NOT (settlement ? 'decimals')) OR
                (jsonb_typeof(settlement->'decimals')='number'
                AND settlement->>'decimals' ~ '^[0-9]{1,3}$'
                AND (settlement->>'decimals')::integer BETWEEN 0 AND 255))
            AND settlement->>'network' ~ '^eip155:[1-9][0-9]{0,31}$'
            AND settlement->>'reference' ~ '^0x[0-9a-f]{64}$'
            AND settlement->>'asset' ~ '^0x[0-9a-f]{40}$'
            AND settlement->>'recipient' ~ '^0x[0-9a-f]{40}$'
            AND settlement->>'amount' ~ '^[1-9][0-9]{0,77}$', FALSE))
    );

CREATE VIEW settlement_review AS
SELECT id, project_id, request_id, created_at, settlement_state, upstream_status_code,
       final_status_code, settlement, settlement_usd, reported_route_id, submitted_evidence, legacy_claim,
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
      (legacy_claim IS NOT NULL OR payment_completed OR payment_completed_at IS NOT NULL OR amount_usd IS NOT NULL OR status = 'payment_completed'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
LOCK TABLE request_logs IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM request_logs WHERE submitted_evidence IS NOT NULL OR legacy_claim IS NOT NULL
        OR reported_route_id IS DISTINCT FROM outbound_route_id OR settlement_state = 'proof') THEN
        RAISE EXCEPTION 'Cannot remove captured settlement evidence or historical route identities';
    END IF;
END $$;
DROP VIEW settlement_review;
ALTER TABLE request_logs
    DROP CONSTRAINT request_logs_outbound_route_id_fkey,
    ADD FOREIGN KEY (outbound_route_id) REFERENCES routes(id),
    DROP CONSTRAINT valid_settlement_state, DROP CONSTRAINT receipt_before_revenue,
    DROP COLUMN reported_route_id, DROP COLUMN submitted_evidence,
    DROP COLUMN pre_capture, DROP COLUMN legacy_claim,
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
ALTER TABLE project_payment_methods DROP CONSTRAINT binding_asset_method;
ALTER TABLE payment_method_assets DROP CONSTRAINT payment_asset_method_pair;
DROP FUNCTION billing_network(TEXT, TEXT, JSONB);
-- +goose StatementEnd
