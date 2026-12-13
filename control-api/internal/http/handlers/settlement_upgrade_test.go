package handlers

import (
	"context"
	"encoding/json"
	"net/http"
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
	if _, err = p.Down(ctx); err == nil {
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
	if _, err := p.Down(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
}
