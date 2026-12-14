package handlers

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const fixtureAmountUSD = "0.000123"
const tempoChargeScheme = "charge"

func TestLegacyComparisonDoesNotBookReceipts(t *testing.T) {
	h, tx, f := billingTx(t)
	input := f.attempt("unused")
	delete(input, "settlement")
	delete(input, "settlement_state")
	input["amount_usd"] = fixtureAmountUSD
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

func TestTempoAddressSpellingsInBillingAndHistoricalComparison(t *testing.T) {
	sql, err := os.ReadFile("../../../ops/compare_legacy.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		asset, recipient string
		valid            bool
	}{
		{billingAsset, billingMerchant, true},
		{billingAsset[2:], billingMerchant, true},
		{billingAsset, billingMerchant[2:], true},
		{billingAsset[2:], billingMerchant[2:], true},
		{"0X" + billingAsset[2:], billingMerchant[2:], true},
		{billingAsset[3:], billingMerchant, false},
		{billingAsset, billingMerchant[3:], false},
		{billingMerchant[2:], billingMerchant[2:], false},
		{billingAsset[2:], billingAsset[2:], false},
	} {
		h, tx, f := billingTx(t)
		execBilling(t, tx, setupTempo, f.method)
		execBilling(t, tx, "UPDATE payment_method_assets SET contract_address=$1 WHERE id=$2", tc.asset, f.asset)
		execBilling(t, tx, "UPDATE project_payment_methods SET payout_address=$1,scheme='charge',config='{}' WHERE project_id=$2", tc.recipient, f.project)
		input := f.attempt(transferRef())
		delete(input, receiptField)
		delete(input, stateField)
		input[amountUSDField] = fixtureAmountUSD
		postLog(t, h, input)
		ref := transferRef()
		link := []map[string]any{{requestField: input[requestField], networkField: mainTempoNetwork, referenceField: ref}}
		evidence := []map[string]string{{networkField: mainTempoNetwork, referenceField: ref, amountField: "123", recipientField: billingMerchant, assetField: billingAsset}}
		var key, result string
		if err := tx.QueryRow(t.Context(), string(sql), f.project, link, evidence).Scan(&key, &result); err != nil {
			t.Fatal(err)
		}
		if (result == "matched") != tc.valid {
			t.Errorf("historical match %s for valid=%t", result, tc.valid)
		}
		row := f.attempt(ref)
		r := row[receiptField].(map[string]any)
		r[protocolField] = "mpp"
		r[schemeField] = tempoChargeScheme
		r[networkField] = mainTempoNetwork
		got := postLog(t, h, row)
		if (got[stateField] == confirmedState) != tc.valid || got[completedField] != tc.valid {
			t.Errorf("live match %v for valid=%t", got[stateField], tc.valid)
		}
	}
}
