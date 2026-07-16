package networth

import "testing"

func TestFormatShareQty(t *testing.T) {
	cases := map[float64]string{
		10:       "10",
		0.5:      "0.5",
		1.25:     "1.25",
		3.100000: "3.1",
		0:        "0",
		2.00005:  "2", // beyond 4dp rounds/trims away
	}
	for in, want := range cases {
		if got := formatShareQty(in); got != want {
			t.Errorf("formatShareQty(%v) = %q, want %q", in, got, want)
		}
	}
}
