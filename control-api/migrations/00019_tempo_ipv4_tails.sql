-- +goose Up
-- +goose StatementBegin
-- PostgreSQL inet accepts shortened IPv4 tails inside IPv6 addresses.
-- The gateway requires all four decimal octets, even in a scoped literal.
ALTER FUNCTION billing_network(TEXT,TEXT,JSONB) RENAME TO billing_network_v18;
CREATE OR REPLACE FUNCTION billing_network(protocol TEXT, method_chain TEXT, settings JSONB)
RETURNS TEXT LANGUAGE plpgsql IMMUTABLE AS $body$
DECLARE
    resolved TEXT := billing_network_v18(protocol, method_chain, settings);
    literal TEXT;
BEGIN
    IF protocol = 'mpp' AND resolved IS NOT NULL THEN
        literal := substring(lower(settings->>'rpc_url') FROM '^https?://(?:[^/?#]*@)?\[([0-9a-f:.]+)');
        IF strpos(literal,'.') > 0
            AND literal !~ ':(?:0|[1-9][0-9]{0,2})(?:\.(?:0|[1-9][0-9]{0,2})){3}$' THEN
            RETURN NULL;
        END IF;
    END IF;
    RETURN resolved;
END $body$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP FUNCTION billing_network(TEXT,TEXT,JSONB);
ALTER FUNCTION billing_network_v18(TEXT,TEXT,JSONB) RENAME TO billing_network;
-- +goose StatementEnd
