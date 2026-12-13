-- +goose Up
-- +goose StatementBegin
ALTER FUNCTION billing_network(TEXT,TEXT,JSONB) RENAME TO billing_network_v17;
CREATE OR REPLACE FUNCTION billing_network(protocol TEXT, method_chain TEXT, settings JSONB)
RETURNS TEXT LANGUAGE plpgsql IMMUTABLE AS $body$
DECLARE
    endpoint TEXT := lower(COALESCE(settings->>'rpc_url',''));
    parts TEXT[];
    hostname TEXT;
    literal TEXT;
BEGIN
    IF protocol <> 'mpp' OR endpoint = '' THEN
        RETURN billing_network_v16(protocol, method_chain, settings);
    END IF;
    IF jsonb_typeof(settings->'rpc_url') <> 'string'
        OR endpoint ~ '[[:space:][:cntrl:]]'
        OR strpos(regexp_replace(endpoint, '%[0-9a-f]{2}', '', 'g'), '%') > 0 THEN
        RETURN NULL;
    END IF;

    -- Split at the last userinfo delimiter. Neither a path nor userinfo
    -- may select the network. The optional port has its own capture.
    parts := regexp_match(endpoint,
        $authority$^https?://(?:[a-z0-9._~!$&'()*+,;=:%@-]*@)?(\[[^\[\]]+\]|[^\[\]:/?#@]+)(?::([0-9]{1,5}))?(?:[/?#].*)?$$authority$);
    IF parts IS NULL OR parts[2]::integer NOT BETWEEN 1 AND 65535 THEN
        RETURN NULL;
    END IF;
    hostname := parts[1];
    IF left(hostname, 1) = '[' THEN
        -- inet validates the address itself, including IPv4-mapped IPv6.
        -- Go decodes an escaped zone after parsing the address.
        IF hostname !~ $ipv6$^\[[0-9a-f:.]+(?:%25(?:[a-z0-9._~-]|%2[0-245-9a-e]|%3[0-9a-e]|%4[1-9a-f]|%5[0-9abdf]|%6[1-9a-f]|%7[0-9ae])+)?\]$$ipv6$ THEN
            RETURN NULL;
        END IF;
        literal := split_part(trim(both '[]' FROM hostname), '%25', 1);
        BEGIN
            IF family(literal::inet) <> 6 THEN RETURN NULL; END IF;
        EXCEPTION WHEN invalid_text_representation THEN
            RETURN NULL;
        END;
    ELSIF hostname !~ $name$^(?:[a-z0-9._~!$&'()*+,;=-]|%25|%[89a-f][0-9a-f]|[^\x01-\x7f])+$$name$ THEN
        RETURN NULL;
    END IF;

    -- Preserve the original binding. Only pass the host to the existing
    -- chain selector so it cannot reinterpret delimiters in userinfo.
    RETURN billing_network_v16(protocol, method_chain,
        jsonb_set(settings, '{rpc_url}', to_jsonb('https://' || hostname)));
END $body$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP FUNCTION billing_network(TEXT,TEXT,JSONB);
ALTER FUNCTION billing_network_v17(TEXT,TEXT,JSONB) RENAME TO billing_network;
-- +goose StatementEnd
