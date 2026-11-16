package stock

import "testing"

func TestAvailable(t *testing.T) {
	for _, tc := range []struct{ quantity, reserved, want int }{
		{7, 2, 5},
		{2, 2, 0},
		{2, 5, 0},
	} {
		if got := Available(tc.quantity, tc.reserved); got != tc.want {
			t.Errorf("Available(%d, %d) = %d, want %d", tc.quantity, tc.reserved, got, tc.want)
		}
	}
}
