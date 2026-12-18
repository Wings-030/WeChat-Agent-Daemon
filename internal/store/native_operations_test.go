package store

import (
	"path/filepath"
	"testing"
)

func TestOperationReservationSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ops.db")
	o := NativeOperation{Account: "a", RequestID: "once", Action: "forward", Digest: "digest"}
	for i := 0; i < 2; i++ {
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		got, fresh, err := db.ReserveNativeOperation(ctx, o)
		if err != nil || fresh != (i == 0) || got.State != "unknown" {
			t.Fatal(got, fresh, err)
		}
		other := o
		other.Digest = "changed"
		if _, _, err = db.ReserveNativeOperation(ctx, other); err == nil {
			t.Fatal("reused key")
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
