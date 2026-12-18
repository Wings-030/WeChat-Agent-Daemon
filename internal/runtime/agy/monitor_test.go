package agy

import "testing"

func TestAccountQuota(t *testing.T) {
	raw := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":0.336,"reset_time":"2026-12-22T06:28:29Z"},{"window":"5h","remaining_fraction":0}]}]}}}`)
	v, err := parseQuota(raw)
	if err != nil || len(v) != 2 || v[0].Remaining != 0.336 || v[1].Remaining != 0 || v[1].Reset != "" {
		t.Fatal(v, err)
	}
	if _, err = parseQuota([]byte(`{"status":"SUCCESS"}`)); err == nil {
		t.Fatal("empty quota")
	}
}
