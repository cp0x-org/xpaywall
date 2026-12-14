package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	postgres "github.com/cp0x-org/xpaywall/control-api/internal/storage/postgres/generated"
)

const (
	duplicateState = "duplicate"
	conflictState  = "conflict"
	paidStatus     = "payment_completed"
	confirmedState = "confirmed"
	legacyState    = "legacy"
	unknownState   = "unknown"
	proofState     = "proof"
	protocolX402   = "x402"
	schemeUpto     = "upto"
	decimalBase    = 10
)

type transferReceipt struct {
	Protocol  string `json:"protocol"`
	Scheme    string `json:"scheme"`
	Network   string `json:"network"`
	Reference string `json:"reference"`
	Asset     string `json:"asset"`
	Recipient string `json:"recipient"`
	Amount    string `json:"amount"`
	Decimals  *int32 `json:"decimals,omitempty"`
}

var (
	networkID          = regexp.MustCompile(`^eip155:[1-9]\d{0,31}$`)
	transferID         = regexp.MustCompile(`^0x[0-9a-f]{64}$`)
	contractID         = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
	baseUnits          = regexp.MustCompile(`^[1-9]\d{0,77}$`)
	errAttemptConflict = errors.New("request identity already used for another attempt")
)

func (r *transferReceipt) valid() bool {
	supported := (r.Protocol == protocolX402 && (r.Scheme == "exact" || r.Scheme == schemeUpto)) ||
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

// settlementReport preserves the facilitator's unverified account of a
// transfer separately from recognized receipts. Only public payment fields
// are retained, never credentials, arbitrary headers or response bodies.
type settlementReport struct {
	Protocol        string `json:"protocol"`
	Scheme          string `json:"scheme"`
	Network         string `json:"network"`
	Reference       string `json:"reference"`
	Asset           string `json:"asset"`
	Recipient       string `json:"recipient"`
	Amount          string `json:"amount,omitempty"`
	InvalidAmount   bool   `json:"invalid_amount,omitempty"`
	ExpectedNetwork string `json:"expected_network"`
	ExpectedAmount  string `json:"expected_amount"`
	QuotedAmount    string `json:"quoted_amount,omitempty"`
	Failed          bool   `json:"failed,omitempty"`
}

// A legacy PUT changes these fields, but cannot change the POST identity.
type legacyIdentity struct {
	Route    *uuid.UUID `json:"route_id,omitempty"`
	Required bool       `json:"required"`
	Channel  *uuid.UUID `json:"channel_id,omitempty"`
	Asset    *uuid.UUID `json:"asset_id,omitempty"`
	Upstream *int32     `json:"upstream,omitempty"`
	Final    *int32     `json:"final,omitempty"`
}

// Preserve the submitted claim even if the server later classifies a
// transfer as unknown, duplicate or conflicting. Times retain nanoseconds.
type submittedEvidence struct {
	Reported    *settlementReport `json:"reported_settlement,omitempty"`
	Identity    *legacyIdentity   `json:"identity,omitempty"`
	State       string            `json:"state"`
	Completed   bool              `json:"completed"`
	CompletedAt *time.Time        `json:"completed_at,omitempty"`
	RequestedAt *time.Time        `json:"requested_at,omitempty"`
	Status      string            `json:"status"`
	Amount      *string           `json:"amount_usd,omitempty"`
	ErrorType   *string           `json:"error_type,omitempty"`
}

func submitted(data []byte) *submittedEvidence {
	if len(data) == 0 {
		return nil
	}
	var evidence submittedEvidence
	if json.Unmarshal(data, &evidence) != nil {
		return nil
	}
	return &evidence
}

func utcInstant(in *time.Time) *time.Time {
	if in == nil {
		return nil
	}
	value := in.UTC()
	return &value
}

func (r *settlementReport) zeroUsage() bool {
	if r.Protocol != protocolX402 || r.Scheme != schemeUpto || r.Failed || r.InvalidAmount || r.Reference != "" ||
		r.ExpectedAmount != "0" || r.Amount != "0" || r.Network != r.ExpectedNetwork || !networkID.MatchString(r.Network) {
		return false
	}
	validAddress := func(value string) bool {
		v := strings.ToLower(value)
		return contractID.MatchString(v) && strings.Trim(v, "0x") != ""
	}
	if !validAddress(r.Asset) || !validAddress(r.Recipient) || !baseUnits.MatchString(r.QuotedAmount) {
		return false
	}
	limit, ok := new(big.Int).SetString(r.QuotedAmount, decimalBase)
	return ok && limit.BitLen() <= 256
}

func nonPaymentState(req *createRequestLogRequest) string {
	if req.Reported != nil && (req.SettlementState != proofState || !req.Reported.zeroUsage()) {
		return unknownState
	}
	if req.PaymentCompleted || req.PaymentCompletedAt != nil || req.Status == paidStatus || req.AmountUSD != nil {
		return unknownState
	}
	switch req.SettlementState {
	case "required", "skipped", proofState:
		if req.PaymentRequired {
			return req.SettlementState
		}
	case "not_required":
		if !req.PaymentRequired {
			return req.SettlementState
		}
	}
	return unknownState
}

func (h *Handler) bindReceipt(ctx context.Context, req *createRequestLogRequest, args *postgres.CreateRequestLogParams) error {
	var identity *legacyIdentity
	if req.SettlementState == "" && req.Settlement == nil && req.Reported == nil {
		identity = &legacyIdentity{Route: req.OutboundRouteID, Required: req.PaymentRequired, Channel: req.PaymentChannelID,
			Asset: req.PaymentChannelAssetID, Upstream: req.UpstreamStatusCode, Final: req.FinalStatusCode}
	}
	original, err := json.Marshal(submittedEvidence{
		Reported: req.Reported, Identity: identity,
		State: req.SettlementState, Completed: req.PaymentCompleted,
		CompletedAt: req.PaymentCompletedAt, RequestedAt: req.PaymentRequestedAt,
		Status: req.Status, Amount: req.AmountUSD, ErrorType: req.ErrorType,
	})
	if err != nil {
		return err
	}
	args.SubmittedEvidence = original
	state := req.SettlementState
	if state == "" && req.Settlement == nil && req.Reported == nil {
		args.SettlementState = legacyState
		return nil
	}
	// A gateway's display amount and old completion flag are never evidence.
	args.PaymentCompleted = false
	args.PaymentCompletedAt = pgtype.Timestamp{}
	args.AmountUsd = pgtype.Numeric{}
	args.SettlementState = unknownState
	if req.Settlement == nil {
		args.SettlementState = nonPaymentState(req)
		return nil
	}
	receipt := normalized(req.Settlement)
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	args.Settlement = data
	if req.Reported != nil || !hasConfirmation(req) || !receipt.valid() {
		return nil
	}
	return h.recognize(ctx, req, receipt, args)
}

func (h *Handler) recognize(ctx context.Context, req *createRequestLogRequest,
	receipt *transferReceipt, args *postgres.CreateRequestLogParams,
) error {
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
	if decimals < 0 || decimals > 255 || receipt.Decimals == nil || *receipt.Decimals != decimals {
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
	return reflect.DeepEqual(a, b)
}

func matchesTime(value pgtype.Timestamp, submittedAt *time.Time) bool {
	if !value.Valid || submittedAt == nil {
		return !value.Valid && submittedAt == nil
	}
	// PostgreSQL TIMESTAMP stores the original wall clock, without the
	// submitting offset. Compare the stored fields at database precision.
	reported := time.Date(submittedAt.Year(), submittedAt.Month(), submittedAt.Day(), submittedAt.Hour(),
		submittedAt.Minute(), submittedAt.Second(), submittedAt.Nanosecond(), time.UTC)
	return value.Time.UTC().Equal(reported.Truncate(time.Microsecond))
}

func matchesAmount(value pgtype.Numeric, claim *string) bool {
	if !value.Valid || claim == nil {
		return !value.Valid && claim == nil
	}
	stored := pgNumericToStringPtr(value)
	if stored == nil {
		return false
	}
	a, ok := new(big.Rat).SetString(*stored)
	b, valid := new(big.Rat).SetString(strings.TrimLeft(*claim, "$"))
	return ok && valid && a.Cmp(b) == 0
}

// Versions 14 and 15 retained only the final form of an attempt. Compare
// every surviving payment field, at the timestamp resolution of the DB.
// Neither a changed request nor a new receipt can replace that row.
func matchesOldClaim(row *postgres.RequestLog, claim *submittedEvidence) bool {
	if claim == nil || claim.Reported != nil || claim.Status != row.Status ||
		!matchesTime(row.PaymentRequestedAt, claim.RequestedAt) || row.ErrorType != ptrToPgText(claim.ErrorType) {
		return false
	}
	// Version 15 reclassified a confirmed POST by removing completion
	// evidence. The surviving receipt, request and channel IDs must match.
	if row.SettlementState == duplicateState || row.SettlementState == conflictState {
		return claim.State == confirmedState && claim.Completed && claim.CompletedAt != nil && !claim.CompletedAt.IsZero()
	}
	if claim.Completed != row.PaymentCompleted || !matchesTime(row.PaymentCompletedAt, claim.CompletedAt) {
		return false
	}
	if row.SettlementState == legacyState {
		return claim.State == "" && matchesAmount(row.AmountUsd, claim.Amount)
	}
	return claim.State == row.SettlementState
}

func sameRequest(existing *postgres.RequestLog, p *postgres.CreateRequestLogParams) bool {
	if existing.ID != p.ID || existing.RequestID != p.RequestID || existing.ProjectID != p.ProjectID ||
		existing.Method != p.Method || existing.Path != p.Path {
		return false
	}
	return sameID(existing.ReportedRouteID, p.ReportedRouteID) && sameReceipt(existing, p)
}

func sameAttempt(existing *postgres.RequestLog, p *postgres.CreateRequestLogParams) bool {
	if !sameRequest(existing, p) {
		return false
	}
	before, now := submitted(existing.SubmittedEvidence), submitted(p.SubmittedEvidence)
	if existing.PreCapture {
		if !matchesOldClaim(existing, now) {
			return false
		}
	} else {
		if before == nil || now == nil {
			return false
		}
		// Earlier capture versions kept these keys on the row only.
		if before.Identity == nil {
			now.Identity = nil
		}
		before.RequestedAt, before.CompletedAt = utcInstant(before.RequestedAt), utcInstant(before.CompletedAt)
		now.RequestedAt, now.CompletedAt = utcInstant(now.RequestedAt), utcInstant(now.CompletedAt)
		if !reflect.DeepEqual(before, now) {
			return false
		}
		if before.Identity != nil && existing.SettlementState == legacyState {
			return true
		}
	}
	return existing.FinalStatusCode == p.FinalStatusCode && existing.UpstreamStatusCode == p.UpstreamStatusCode &&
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
	return h.saveRepeat(ctx, p, receipt)
}

func (h *Handler) saveRepeat(ctx context.Context, p *postgres.CreateRequestLogParams,
	receipt *transferReceipt,
) (postgres.RequestLog, error) {
	var row postgres.RequestLog
	winner, err := h.q.FindConfirmedTransfer(ctx, postgres.FindConfirmedTransferParams{
		Network: receipt.Network, TxReference: receipt.Reference,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, errAttemptConflict
	}
	if err != nil {
		return row, err
	}
	p.SettlementState = conflictState
	if winner.ProjectID == p.ProjectID && sameReceipt(&winner, p) && sameID(winner.PaymentChannelID, p.PaymentChannelID) &&
		sameID(winner.PaymentChannelAssetID, p.PaymentChannelAssetID) {
		p.SettlementState = duplicateState
	}
	p.PaymentCompleted = false
	p.PaymentCompletedAt = pgtype.Timestamp{}
	p.SettlementUsd = pgtype.Numeric{}
	row, err = h.q.CreateRequestLog(ctx, *p)
	if errors.Is(err, pgx.ErrNoRows) {
		// An identical redelivery of the losing attempt may also be racing us.
		retry, readErr := h.q.GetRequestLogByRequestID(ctx, p.RequestID)
		if readErr == nil && sameAttempt(&retry, p) {
			return retry, nil
		}
		if readErr != nil && !errors.Is(readErr, pgx.ErrNoRows) {
			return row, readErr
		}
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
