package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	postgres "github.com/cp0x-org/xpaywall/control-api/internal/storage/postgres/generated"
)

// Reproduce the exact interleaving after a miss by request ID and before
// the second insert. Both requests still execute the real PostgreSQL queries.
type betweenReads struct {
	postgres.DBTX
	deliver func()
}

func (db *betweenReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if db.deliver != nil && strings.Contains(sql, "-- name: FindConfirmedTransfer") {
		run := db.deliver
		db.deliver = nil
		run()
	}
	return db.DBTX.QueryRow(ctx, sql, args...)
}

func TestConcurrentRedeliveryOfDuplicate(t *testing.T) {
	h, tx, f := billingTx(t)
	ref := transferRef()
	postLog(t, h, f.attempt(ref))
	loser := f.attempt(ref)
	db := &betweenReads{DBTX: tx, deliver: func() { postLog(t, h, loser) }}
	other := New(nil, postgres.New(db), db)
	stored := postLog(t, other, loser)
	if db.deliver != nil || stored[stateField] != "duplicate" {
		t.Fatal("lost concurrent replay")
	}
	assertBilling(t, tx, f, 2, 0.000123)
}

func TestTempoProjectCannotSaveAnUnresolvedNetwork(t *testing.T) {
	h, tx, f := billingTx(t)
	owner := uuid.New()
	if _, err := tx.Exec(t.Context(), "INSERT INTO users(id,username) VALUES($1,$2)", owner, owner.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "UPDATE projects SET owner_user_id=$1 WHERE id=$2", owner, f.project); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "UPDATE payment_methods SET protocol='mpp',method='tempo',scheme='charge',caip2_chain_id=NULL WHERE id=$1", f.method); err != nil {
		t.Fatal(err)
	}
	var binding uuid.UUID
	if err := tx.QueryRow(t.Context(), "SELECT id FROM project_payment_methods WHERE project_id=$1", f.project).Scan(&binding); err != nil {
		t.Fatal(err)
	}
	for _, network := range []string{"", "eip155:42431"} {
		data, err := json.Marshal(map[string]any{"config": map[string]any{"network": network, "rpc_url": "https://custom.invalid"}})
		if err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(out)
		c.Set("user_id", owner)
		c.Params = gin.Params{{Key: idField, Value: binding.String()}}
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/project-payment-methods/"+binding.String(), bytes.NewReader(data))
		h.UpdateProjectPaymentMethod(c)
		if network == "" && out.Code != http.StatusBadRequest || network != "" && out.Code != http.StatusOK {
			t.Errorf("network %q returned %d", network, out.Code)
		}
	}
}
