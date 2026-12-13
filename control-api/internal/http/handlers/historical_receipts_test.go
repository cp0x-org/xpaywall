package handlers

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestLegacyComparisonDoesNotBookReceipts(t *testing.T) {
	h, tx, f := billingTx(t)
	input := f.attempt("unused")
	delete(input, "settlement")
	delete(input, "settlement_state")
	input["amount_usd"] = "0.000123"
	postLog(t, h, input)
	sql, err := os.ReadFile("../../../ops/compare_legacy.sql")
	if err != nil {
		t.Fatal(err)
	}
	ref := "0x" + strings.Repeat("b", 64)
	link := map[string]any{"request_id": input["request_id"], networkField: billingNetwork, referenceField: ref}
	receipt := map[string]string{networkField: billingNetwork, referenceField: ref, amountField: "123",
		recipientField: billingMerchant, assetField: billingAsset}
	check := func(count int, expected string) {
		t.Helper()
		rows := make([]any, count)
		for i := range rows {
			rows[i] = receipt
		}
		links, encodeErr := json.Marshal([]any{link})
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		evidence, encodeErr := json.Marshal(rows)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		var key, result string
		if queryErr := tx.QueryRow(t.Context(), string(sql), f.project, links, evidence).Scan(&key, &result); queryErr != nil {
			t.Fatal(queryErr)
		}
		if key != input["request_id"] || result != expected {
			t.Fatalf("got %s, want %s", result, expected)
		}
	}
	check(0, "missing_receipt")
	check(1, "matched")
	check(2, "ambiguous")
	receipt[amountField] = "999"
	check(1, "amount_mismatch")
	receipt[recipientField] = billingAsset
	check(1, "asset_or_recipient_mismatch")
	link["request_id"] = "unrelated"
	check(1, "missing_link")
	assertBilling(t, tx, f, 1, 0)
	link["request_id"] = input["request_id"]
	receipt[recipientField] = billingMerchant
	postLog(t, h, f.attempt(ref))
	check(1, "recognized_conflict")
	receipt[amountField] = "123"
	check(1, "already_recognized")
	receipt[assetField] = billingMerchant
	check(1, "recognized_conflict")
	assertBilling(t, tx, f, 2, 0.000123)
}
