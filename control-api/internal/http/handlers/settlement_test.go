package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	postgres "github.com/cp0x-org/xpaywall/control-api/internal/storage/postgres/generated"
)

const (
	idField        = "id"
	networkField   = "network"
	referenceField = "reference"
	recipientField = "recipient"
	amountField    = "amount"
	assetField     = "asset"
	schemeField    = "scheme"
	protocolField  = "protocol"

	billingAsset    = "0x1111111111111111111111111111111111111111"
	billingMerchant = "0x2222222222222222222222222222222222222222"
	billingNetwork  = "eip155:1"
)

type billingFixture struct {
	project, route, method, asset uuid.UUID
}

func setupBilling(t *testing.T, db postgres.DBTX) billingFixture {
	t.Helper()
	f := billingFixture{uuid.New(), uuid.New(), uuid.New(), uuid.New()}
	run := func(stmt string, args ...any) {
		if _, err := db.Exec(t.Context(), stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("INSERT INTO projects(id,name,slug) VALUES ($1,'fixture',$2)", f.project, f.project.String())
	run("INSERT INTO routes(id,project_id,name,path_pattern,price_usd) VALUES($1,$2,'quote','/price','1')", f.route, f.project)
	run("INSERT INTO payment_methods(id,code,protocol,name,caip2_chain_id,scheme) VALUES ($1,$2,'x402','fixture',$3,'upto')",
		f.method, f.method.String(), billingNetwork)
	run("INSERT INTO payment_method_assets(id,payment_method_id,symbol,contract_address,decimals) VALUES($1,$2,'USDC',$3,6)",
		f.asset, f.method, billingAsset)
	run(`INSERT INTO project_payment_methods(id,project_id,payment_method_id,asset_id,scheme,payout_address)
     VALUES($1,$2,$3,$4,'upto',$5)`, uuid.New(), f.project, f.method, f.asset, billingMerchant)
	return f
}

func (f billingFixture) attempt(tx string) map[string]any {
	return map[string]any{
		idField: uuid.New(), "project_id": f.project, "outbound_route_id": f.route, "request_id": uuid.NewString(),
		"method": "GET", "path": "/price", "payment_required": true, "payment_completed": true, "payment_completed_at": time.Now().UTC(),
		"payment_channel_id": f.method, "payment_channel_asset_id": f.asset, "status": "completed",
		amountUSDField: "999", "upstream_status_code": 200, "final_status_code": 200, "settlement_state": confirmedState,
		"settlement": map[string]any{denomination: 6, protocolField: "x402", schemeField: "upto", networkField: billingNetwork, referenceField: tx,
			assetField: billingAsset, recipientField: billingMerchant, amountField: "123"},
	}
}

func postLog(t *testing.T, h *Handler, input map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	output := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(output)
	c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/request-logs", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.CreateRequestLog(c)
	if output.Code != http.StatusCreated && output.Code != http.StatusOK {
		t.Fatalf("create: status %d: %s", output.Code, output.Body.String())
	}
	var data map[string]any
	if err = json.Unmarshal(output.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func billingTx(t *testing.T) (*Handler, pgx.Tx, billingFixture) {
	t.Helper()
	dsn := os.Getenv("CONTROL_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated migrated PostgreSQL via CONTROL_TEST_DSN")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()); _ = conn.Close(context.Background()) })
	if _, err := tx.Exec(t.Context(), "SET LOCAL TIME ZONE 'UTC'"); err != nil {
		t.Fatal(err)
	}
	return New(nil, postgres.New(tx), tx), tx, setupBilling(t, tx)
}

func TestLegacyFlagsCannotEstablishRevenue(t *testing.T) {
	h, tx, f := billingTx(t)
	row := f.attempt("unused")
	delete(row, "settlement")
	delete(row, "settlement_state")
	row["upstream_status_code"] = 503
	data := postLog(t, h, row)
	if data["payment_completed"] != false || data[amountUSDField] != nil || data["settlement_state"] != legacyState {
		t.Error("an unsupported payment flag was exposed as confirmed")
	}
	assertBilling(t, tx, f, 1, 0)
}

func assertBilling(t *testing.T, tx pgx.Tx, f billingFixture, expected int64, total float64) {
	t.Helper()
	for _, query := range []string{getDailyStatsWithProjectSQL, getHourlyStatsWithProjectSQL} {
		var when time.Time
		var count int64
		var usd float64
		start := time.Now().UTC().Add(-time.Hour)
		err := tx.QueryRow(t.Context(), query, start, start.Add(2*time.Hour), f.project).Scan(&when, &count, &usd)
		if err != nil {
			t.Fatal(err)
		}
		if count != expected || usd != total {
			t.Fatalf("attempts %d, billings %v", count, usd)
		}
	}
}

func TestUniqueSettlementAcrossAttempts(t *testing.T) {
	h, tx, f := billingTx(t)
	ref := "0x" + strings.Repeat("a", 64)
	payment := f.attempt(ref)
	payment["status"] = "upstream_error"
	payment["upstream_status_code"] = 503
	payment["final_status_code"] = 503
	for range 2 {
		accepted := postLog(t, h, payment)
		if accepted["payment_completed"] != true || accepted["settlement_state"] != confirmedState {
			t.Fatal("lost confirmed transfer")
		}
	}
	repeat := postLog(t, h, f.attempt(ref))
	if repeat["payment_completed"] != false || repeat["settlement_state"] != "duplicate" {
		t.Fatal("replayed receipt counted")
	}
	conflict := f.attempt(ref)
	conflict["settlement"].(map[string]any)[amountField] = "1234"
	if postLog(t, h, conflict)["settlement_state"] != "conflict" {
		t.Fatal("conflict not reported")
	}
	assertBilling(t, tx, f, 3, 0.000123)
	var failed int
	if err := tx.QueryRow(t.Context(), "SELECT count(*) FROM settlement_review WHERE project_id=$1 AND reason='paid_delivery_failed'",
		f.project).Scan(&failed); err != nil || failed != 1 {
		t.Fatalf("failed deliveries %d: %v", failed, err)
	}
}

func TestUnknownAndInconsistentEvidenceCannotAddRevenue(t *testing.T) {
	h, tx, f := billingTx(t)
	for key, bad := range map[string]string{
		amountField: "-5", assetField: billingMerchant, referenceField: "empty", networkField: "eip155:3", recipientField: billingAsset, schemeField: "exact",
	} {
		row := f.attempt("0x" + strings.Repeat("b", 64))
		row["settlement"].(map[string]any)[key] = bad
		data := postLog(t, h, row)
		if data["payment_completed"] != false || data["settlement_state"] != "unknown" || data[amountUSDField] != nil {
			t.Fatalf("unexpected credit for %s", key)
		}
	}
	assertBilling(t, tx, f, 6, 0)
}
