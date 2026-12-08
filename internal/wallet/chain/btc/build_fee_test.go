package btc

import "testing"

// TestSweepFeeReserveExceedsTargetFee pins the issue #158
// invariant: a UTXO sweep's reserve must exceed the fee BuildSign
// will target for the same input count, or the build refuses
// (fee >= remainder) and the sweep can never leave the ground. The
// excess is exactly the change-dust margin, which returns to the
// sweep's destination as change.
func TestSweepFeeReserveExceedsTargetFee(t *testing.T) {
	for _, n := range []int{1, 2, 5, 40} {
		for _, rate := range []int64{1, 10, 137} {
			fee := EstimateFeeSat(n, 1, rate)
			reserve := SweepFeeReserveSat(n, rate)
			if reserve <= fee {
				t.Fatalf("n=%d rate=%d: reserve %d must exceed target fee %d", n, rate, reserve, fee)
			}
			if got := reserve - fee; got != dustFloor {
				t.Fatalf("n=%d rate=%d: reserve margin = %d, want the dust floor %d", n, rate, got, dustFloor)
			}
		}
	}
	// The estimator is the same formula BuildSign fees are computed
	// from: 68 vB per input, 31 per output incl. change, 11 overhead.
	if got, want := EstimateFeeSat(1, 1, 1), int64(141); got != want {
		t.Fatalf("EstimateFeeSat(1, 1, 1) = %d, want %d", got, want)
	}
	if got, want := EstimateFeeSat(3, 2, 10), int64(11+68*3+31*3)*10; got != want {
		t.Fatalf("EstimateFeeSat(3, 2, 10) = %d, want %d", got, want)
	}
}
