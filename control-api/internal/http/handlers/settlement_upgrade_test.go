package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	postgres "github.com/cp0x-org/xpaywall/control-api/internal/storage/postgres/generated"
)

// Run the project's real migrations in a private search path. A second
// connection (used by Goose) must see the same isolated schema.
func migrationDB(t *testing.T) (*pgx.Conn, *goose.Provider) {
	t.Helper()
	dsn := os.Getenv("CONTROL_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL via CONTROL_TEST_DSN")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test connection")
	}
	name := pgx.Identifier{"ledger_" + uuid.NewString()}.Sanitize()
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, execErr := conn.Exec(ctx, "CREATE SCHEMA "+name); execErr != nil {
		t.Fatal(execErr)
	}
	t.Cleanup(func() {
		if _, execErr := conn.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE"); execErr != nil {
			t.Error(execErr)
		}
	})
	if _, execErr := conn.Exec(ctx, "SET search_path TO "+name); execErr != nil {
		t.Fatal(execErr)
	}
	cfg.RuntimeParams["search_path"] = name
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("../../../migrations"))
	if err != nil {
		t.Fatal(err)
	}
	return conn, p
}

func TestUpgradePopulatedRequestLedger(t *testing.T) {
	conn, p := migrationDB(t)
	ctx := t.Context()
	if _, err := p.UpTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	f := setupBilling(t, conn)
	id, rid := uuid.New(), uuid.NewString()
	_, err := conn.Exec(ctx, `INSERT INTO request_logs(id,project_id,outbound_route_id,request_id,method,path,status)
 VALUES($1,$2,$3,$4,'GET','/price','started')`, id, f.project, f.route, rid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.UpTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	// A version-15 receipt came without decimals. Do not reprice it using
	// the current token settings or silently drop it during migration.
	old := f.attempt(transferRef())
	r := old[receiptField].(map[string]any)
	delete(r, denomination)
	delete(old, amountUSDField)
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	old[completedAt] = time.Unix(1_700_000_000, 0).UTC()
	_, err = conn.Exec(ctx, `INSERT INTO request_logs(id,project_id,outbound_route_id,request_id,method,path,status,
 payment_required,payment_completed,payment_completed_at,payment_channel_id,payment_channel_asset_id,upstream_status_code,
 final_status_code,settlement_state,settlement,settlement_usd) VALUES
 ($1,$2,$3,$4,'GET','/price','completed',true,true,$5,$6,$7,200,200,'confirmed',$8,0.000123)`,
		old[idField], f.project, f.route, old[requestField], old[completedAt], f.method, f.asset, data)
	if err != nil {
		t.Fatalf("version 15 rejected its own receipt: %v", err)
	}
	if _, err = p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	var known bool
	if err = conn.QueryRow(ctx, "SELECT settlement_usd=0.000123 AND NOT settlement ? 'decimals' FROM request_logs WHERE id=$1", old[idField]).Scan(&known); err != nil || !known {
		t.Fatalf("historical accounting changed: %v", err)
	}
	checkHistoricalRedelivery(t, conn, f, id, rid, old)
	if _, err = p.DownTo(ctx, 15); err == nil {
		t.Error("rollback lost captured route identities")
	}
}

func checkHistoricalRedelivery(t *testing.T, conn *pgx.Conn, f billingFixture, id uuid.UUID, rid string, old map[string]any) {
	t.Helper()
	ctx := t.Context()
	h := New(nil, postgres.New(conn), conn)
	legacy := legacyStart(f, id, rid)
	for _, row := range []map[string]any{legacy, old} {
		if got := postResult(t, h, row); got != http.StatusOK && got != http.StatusCreated {
			t.Errorf("exact pre-capture retry: %d", got)
		}
	}
	if _, execErr := conn.Exec(ctx, "DELETE FROM routes WHERE id=$1", f.route); execErr != nil {
		t.Fatal(execErr)
	}
	if got := postResult(t, h, legacy); got != http.StatusOK && got != http.StatusCreated {
		t.Errorf("deleted route retry: %d", got)
	}
	for _, row := range []map[string]any{legacy, old} {
		row[routeField] = uuid.New()
		if got := postResult(t, h, row); got != http.StatusConflict {
			t.Errorf("different source route: %d", got)
		}
	}
}

func TestEmptyLedgerRollback(t *testing.T) {
	_, p := migrationDB(t)
	if _, err := p.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(t.Context(), 14); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestVersion15RepeatEvidence(t *testing.T) {
	conn, p := migrationDB(t)
	ctx := t.Context()
	if _, err := p.UpTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	f := setupBilling(t, conn)
	history := []map[string]any{}
	for _, derived := range []string{duplicateState, conflictState} {
		req := f.attempt(transferRef())
		receipt := req[receiptField].(map[string]any)
		delete(receipt, denomination)
		delete(req, amountUSDField)
		encoded, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, `INSERT INTO request_logs(id,project_id,outbound_route_id,request_id,method,path,status,
  payment_required,payment_completed,payment_channel_id,payment_channel_asset_id,upstream_status_code,
  final_status_code,settlement_state,settlement) VALUES ($1,$2,$3,$4,'GET','/price','completed',true,false,$5,$6,200,200,$7,$8)`,
			req[idField], f.project, f.route, req[requestField], f.method, f.asset, derived, encoded)
		if err != nil {
			t.Fatal(err)
		}
		history = append(history, req)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	h := New(nil, postgres.New(conn), conn)
	for _, req := range history {
		if got := postResult(t, h, req); got != http.StatusCreated {
			t.Errorf("recognized historical retry: %d", got)
		}
		req[receiptField].(map[string]any)[amountField] = "321"
		if got := postResult(t, h, req); got != http.StatusConflict {
			t.Errorf("changed historical amount accepted: %d", got)
		}
	}
	var count int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM request_accounting WHERE amount_usd IS NOT NULL").Scan(&count); err != nil || count != 0 {
		t.Fatalf("historical replay repriced %d records: %v", count, err)
	}
}

func TestEarlierTimestampRetainsItsWallClock(t *testing.T) {
	conn, p := migrationDB(t)
	ctx := t.Context()
	if _, err := p.UpTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	f := setupBilling(t, conn)
	id, rid := uuid.New(), uuid.NewString()
	when := time.Date(2025, 12, 31, 23, 0, 5, 123456789, time.FixedZone("offset", -3*3600))
	if _, err := conn.Exec(ctx, `INSERT INTO request_logs(id,project_id,outbound_route_id,request_id,method,path,status,
 payment_required,payment_requested_at) VALUES ($1,$2,$3,$4,'GET','/price','payment_required',true,$5)`, id, f.project, f.route, rid, when); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	req := legacyStart(f, id, rid)
	req[statusField] = payRequiredField
	req[payRequiredField] = true
	req["payment_requested_at"] = when
	h := New(nil, postgres.New(conn), conn)
	if got := postResult(t, h, req); got != http.StatusCreated {
		t.Errorf("original offset retry: %d", got)
	}
	req["payment_requested_at"] = when.Add(time.Second)
	if got := postResult(t, h, req); got != http.StatusConflict {
		t.Errorf("accepted changed time: %d", got)
	}
}

func TestMalformedRpcDoesNotResolveTempo(t *testing.T) {
	_, tx, _ := billingTx(t)
	for _, endpoint := range []string{"https://rpc.tempo.xyz:bad", "https://rpc.tempo.xyz/%zz", "https://rpc.tempo.xyz:80001", "https://:1234"} {
		var valid bool
		err := tx.QueryRow(t.Context(), `SELECT billing_network('mpp',NULL,jsonb_build_object('network',$1::text,'rpc_url',$2::text)) IS NOT NULL`, mainTempoNetwork, endpoint).Scan(&valid)
		if err != nil || valid {
			t.Errorf("accepted malformed RPC endpoint, error=%v", err)
		}
	}
}

// Use net/url as the same parsing boundary as the gateway. In addition
// the configured port must name a usable service.
func TestTempoRPCAuthority(t *testing.T) {
	_, tx, _ := billingTx(t)
	for i, tc := range []struct {
		endpoint string
		valid    bool
	}{
		{"http://[fe80::1%25eth0]:8545", true},
		{"http://[fe80::1%25eth%200]:8545/path?q=t", true},
		{"http://[2001:db8::1]", true},
		{"https://[::ffff:192.0.2.5]:443/", true},
		{"http://[fe80::1.2.3%25eth0]:8545", false},
		{"http://[::ffff:192.02.2.5]", false},
		{"http://[::ffff:192.0.2.256]", false},
		{"http://[2001:db8::192.0.2.5%25eth0]:8545", true},
		{"http://[::ffff:192.0.2]", false},
		{"https://rpc.tempo.xyz/path/[::ffff:192.0.2]", true},
		{"https://user%7Cdemo@rpc.tempo.xyz", true},
		{"https://test@name@rpc.tempo.xyz:443", true},
		{"https://example.org/p%20q", true},
		{"https://user|demo@rpc.tempo.xyz", false},
		{"http://[fe80::1%25]:8545", false},
		{"http://[fe80::1%eth0]:8545", false},
		{"http://[fe80::1%25eth%0a]:8545", false},
		{"http://[ff::1::2]:8545", false},
		{"http://[127.0.0.1]:8545", false},
		{"https://foo|bar.invalid", false},
		{"https://eth%41.invalid", false},
		{"https://rpc.tempo.xyz:0", false},
		{"https://rpc.tempo.xyz:65536", false},
		{"https://rpc.tempo.xyz:", false},
	} {
		if _, parseErr := url.Parse(tc.endpoint); tc.valid && parseErr != nil {
			t.Errorf("invalid positive control at index %d", i)
		}
		var got string
		err := tx.QueryRow(t.Context(), `SELECT COALESCE(billing_network('mpp',NULL,jsonb_build_object('network',$1::text,'rpc_url',$2::text)),'')`, mainTempoNetwork, tc.endpoint).Scan(&got)
		if err != nil || (got == mainTempoNetwork) != tc.valid {
			t.Errorf("wrong authority decision at index %d, error=%v", i, err)
		}
	}
}
