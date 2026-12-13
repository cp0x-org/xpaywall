package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const (
	amountUSDField   = "amount_usd"
	absentStatus     = "absent"
	noUpstream       = "no upstream"
	moderatoNetwork  = "eip155:42431"
	mainTempoNetwork = "eip155:4217"
	stateField       = "settlement_state"
	receiptField     = "settlement"
	completedField   = "payment_completed"
	completedAt      = "payment_completed_at"
	denomination     = "decimals"
	statusField      = "status"
)

func transferRef() string {
	return "0x" + strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
}

func postResult(t *testing.T, h *Handler, req map[string]any) int {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	out := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(out)
	c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/request-logs", bytes.NewReader(data))
	h.CreateRequestLog(c)
	return out.Code
}

func TestNoRepricingAfterResolution(t *testing.T) {
	for _, mode := range []string{"missing", "changed", "current"} {
		t.Run(mode, func(t *testing.T) {
			h, tx, f := billingTx(t)
			row := f.attempt(transferRef())
			if mode == "missing" {
				delete(row[receiptField].(map[string]any), denomination)
			}
			if mode == "changed" {
				if _, err := tx.Exec(t.Context(), "UPDATE payment_method_assets SET decimals=2 WHERE id=$1", f.asset); err != nil {
					t.Fatal(err)
				}
			}
			stored := postLog(t, h, row)
			if mode == "current" {
				if stored[stateField] != confirmedState {
					t.Fatal("valid binding lost")
				}
				assertBilling(t, tx, f, 1, 0.000123)
			} else {
				if stored[stateField] != unknownState {
					t.Fatalf("denomination mismatch counted: %v", stored[stateField])
				}
				assertBilling(t, tx, f, 1, 0)
			}
		})
	}
}

func TestDelayedOrRetriedAfterRouteDeletion(t *testing.T) {
	for _, first := range []bool{false, true} {
		h, tx, f := billingTx(t)
		row := f.attempt(transferRef())
		outcome := unknownState
		if first {
			if postLog(t, h, row)[stateField] != confirmedState {
				t.Fatal("missing initial confirmation")
			}
			outcome = confirmedState
		}
		if err := h.q.NullifyRouteInRequestLogs(t.Context(), &f.route); err != nil {
			t.Fatal(err)
		}
		if err := h.q.DeleteOutboundRoute(t.Context(), f.route); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			data := postLog(t, h, row)
			if data[stateField] != outcome || data["reported_route_id"] != f.route.String() || data["outbound_route_id"] != nil {
				t.Fatalf("route identity lost on retry: %v", data[stateField])
			}
		}
		row["outbound_route_id"] = nil
		if postResult(t, h, row) != http.StatusConflict {
			t.Fatal("missing route accepted as replay")
		}
		if !first {
			assertBilling(t, tx, f, 1, 0)
		}
	}
}

func TestSubmissionIdentity(t *testing.T) {
	for _, field := range []string{completedField, completedAt, stateField, statusField, "missing time", "changed time"} {
		t.Run(field, func(t *testing.T) {
			h, _, f := billingTx(t)
			row := f.attempt(transferRef())
			if field == "missing time" {
				delete(row, completedAt)
			}
			postLog(t, h, row)
			switch field {
			case completedField:
				row[completedField] = false
			case completedAt:
				delete(row, completedAt)
			case stateField:
				row[stateField] = unknownState
			case statusField:
				row[statusField] = "failed"
			default:
				row[completedAt] = time.Now().UTC().Add(time.Second)
			}
			if code := postResult(t, h, row); code != http.StatusConflict {
				t.Fatalf("changed %s returned %d", field, code)
			}
		})
	}
}

func TestInconsistentNonPaymentIsReviewable(t *testing.T) {
	for _, state := range []string{"skipped", "required", "not_required", "proof"} {
		for _, indicator := range []string{completedField, completedAt, statusField, amountUSDField} {
			h, tx, f := billingTx(t)
			row := f.attempt(transferRef())
			delete(row, receiptField)
			row[stateField] = state
			row[completedField] = indicator == completedField
			if indicator != completedAt {
				delete(row, completedAt)
			}
			if indicator == statusField {
				row[statusField] = completedField
			}
			if indicator != amountUSDField {
				delete(row, amountUSDField)
			}
			if postLog(t, h, row)[stateField] != unknownState {
				t.Errorf("contradiction ignored for %s %s", state, indicator)
			}
			assertBilling(t, tx, f, 1, 0)
		}
	}
}

func assertRecentStatus(t *testing.T, h *Handler, f billingFixture, mode string) {
	t.Helper()
	rows, err := h.q.GetRecentRequestsForDashboardByProject(t.Context(), f.project)
	if err != nil || len(rows) != 1 {
		t.Fatalf("recent request missing: %v", err)
	}
	r := rows[0]
	item := toRecentItem(r.ID, r.Path, r.Method, r.CreatedAt, r.StatusCode, r.PaymentChannel, r.AmountUsd)
	if mode == noUpstream {
		if item.StatusCode == nil || *item.StatusCode != 200 {
			t.Fatal("observed status lost")
		}
	} else if item.StatusCode != nil {
		t.Errorf("invented final status %d for %s", *item.StatusCode, mode)
	}
}

func TestRecentDeliveryDoesNotFollowPayment(t *testing.T) {
	for _, mode := range []string{legacyState, confirmedState, absentStatus, noUpstream} {
		h, tx, f := billingTx(t)
		row := f.attempt(transferRef())
		if mode == legacyState {
			delete(row, receiptField)
			delete(row, stateField)
		}
		delete(row, "final_status_code")
		row["upstream_status_code"] = 503
		if mode == absentStatus || mode == noUpstream {
			delete(row, "upstream_status_code")
		}
		if mode == noUpstream {
			row["final_status_code"] = 200
		}
		postLog(t, h, row)
		assertRecentStatus(t, h, f, mode)
		if mode == absentStatus || mode == noUpstream {
			var reason string
			if err := tx.QueryRow(t.Context(), "SELECT reason FROM settlement_review WHERE project_id=$1", f.project).Scan(&reason); err != nil || reason != "delivery_unknown" {
				t.Fatalf("missing outcome was %q: %v", reason, err)
			}
		}
	}
}

func TestTempoNetworkFollowsProject(t *testing.T) {
	for _, tc := range []struct{ config, chain, want string }{
		{`{"rpc_url":"https://rpc.moderato.tempo.xyz"}`, moderatoNetwork, confirmedState},
		{`{"rpc_url":"https://rpc.moderato.tempo.xyz"}`, mainTempoNetwork, unknownState},
		{`{"rpc_url":"https://custom.invalid","network":"eip155:42431"}`, moderatoNetwork, confirmedState},
		{`{"rpc_url":"https://custom.invalid"}`, mainTempoNetwork, unknownState},
		{`{"rpc_url":"https://rpc.tempo.xyz","network":"eip155:42431"}`, moderatoNetwork, unknownState},
		{`{}`, mainTempoNetwork, confirmedState},
	} {
		h, tx, f := billingTx(t)
		if _, err := tx.Exec(t.Context(), "UPDATE payment_methods SET caip2_chain_id=NULL,method='tempo',protocol='mpp',scheme='charge' WHERE id=$1", f.method); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), "UPDATE project_payment_methods SET scheme='charge',config=$1 WHERE project_id=$2", tc.config, f.project); err != nil {
			t.Fatal(err)
		}
		row := f.attempt(transferRef())
		r := row[receiptField].(map[string]any)
		r[protocolField] = "mpp"
		r[schemeField] = "charge"
		r[networkField] = tc.chain
		if actual := postLog(t, h, row)[stateField]; actual != tc.want {
			t.Errorf("got %v for requested %s want %s", actual, tc.chain, tc.want)
		}
	}
}

func TestRollbackLocksBeforeInspectingRows(t *testing.T) {
	data, err := os.ReadFile("../../../migrations/00015_settlement_evidence.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, down, found := strings.Cut(string(data), "-- +goose Down")
	guard := strings.Index(down, "IF EXISTS")
	lock := strings.Index(down, "LOCK TABLE request_logs IN ACCESS EXCLUSIVE MODE")
	if !found || guard < 0 || lock < 0 || lock > guard {
		t.Fatal("rollback can race the first confirmation")
	}
}
