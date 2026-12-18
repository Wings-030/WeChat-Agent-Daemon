package webui

import (
	"net/http/httptest"
	"testing"
)

func TestNativeOrigin(t *testing.T) {
	r := httptest.NewRequest("POST", "https://admin.local/api/native", nil)
	r.Header.Set("X-Wxagd-Action", "admin")
	for _, origin := range []string{"", "null", "https://other.local", "http://admin.local", "https://admin.local"} {
		r.Header.Set("Origin", origin)
		if nativeOrigin(r) != (origin == "https://admin.local") {
			t.Error(origin)
		}
	}
}
