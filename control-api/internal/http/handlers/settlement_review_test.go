package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestReviewIsProjectScoped(t *testing.T) {
	h, tx, f := billingTx(t)
	owner := uuid.New()
	if _, err := tx.Exec(t.Context(), "INSERT INTO users(id,username) VALUES($1,$2)", owner, owner.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "UPDATE projects SET owner_user_id=$1 WHERE id=$2", owner, f.project); err != nil {
		t.Fatal(err)
	}
	input := f.attempt("0x" + strings.Repeat("c", 64))
	delete(input, "settlement_state")
	delete(input, "settlement")
	postLog(t, h, input)
	for _, tc := range []struct {
		caller uuid.UUID
		code   int
	}{
		{uuid.Nil, http.StatusUnauthorized}, {uuid.New(), http.StatusForbidden}, {owner, http.StatusOK},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		if tc.caller != uuid.Nil {
			c.Set("user_id", tc.caller)
		}
		path := "/api/v1/request-logs/reconciliation?project_id=" + f.project.String()
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		h.ListSettlementReview(c)
		if w.Code != tc.code {
			t.Fatalf("status %d, want %d", w.Code, tc.code)
		}
		if tc.caller == owner {
			var rows []map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0]["reason"] != "evidence_missing" || rows[0]["request_id"] != input["request_id"] ||
				rows[0]["amount_usd"] != nil {
				t.Fatal("incorrect review projection")
			}
		} else if strings.Contains(w.Body.String(), input["request_id"].(string)) {
			t.Fatal("cross-project information returned")
		}
	}
}

func TestLegacyUpdatesCannotRewriteAConfirmedSettlement(t *testing.T) {
	h, tx, f := billingTx(t)
	input := f.attempt("0x" + strings.Repeat("e", 64))
	result := postLog(t, h, input)
	id := result[idField].(string)
	body := bytes.NewBufferString(`{"status":"failed","payment_completed":false,"amount_usd":"10"}`)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/request-logs/"+id, body)
	c.Params = gin.Params{{Key: idField, Value: id}}
	h.UpdateRequestLog(c)
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d", w.Code)
	}
	assertBilling(t, tx, f, 1, 0.000123)
	top, err := h.q.GetTopRoutesForDashboardByProject(t.Context(), f.project)
	if err != nil || len(top) != 1 || top[0].RevenueUsd != 0.000123 {
		t.Fatalf("route revenue %v %v", top, err)
	}
	recent, err := h.q.GetRecentRequestsForDashboardByProject(t.Context(), f.project)
	if err != nil || len(recent) != 1 {
		t.Fatal("missing recent request")
	}
	r := recent[0]
	item := toRecentItem(r.ID, r.Path, r.Method, r.CreatedAt, r.StatusCode, r.PaymentChannel, r.AmountUsd)
	if item.AmountUsd == nil || *item.AmountUsd != "0.000123" {
		t.Fatalf("inconsistent display amount %v", item.AmountUsd)
	}
}
