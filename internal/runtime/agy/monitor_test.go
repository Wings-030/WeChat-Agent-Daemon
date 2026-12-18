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

func TestParseModels(t *testing.T) {
	raw := []byte("ID\tName\r\ngemini-4-neon-low\tGemini 4 Neon (Low)\r\ngemini-4-neon-high\tGemini 4 Neon (High)\tdefault\n")
	ids, opts := parseModels(raw)
	if len(ids) != 2 || ids[0] != "gemini-4-neon-low" || opts[1].ID != "gemini-4-neon-high" || opts[1].Name != "Gemini 4 Neon (High)" {
		t.Fatalf("unexpected models: ids=%v opts=%v", ids, opts)
	}
}
