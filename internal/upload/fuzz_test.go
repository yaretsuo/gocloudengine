package upload

import (
	"math"
	"testing"
)

func FuzzUploadBudgets(f *testing.F) {
	f.Add(int64(1))
	f.Add(int64(4 << 20))
	f.Add(int64(math.MaxInt64))
	f.Add(int64(-1))
	f.Fuzz(func(t *testing.T, size int64) {
		p := testPolicy()
		p.MaxUploadBytes = size
		b, err := p.Budgets()
		if err != nil {
			return
		}
		if size <= 0 || size > MaxSupportedUploadBytes || size+multipartSlack <= size || b.Request <= 0 || b.Operation <= 0 {
			t.Fatal("accepted overflowing upload budget")
		}
	})
}
