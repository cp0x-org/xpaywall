package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	postgres "github.com/cp0x-org/xpaywall/control-api/internal/storage/postgres/generated"
)

func TestConcurrentReceipts(t *testing.T) {
	dsn := os.Getenv("CONTROL_TEST_DSN")
	if dsn == "" {
		t.Skip("requires isolated migrated PostgreSQL via CONTROL_TEST_DSN")
	}
	pool, openErr := pgxpool.New(t.Context(), dsn)
	if openErr != nil {
		t.Fatal(openErr)
	}
	t.Cleanup(pool.Close)
	f := setupBilling(t, pool)
	t.Cleanup(func() {
		ctx := context.Background()
		for _, stmt := range []string{"DELETE FROM request_logs WHERE project_id=$1",
			"DELETE FROM project_payment_methods WHERE project_id=$1", "DELETE FROM routes WHERE project_id=$1",
			"DELETE FROM projects WHERE id=$1"} {
			if _, err := pool.Exec(ctx, stmt, f.project); err != nil {
				t.Error(err)
			}
		}
		if _, err := pool.Exec(ctx, "DELETE FROM payment_method_assets WHERE id=$1", f.asset); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM payment_methods WHERE id=$1", f.method); err != nil {
			t.Error(err)
		}
	})
	h := New(nil, postgres.New(pool), pool)
	start := make(chan struct{})
	var group sync.WaitGroup
	ref := "0x" + strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	const attempts = 12
	for range attempts {
		payload, err := json.Marshal(f.attempt(ref))
		if err != nil {
			t.Fatal(err)
		}
		group.Go(func() {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/request-logs", bytes.NewReader(payload))
			<-start
			h.CreateRequestLog(c)
			if w.Code != http.StatusCreated {
				t.Errorf("response %d", w.Code)
			}
		})
	}
	close(start)
	group.Wait()
	var confirmed, duplicates, rows int
	var amount float64
	err := pool.QueryRow(t.Context(), `SELECT count(*),count(*) FILTER (WHERE settlement_state='confirmed'),
 count(*) FILTER (WHERE settlement_state='duplicate'),SUM(settlement_usd) FROM request_logs WHERE project_id=$1`, f.project).
		Scan(&rows, &confirmed, &duplicates, &amount)
	if err != nil {
		t.Fatal(err)
	}
	if rows != attempts || confirmed != 1 || duplicates != attempts-1 || amount != 0.000123 {
		t.Fatalf("attempts %d confirmed %d duplicates %d credited %v", rows, confirmed, duplicates, amount)
	}
}
