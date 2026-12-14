-- +goose Up
-- +goose StatementBegin
-- The Tempo SDK accepts exactly 20 bytes of hex with or without a prefix.
-- Normalize stored bindings only. Receipts retain their canonical form.
CREATE FUNCTION billing_address(protocol TEXT, configured TEXT)
RETURNS TEXT LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT CASE
        WHEN protocol = 'mpp' AND lower(configured) ~ '^[0-9a-f]{40}$'
            THEN '0x' || lower(configured)
        ELSE lower(configured)
    END
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION billing_address(TEXT,TEXT);
