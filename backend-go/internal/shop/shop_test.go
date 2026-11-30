package shop

import "testing"

func TestBalance(t *testing.T) {
	for _, tc := range [][3]int64{{120, 5, 115}, {50, 50, 0}, {10, 60, 0}} {
		if got := balance(tc[0], tc[1]); got != tc[2] {
			t.Errorf("balance(%d, %d) = %d, want %d", tc[0], tc[1], got, tc[2])
		}
	}
}
