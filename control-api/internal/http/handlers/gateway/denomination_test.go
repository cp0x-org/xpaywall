package gateway

import "testing"

func TestResolvedAmountRetainsEveryBaseUnit(t *testing.T) {
	for _, tc := range []struct {
		price    string
		decimals int32
		want     string
	}{
		{"0.000123", 6, "123"},
		{"0.0000005", 6, "1"},
		{"9007199254.740993", 6, "9007199254740993"},
		{"100", 18, "100000000000000000000"},
		{"1", 0, "1"},
		{"1e-7", 8, "10"},
		{"0", 6, "0"},
		{"-0.5", 6, ""},
		{"0.0000004", 6, ""},
		{"NaN", 6, ""},
		{"1/3", 6, ""},
		{"1", 256, ""},
	} {
		if got := computeRawAmount(tc.price, tc.decimals); got != tc.want {
			t.Errorf("price %s decimals %d: got %s want %s", tc.price, tc.decimals, got, tc.want)
		}
	}
}
