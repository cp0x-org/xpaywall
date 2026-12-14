-- name: ValidProjectNetwork :one
SELECT (m.protocol <> 'mpp' OR
        billing_network(m.protocol, m.caip2_chain_id, @settings::jsonb) IS NOT NULL)::boolean AS valid
FROM payment_methods m WHERE m.id = @method_id;

-- name: LookupBillingAsset :one
SELECT a.decimals
FROM project_payment_methods ppm
JOIN routes r ON r.project_id = ppm.project_id
JOIN payment_methods m ON m.id = ppm.payment_method_id
JOIN payment_method_assets a ON a.id = ppm.asset_id AND a.payment_method_id = m.id
WHERE ppm.project_id = @project_id AND r.id = @route_id AND NOT r.free
  AND m.id = @method_id AND a.id = @asset_id AND m.protocol = @protocol
  AND billing_network(m.protocol, m.caip2_chain_id, ppm.config) = @network::text
  AND billing_address(m.protocol, a.contract_address) = @asset::text
  AND billing_address(m.protocol, ppm.payout_address) = @recipient::text
  AND LOWER(ppm.scheme) = @scheme::text;

-- name: FindConfirmedTransfer :one
SELECT * FROM request_logs
WHERE settlement_state = 'confirmed'
  AND settlement->>'network' = @network::text
  AND settlement->>'reference' = @tx_reference::text;

-- name: ListSettlementReview :many
SELECT * FROM settlement_review
WHERE project_id = @project_id
ORDER BY created_at DESC, id DESC
LIMIT @page_size OFFSET @skip_rows;
