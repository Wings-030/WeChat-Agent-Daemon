package prompt

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

func TestStableBaseline(t *testing.T) {
	for i, want := range []string{"7c89b410730074e678ca4ac75dfae8de077f067313c6d95e3329d85f451f0de2", "9886dddb9ee41fe7509f543811a44e19c49b32e11dc0d66caa8e41b13df84fea"} {
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(BuildSystemPrompt(" sample ", i == 1))))
		if got != want {
			t.Fatal(got)
		}
	}
}
