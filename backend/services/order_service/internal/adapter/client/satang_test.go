package client

import "testing"

func TestToSatang_RoundsInsteadOfTruncating(t *testing.T) {
	for baht, want := range map[float64]int64{
		19.99:   1999, // 19.99*100 = 1998.9999999999998
		1.15:    115,  // 1.15*100 = 114.99999999999999
		0.29:    29,
		1500:    150000,
		8190.50: 819050,
	} {
		if got := toSatang(baht); got != want {
			t.Errorf("toSatang(%v) = %d, want %d", baht, got, want)
		}
	}
}
