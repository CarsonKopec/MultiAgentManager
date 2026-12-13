package coord

import "testing"

func TestPanelApproved(t *testing.T) {
	cases := []struct {
		quorum               string
		approvals, submitted int
		want                 bool
	}{
		{"all", 2, 2, true}, {"all", 1, 2, false}, {"all", 0, 0, false},
		{"majority", 2, 3, true}, {"majority", 1, 2, false}, {"majority", 3, 5, true},
		{"any", 1, 3, true}, {"any", 0, 3, false},
		{"all", 1, 1, true}, {"all", 0, 1, false},
	}
	for _, c := range cases {
		if got := panelApproved(c.quorum, c.approvals, c.submitted); got != c.want {
			t.Errorf("panelApproved(%s, %d, %d) = %v, want %v", c.quorum, c.approvals, c.submitted, got, c.want)
		}
	}
}
