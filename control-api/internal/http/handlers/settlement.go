package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	postgres "github.com/cp0x-org/xpaywall/control-api/internal/storage/postgres/generated"
)

const (
	confirmedState = "confirmed"
	legacyState    = "legacy"
	unknownState   = "unknown"
)

type transferReceipt struct {
	Protocol  string `json:"protocol"`
	Scheme    string `json:"scheme"`
	Network   string `json:"network"`
	Reference string `json:"reference"`
	Asset     string `json:"asset"`
	Recipient string `json:"recipient"`
	Amount    string `json:"amount"`
}

var (
	networkID          = regexp.MustCompile(`^eip155:[1-9]\d{0,31}$`)
	transferID         = regexp.MustCompile(`^0x[0-9a-f]{64}$`)
	contractID         = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
	baseUnits          = regexp.MustCompile(`^[1-9]\d{0,77}$`)
	errAttemptConflict = errors.New("request identity already used for another attempt")
)

func (r *transferReceipt) valid() bool {
	supported := (r.Protocol == "x402" && (r.Scheme == "exact" || r.Scheme == "upto")) ||
		(r.Protocol == "mpp" && r.Scheme == "charge")
	return supported && networkID.MatchString(r.Network) && transferID.MatchString(r.Reference) &&
		contractID.MatchString(r.Asset) && contractID.MatchString(r.Recipient) && baseUnits.MatchString(r.Amount) &&
		strings.Trim(r.Reference, "0x") != "" && strings.Trim(r.Asset, "0x") != "" && strings.Trim(r.Recipient, "0x") != ""
}

func normalized(r *transferReceipt) *transferReceipt {
	if r == nil {
		return nil
	}
	receipt := *r
	receipt.Asset = strings.ToLower(receipt.Asset)
	receipt.Recipient = strings.ToLower(receipt.Recipient)
	receipt.Reference = strings.ToLower(receipt.Reference)
	return &receipt
}

func decodeReceipt(data []byte) *transferReceipt {
	if len(data) == 0 {
		return nil
	}
	var r transferReceipt
	if json.Unmarshal(data, &r) != nil {
		return nil
	}
	return &r
}

func hasConfirmation(req *createRequestLogRequest) bool {
	return req.SettlementState == confirmedState && req.PaymentRequired && req.PaymentCompleted &&
		req.PaymentCompletedAt != nil && !req.PaymentCompletedAt.IsZero() && req.PaymentChannelID != nil &&
		req.PaymentChannelAssetID != nil && req.OutboundRouteID != nil
}

func (h *Handler) bindReceipt(ctx context.Context, req *createRequestLogRequest, args *postgres.CreateRequestLogParams) error {
	state := req.SettlementState
	if state == "" && req.Settlement == nil {
		args.SettlementState = legacyState
		return nil
	}
	// A gateway's display amount and old completion flag are never evidence.
	args.PaymentCompleted = false
	args.PaymentCompletedAt = pgtype.Timestamp{}
	args.AmountUsd = pgtype.Numeric{}
	args.SettlementState = unknownState
	if req.Settlement == nil {
		switch state {
		case "required", "skipped", "not_required":
			if !req.PaymentCompleted {
				args.SettlementState = state
			}
		}
		return nil
	}
	receipt := normalized(req.Settlement)
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	args.Settlement = data
	if !hasConfirmation(req) || !receipt.valid() {
		return nil
	}
	const decimalBase = 10
	units, ok := new(big.Int).SetString(receipt.Amount, decimalBase)
	if !ok || units.BitLen() > 256 {
		return nil
	}
	decimals, err := h.q.LookupBillingAsset(ctx, postgres.LookupBillingAssetParams{
		ProjectID: req.ProjectID, RouteID: *req.OutboundRouteID, MethodID: *req.PaymentChannelID, AssetID: *req.PaymentChannelAssetID,
		Protocol: receipt.Protocol, Network: receipt.Network, Asset: receipt.Asset, Recipient: receipt.Recipient, Scheme: receipt.Scheme,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if decimals < 0 || decimals > 255 {
		return nil
	}
	args.SettlementState = confirmedState
	args.PaymentCompleted = true
	args.PaymentCompletedAt = timePtrToPgTimestamp(req.PaymentCompletedAt)
	args.SettlementUsd = pgtype.Numeric{Int: units, Exp: -decimals, Valid: true}
	return nil
}

func sameID(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameReceipt(row *postgres.RequestLog, p *postgres.CreateRequestLogParams) bool {
	a, b := decodeReceipt(row.Settlement), decodeReceipt(p.Settlement)
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func sameAttempt(existing *postgres.RequestLog, p *postgres.CreateRequestLogParams) bool {
	return existing.ID == p.ID && existing.ProjectID == p.ProjectID && sameID(existing.OutboundRouteID, p.OutboundRouteID) &&
		existing.Method == p.Method && existing.Path == p.Path && existing.FinalStatusCode == p.FinalStatusCode &&
		existing.UpstreamStatusCode == p.UpstreamStatusCode && sameReceipt(existing, p) &&
		sameID(existing.PaymentChannelID, p.PaymentChannelID) && sameID(existing.PaymentChannelAssetID, p.PaymentChannelAssetID) &&
		existing.PaymentRequired == p.PaymentRequired
}

// insertAttempt uses the unique index as the arbiter for competing writers.
// A second query runs after the winning transaction has committed, so its
// receipt is visible even when the two inserts started concurrently.
func (h *Handler) insertAttempt(ctx context.Context, p *postgres.CreateRequestLogParams) (postgres.RequestLog, error) {
	row, err := h.q.CreateRequestLog(ctx, *p)
	if !errors.Is(err, pgx.ErrNoRows) {
		return row, err
	}
	existing, err := h.q.GetRequestLogByRequestID(ctx, p.RequestID)
	if err == nil {
		if sameAttempt(&existing, p) {
			return existing, nil
		}
		return row, errAttemptConflict
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return row, err
	}
	receipt := decodeReceipt(p.Settlement)
	if p.SettlementState != confirmedState || receipt == nil {
		return row, errAttemptConflict
	}
	winner, err := h.q.FindConfirmedTransfer(ctx, postgres.FindConfirmedTransferParams{
		Network: receipt.Network, TxReference: receipt.Reference,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, errAttemptConflict
	}
	if err != nil {
		return row, err
	}
	p.SettlementState = "conflict"
	if winner.ProjectID == p.ProjectID && sameReceipt(&winner, p) && sameID(winner.PaymentChannelID, p.PaymentChannelID) &&
		sameID(winner.PaymentChannelAssetID, p.PaymentChannelAssetID) {
		p.SettlementState = "duplicate"
	}
	p.PaymentCompleted = false
	p.PaymentCompletedAt = pgtype.Timestamp{}
	p.SettlementUsd = pgtype.Numeric{}
	row, err = h.q.CreateRequestLog(ctx, *p)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, errAttemptConflict
	}
	return row, err
}

func completionTime(row *postgres.RequestLog) *time.Time {
	if row.SettlementState != confirmedState {
		return nil
	}
	return pgTimestampToPtr(row.PaymentCompletedAt)
}
