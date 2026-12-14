package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cp0x-org/xpaywall/control-api/internal/http/handlers/gateway"
	postgres "github.com/cp0x-org/xpaywall/control-api/internal/storage/postgres/generated"
)

const (
	requestField        = "request_id"
	projectField        = "project_id"
	routeField          = "outbound_route_id"
	pricePath           = "/price"
	enabledField        = "enabled"
	settingsField       = "config"
	pathField           = "path"
	claimedReport       = "reported_settlement"
	disputedNetwork     = "eip155:2"
	expectedAmountField = "expected_amount"
	projectPath         = "/api/v1/project-payment-methods"
	setupTempo          = "UPDATE payment_methods SET protocol='mpp',method='tempo',scheme='charge',caip2_chain_id=NULL WHERE id=$1"
)

func ownBilling(t *testing.T, tx pgx.Tx, f billingFixture) uuid.UUID {
	t.Helper()
	owner := uuid.New()
	execBilling(t, tx, "INSERT INTO users(id,username) VALUES($1,$2)", owner, owner.String())
	execBilling(t, tx, "UPDATE projects SET owner_user_id=$1 WHERE id=$2", owner, f.project)
	return owner
}

func execBilling(t *testing.T, tx pgx.Tx, stmt string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func handleBilling(t *testing.T, caller uuid.UUID, method, path string, params gin.Params, body any, run gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	out := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(out)
	c.Request = httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(payload))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("user_id", caller)
	c.Params = params
	run(c)
	return out
}

func TestPaidRouteCannotLoseItsLastBinding(t *testing.T) {
	_, tx, f := billingTx(t)
	owner := ownBilling(t, tx, f)
	execBilling(t, tx, setupTempo, f.method)
	execBilling(t, tx, "UPDATE project_payment_methods SET scheme='charge' WHERE project_id=$1", f.project)
	execBilling(t, tx, "INSERT INTO project_routes_settings (id,project_id,base_url) VALUES ($1,$2,'https://upstream.invalid')", uuid.New(), f.project)
	api := gateway.New(postgres.New(tx))
	resolve := func() int {
		path := "/" + owner.String() + "/" + f.project.String() + pricePath
		return handleBilling(t, owner, http.MethodGet, path, gin.Params{{Key: pathField, Value: path}}, nil, api.ResolveRoute).Code
	}
	if got := resolve(); got != http.StatusOK {
		t.Fatalf("valid route returned %d", got)
	}
	execBilling(t, tx, "UPDATE project_payment_methods SET enabled=false WHERE project_id=$1", f.project)
	if got := resolve(); got != http.StatusInternalServerError {
		t.Errorf("missing channel returned %d", got)
	}
	execBilling(t, tx, "UPDATE routes SET free=true WHERE id=$1", f.route)
	if got := resolve(); got != http.StatusOK {
		t.Errorf("free route returned %d", got)
	}
}

func TestProjectRejectsAnotherMethodsAsset(t *testing.T) {
	h, tx, f := billingTx(t)
	owner := ownBilling(t, tx, f)
	other := setupBilling(t, tx)
	execBilling(t, tx, setupTempo, f.method)
	execBilling(t, tx, "DELETE FROM project_payment_methods WHERE project_id=$1", f.project)
	req := map[string]any{projectField: f.project, "payment_method_id": f.method, "asset_id": other.asset, "scheme": tempoChargeScheme,
		enabledField: true, "payout_address": billingMerchant, settingsField: map[string]string{}}
	out := handleBilling(t, owner, http.MethodPost, projectPath, nil, req, h.CreateProjectPaymentMethod)
	if out.Code != http.StatusBadRequest {
		t.Fatalf("mismatched asset returned %d", out.Code)
	}
	req["asset_id"] = f.asset
	if got := handleBilling(t, owner, http.MethodPost, projectPath, nil, req, h.CreateProjectPaymentMethod); got.Code != http.StatusCreated {
		t.Fatalf("correct binding returned %d", got.Code)
	}
}

func TestRetainedSettingsCheckedOnEnable(t *testing.T) {
	h, tx, f := billingTx(t)
	owner := ownBilling(t, tx, f)
	execBilling(t, tx, setupTempo, f.method)
	var id uuid.UUID
	err := tx.QueryRow(t.Context(), `UPDATE project_payment_methods SET enabled=false,scheme='charge',
 config='{"rpc_url":"https://custom.invalid"}' WHERE project_id=$1 RETURNING id`, f.project).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	send := func(body map[string]any) int {
		return handleBilling(t, owner, http.MethodPut, projectPath+"/"+id.String(), gin.Params{{Key: idField, Value: id.String()}}, body, h.UpdateProjectPaymentMethod).Code
	}
	if got := send(map[string]any{enabledField: true}); got != http.StatusBadRequest {
		t.Errorf("unresolved binding enabled, status %d", got)
	}
	if got := send(map[string]any{enabledField: true, settingsField: map[string]string{networkField: mainTempoNetwork}}); got != http.StatusOK {
		t.Fatalf("corrected binding: %d", got)
	}
}

func TestTempoNetworkMatchesSupportedRange(t *testing.T) {
	_, tx, _ := billingTx(t)
	for _, tc := range []struct {
		network, rpc string
		want         bool
	}{
		{moderatoNetwork, "", true}, {mainTempoNetwork, "", true}, {"eip155:1", "", false},
		{"eip155:1", "https://rpc.example.org", true}, {"eip155:9223372036854775808", "https://rpc.example.org", false},
		{"eip155:1024", "not a URL", false}, {moderatoNetwork, "https://rpc.tempo.xyz", false},
	} {
		var valid bool
		err := tx.QueryRow(t.Context(), `SELECT billing_network('mpp',NULL,jsonb_build_object('network',$1::text,'rpc_url',$2::text)) IS NOT NULL`,
			tc.network, tc.rpc).Scan(&valid)
		if err != nil || valid != tc.want {
			t.Errorf("bad network decision for %q via %q: %v", tc.network, tc.rpc, err)
		}
	}
}

func exceptionRow(t *testing.T, h *Handler, owner, project uuid.UUID) map[string]any {
	t.Helper()
	path := "/api/v1/request-logs/reconciliation?project_id=" + project.String()
	out := handleBilling(t, owner, http.MethodGet, path, nil, nil, h.ListSettlementReview)
	var rows []map[string]any
	if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &rows) != nil || len(rows) != 1 {
		t.Fatalf("exception list: %d entries, %d", len(rows), out.Code)
	}
	return rows[0]
}

const payRequiredField = "payment_required"
const initialStatus = "started"

func legacyStart(f billingFixture, id uuid.UUID, rid string) map[string]any {
	return map[string]any{idField: id, requestField: rid, projectField: f.project, routeField: f.route,
		"method": http.MethodGet, pathField: pricePath, statusField: initialStatus}
}

func TestLegacyUpdateKeepsTheOriginalSubmission(t *testing.T) {
	h, tx, f := billingTx(t)
	owner := ownBilling(t, tx, f)
	id := uuid.New()
	first := legacyStart(f, id, uuid.NewString())
	postLog(t, h, first)
	claim := f.attempt(transferRef())
	delete(claim, receiptField)
	delete(claim, stateField)
	out := handleBilling(t, owner, http.MethodPut, "/logs/"+id.String(), gin.Params{{Key: idField, Value: id.String()}}, claim, h.UpdateRequestLog)
	if out.Code != http.StatusOK {
		t.Fatal(out.Code)
	}
	for _, step := range []string{"proxying", "completed"} {
		status := map[string]any{statusField: step, payRequiredField: true, completedField: true}
		resp := handleBilling(t, owner, http.MethodPut, "/logs/"+id.String(), gin.Params{{Key: idField, Value: id.String()}}, status, h.UpdateRequestLog)
		if resp.Code != http.StatusOK {
			t.Fatalf("delivery update %d", resp.Code)
		}
	}
	row := exceptionRow(t, h, owner, f.project)
	before, _ := row["submitted"].(map[string]any)
	after, _ := row["legacy_claim"].(map[string]any)
	identity, _ := after["identity"].(map[string]any)
	if after["completed_at"] == nil || identity["asset_id"] != f.asset.String() || identity["channel_id"] != f.method.String() {
		t.Error("delivery update erased evidence")
	}
	if before[statusField] != initialStatus || before["completed"] != false || after["completed"] != true || after[amountUSDField] != "999" || row[amountUSDField] != nil {
		t.Error("missing or incorrectly recognized legacy claim")
	}
	if got := postResult(t, h, first); got != http.StatusCreated && got != http.StatusOK {
		t.Errorf("original submission no longer retryable: %d", got)
	}
}

func TestDisputedReportSurvivesAndCannotBecomeRevenue(t *testing.T) {
	h, tx, f := billingTx(t)
	owner := ownBilling(t, tx, f)
	first := f.attempt(transferRef())
	dispute := map[string]any{networkField: disputedNetwork, "reference": transferRef(), "expected_network": billingNetwork,
		"amount": "2000000", expectedAmountField: "1000000", "protocol": protocolX402, "scheme": schemeUpto, "asset": billingAsset, "recipient": billingMerchant}
	dispute["quoted_amount"] = "3000000"
	dispute["failed"] = true
	first[claimedReport] = dispute
	first[stateField] = unknownState
	first[completedField] = false
	delete(first, receiptField)
	delete(first, completedAt)
	delete(first, amountUSDField)
	postLog(t, h, first)
	row := exceptionRow(t, h, owner, f.project)
	evidence, _ := row["submitted"].(map[string]any)
	reported, _ := evidence[claimedReport].(map[string]any)
	if reported["quoted_amount"] != "3000000" || reported["failed"] != true {
		t.Error("lost original quote or failed submission flag")
	}
	if reported["reference"] != dispute["reference"] || reported["amount"] != "2000000" || reported[networkField] != disputedNetwork || row[amountUSDField] != nil {
		t.Error("missing or repriced dispute")
	}
	dispute["amount"] = "1"
	if got := postResult(t, h, first); got != http.StatusConflict {
		t.Errorf("changed report: %d", got)
	}
	conflict := f.attempt(transferRef())
	conflict[claimedReport] = dispute
	if postLog(t, h, conflict)[completedField] != false {
		t.Error("reported dispute also recognized")
	}
}

func TestZeroUsageReportIsProofWithoutRevenue(t *testing.T) {
	h, _, f := billingTx(t)
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"", nil}, {amountField, "1"}, {referenceField, transferRef()}, {expectedAmountField, "12"}, {"failed", true}, {"invalid_amount", true},
		{networkField, disputedNetwork}, {schemeField, "exact"}, {"quoted_amount", "0"}, {assetField, ""}, {recipientField, ""},
	} {
		req := f.attempt(transferRef())
		delete(req, receiptField)
		delete(req, completedAt)
		delete(req, amountUSDField)
		req[completedField] = false
		req[stateField] = proofState
		report := map[string]any{protocolField: protocolX402, schemeField: schemeUpto, referenceField: "", networkField: billingNetwork,
			assetField: billingAsset, recipientField: billingMerchant, amountField: "0", "expected_network": billingNetwork, expectedAmountField: "0", "quoted_amount": "1000000"}
		want := proofState
		if tc.key != "" {
			report[tc.key] = tc.value
			want = unknownState
		}
		req[claimedReport] = report
		for range 2 {
			got := postLog(t, h, req)
			if got[stateField] != want || got[completedField] != false || got[amountUSDField] != nil {
				t.Errorf("incorrect classification for %q: %v", tc.key, got[stateField])
			}
		}
	}
}
