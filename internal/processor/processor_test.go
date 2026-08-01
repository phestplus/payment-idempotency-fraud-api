package processor

import "testing"

func TestCharge_ApprovesByDefault(t *testing.T) {
	p := New()
	r := p.Charge(2500, "4242")
	if !r.Approved {
		t.Fatalf("expected approval for a normal card, got declined: %s", r.DeclineReason)
	}
}

func TestCharge_DeclinesTheKnownTestCard(t *testing.T) {
	p := New()
	r := p.Charge(2500, "0002")
	if r.Approved {
		t.Fatal("expected the 0002 test card to be declined")
	}
	if r.DeclineReason == "" {
		t.Fatal("expected a decline reason to be given")
	}
}
