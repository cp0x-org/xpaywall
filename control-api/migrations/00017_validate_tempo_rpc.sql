-- +goose Up
-- +goose StatementBegin
-- Reuse the chain and network rules installed at version 16. Check the
-- entire endpoint before treating a familiar hostname as a known chain.
ALTER FUNCTION billing_network(TEXT,TEXT,JSONB) RENAME TO billing_network_v16;
CREATE OR REPLACE FUNCTION billing_network(protocol TEXT, method_chain TEXT, settings JSONB)
RETURNS TEXT LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE
    endpoint TEXT := lower(COALESCE(settings->>'rpc_url',''));
    parts TEXT[];
BEGIN
    IF protocol = 'mpp' AND endpoint <> '' THEN
        parts := regexp_match(endpoint,
            '^https?://(?:[^/?#@[:space:]]+@)?(\[[0-9a-f:.]+\]|[^:/?#@[:space:]]+)(?::([0-9]{1,5}))?(?:[/?#][^[:space:]]*)?$');
        IF parts IS NULL OR parts[2]::integer NOT BETWEEN 1 AND 65535
            OR strpos(regexp_replace(endpoint, '%[0-9a-f]{2}', '', 'g'), '%') > 0 THEN
            RETURN NULL;
        END IF;
    END IF;
    RETURN billing_network_v16(protocol,method_chain,settings);
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP FUNCTION billing_network(TEXT,TEXT,JSONB);
ALTER FUNCTION billing_network_v16(TEXT,TEXT,JSONB) RENAME TO billing_network;
-- +goose StatementEnd
