-- name: CreateRequestLog :one
INSERT INTO request_logs (
    id, project_id, reported_route_id, request_id, method, path,
    client_ip, user_agent, status,
    payment_required, payment_requested_at,
    payment_completed, payment_completed_at,
    payment_channel_id, payment_channel_asset_id,
    amount_usd,
    upstream_url, upstream_status_code, upstream_response_time_ms,
    final_status_code, error_type, error_message, settlement_state, settlement, settlement_usd,
    submitted_evidence, outbound_route_id
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9,
    $10, $11,
    $12, $13,
    $14, $15,
    $16,
    $17, $18, $19,
    $20, $21, $22, $23, $24, $25,
    $26, (SELECT id FROM routes WHERE id = $3 AND project_id = $2 FOR KEY SHARE)
)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: UpdateRequestLog :one
UPDATE request_logs
SET status                    = $2,
    outbound_route_id         = COALESCE((SELECT r.id FROM routes r WHERE r.id = sqlc.narg(outbound_route_id)::uuid AND r.project_id = request_logs.project_id FOR KEY SHARE), outbound_route_id),
    payment_required          = $3,
    payment_requested_at      = COALESCE($4, payment_requested_at),
    payment_completed         = $5,
    payment_completed_at      = COALESCE($6, payment_completed_at),
    payment_channel_id        = COALESCE($7, payment_channel_id),
    payment_channel_asset_id  = COALESCE($8, payment_channel_asset_id),
    amount_usd                = COALESCE($9, amount_usd),
    upstream_url              = COALESCE($10, upstream_url),
    upstream_status_code      = COALESCE($11, upstream_status_code),
    upstream_response_time_ms = COALESCE($12, upstream_response_time_ms),
    final_status_code         = COALESCE($13, final_status_code),
    error_type                = COALESCE($14, error_type),
    error_message             = COALESCE($15, error_message),
    legacy_claim              = COALESCE(sqlc.narg(legacy_claim)::jsonb, legacy_claim, sqlc.narg(legacy_flag)::jsonb),
    updated_at                = CURRENT_TIMESTAMP
WHERE request_logs.id = $1 AND settlement_state = 'legacy'
RETURNING *;

-- name: GetRequestLog :one
SELECT * FROM request_logs WHERE id = $1;

-- name: GetRequestLogByRequestID :one
SELECT * FROM request_logs WHERE request_id = $1;

-- name: ListRequestLogs :many
SELECT * FROM request_logs
ORDER BY created_at DESC
LIMIT $1 OFFSET $2;

-- name: ListRequestLogsByProject :many
SELECT * FROM request_logs
WHERE project_id = $1
ORDER BY created_at DESC
LIMIT $2 OFFSET $3;

-- name: ListRequestLogsByOwner :many
SELECT rl.* FROM request_logs rl
JOIN projects p ON p.id = rl.project_id
WHERE p.owner_user_id = $1
ORDER BY rl.created_at DESC
LIMIT $2 OFFSET $3;

-- name: GetRecentRequestsForDashboard :many
SELECT
    rl.id,
    rl.path,
    rl.method,
    rl.created_at,
    rl.final_status_code      AS status_code,
    pm.protocol               AS payment_channel,
    rl.amount_usd
FROM request_accounting rl
LEFT JOIN payment_methods pm ON pm.id = rl.payment_channel_id
ORDER BY rl.created_at DESC
LIMIT 5;

-- name: GetRecentRequestsForDashboardByProject :many
SELECT
    rl.id,
    rl.path,
    rl.method,
    rl.created_at,
    rl.final_status_code      AS status_code,
    pm.protocol               AS payment_channel,
    rl.amount_usd
FROM request_accounting rl
LEFT JOIN payment_methods pm ON pm.id = rl.payment_channel_id
WHERE rl.project_id = $1
ORDER BY rl.created_at DESC
LIMIT 5;

-- name: GetRecentRequestsForDashboardByOwner :many
SELECT
    rl.id,
    rl.path,
    rl.method,
    rl.created_at,
    rl.final_status_code      AS status_code,
    pm.protocol               AS payment_channel,
    rl.amount_usd
FROM request_accounting rl
JOIN projects p ON p.id = rl.project_id
LEFT JOIN payment_methods pm ON pm.id = rl.payment_channel_id
WHERE p.owner_user_id = $1
ORDER BY rl.created_at DESC
LIMIT 5;

-- name: CreateRequestEvent :one
INSERT INTO request_events (id, request_log_id, event_type, metadata)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListRequestEventsByLog :many
SELECT * FROM request_events
WHERE request_log_id = $1
ORDER BY created_at ASC;
