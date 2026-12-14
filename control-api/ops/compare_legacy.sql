-- Read-only comparison. Bind the project UUID, independent request links
-- and verified single-transfer receipts as described in the accounting guide.
WITH links AS (
    SELECT request_id, network, lower(reference) AS reference,
           count(*) OVER (PARTITION BY request_id) AS request_count,
           count(*) OVER (PARTITION BY network, lower(reference)) AS transfer_count
    FROM jsonb_to_recordset($2::jsonb) AS link(request_id text, network text, reference text)
), receipts AS (
    SELECT network, lower(reference) AS reference, amount, lower(asset) AS asset, lower(recipient) AS recipient,
           count(*) OVER (PARTITION BY network, lower(reference)) AS receipt_count
    FROM jsonb_to_recordset($3::jsonb) AS r(network text, reference text, amount text, asset text, recipient text)
)
SELECT DISTINCT log.request_id,
       CASE
           WHEN link.request_id IS NULL THEN 'missing_link'
           WHEN link.request_count <> 1 OR link.transfer_count <> 1 OR receipt.receipt_count > 1 THEN 'ambiguous'
           WHEN receipt.reference IS NULL THEN 'missing_receipt'
           WHEN receipt.reference !~ '^0x[0-9a-f]{64}$' OR receipt.reference ~ '^0x0+$'
               OR receipt.amount IS NULL OR receipt.amount !~ '^[1-9][0-9]{0,77}$' THEN 'invalid_receipt'
           WHEN recognized.id IS NOT NULL AND
               (recognized.project_id <> log.project_id OR
                recognized.settlement->>'amount' IS DISTINCT FROM receipt.amount OR
                recognized.settlement->>'asset' IS DISTINCT FROM receipt.asset OR
                recognized.settlement->>'recipient' IS DISTINCT FROM receipt.recipient)
               THEN 'recognized_conflict'
           WHEN recognized.id IS NOT NULL THEN 'already_recognized'
           WHEN asset.id IS NULL
               OR billing_address(method.protocol, asset.contract_address) IS DISTINCT FROM receipt.asset
               OR receipt.asset IS NULL OR receipt.recipient IS NULL
               OR NOT EXISTS (
                   SELECT 1 FROM project_payment_methods binding
                   WHERE binding.project_id = log.project_id AND binding.payment_method_id = method.id
                       AND binding.asset_id = asset.id AND billing_address(method.protocol, binding.payout_address) = receipt.recipient
                       AND billing_network(method.protocol, method.caip2_chain_id, binding.config) = link.network
               ) THEN 'asset_or_recipient_mismatch'
           WHEN asset.decimals NOT BETWEEN 0 AND 255 OR log.amount_usd IS NULL THEN 'missing_denomination'
           WHEN log.amount_usd * power(10::numeric, asset.decimals) <> receipt.amount::numeric THEN 'amount_mismatch'
           ELSE 'matched'
       END AS comparison
FROM request_logs log
LEFT JOIN links link ON link.request_id = log.request_id
LEFT JOIN receipts receipt ON receipt.network = link.network AND receipt.reference = link.reference
LEFT JOIN payment_methods method ON method.id = log.payment_channel_id
LEFT JOIN payment_method_assets asset ON asset.id = log.payment_channel_asset_id AND asset.payment_method_id = method.id
LEFT JOIN request_logs recognized ON recognized.settlement_state = 'confirmed'
     AND recognized.settlement->>'network' = link.network AND recognized.settlement->>'reference' = link.reference
WHERE log.project_id = $1::uuid AND log.settlement_state = 'legacy'
  AND (log.payment_completed OR log.payment_completed_at IS NOT NULL OR log.amount_usd IS NOT NULL OR log.status = 'payment_completed')
ORDER BY log.request_id;
