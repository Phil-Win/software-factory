package ledger

import "testing"

// R15: the one rule for the hours a merged request counts for, shared by Build and the
// coordinator's Merged message.
func TestDeliveredHours(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name           string
		upfront, final *float64
		hours          float64
		source         string
	}{
		{"none", nil, nil, 0, ""},
		{"up-front only", f(3), nil, 3, "upfront"},
		{"up-front wins over post-build", f(18), f(20), 18, "upfront"},
		{"post-build only", nil, f(2.5), 2.5, "final"},
		{"zero up-front falls back to post-build", f(0), f(5), 5, "final"},
		{"both zero", f(0), f(0), 0, ""},
		{"up-front, zero post-build", f(4), f(0), 4, "upfront"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, src := DeliveredHours(tc.upfront, tc.final)
			if h != tc.hours || src != tc.source {
				t.Fatalf("DeliveredHours = %v, %q; want %v, %q", h, src, tc.hours, tc.source)
			}
		})
	}
}
