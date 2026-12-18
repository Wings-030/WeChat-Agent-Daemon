package native

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestSavedRevision(t *testing.T) {
	a, auth := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Match") != `"rev"` || r.Header.Get("Idempotency-Key") == "" || r.Method != "PATCH" {
			t.Error(r.Method)
		}
		var body struct{ Position struct{ AfterID string } }
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Position.AfterID != "prior" {
			t.Error("position")
		}
		fmt.Fprint(w, `{"accountId":"a","state":"available","id":"job"}`)
	})
	q := ManagementRequest{Action: "sticker_move", Account: "a", ID: "saved", RequestID: "move-request", Data: json.RawMessage(`{"afterId":"prior"}`)}
	if _, err := a.Manage(t.Context(), auth, q); err == nil {
		t.Fatal("missing revision")
	}
	q.Version = "rev"
	out, err := a.Manage(t.Context(), auth, q)
	if err != nil || out.Operation.State != "available" {
		t.Fatal(err)
	}
}
