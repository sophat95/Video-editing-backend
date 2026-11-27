package gate

import "testing"

func TestHappyPathOpensOnlyNextStage(t *testing.T) {
	steps := []struct {
		s    Status
		g    int
		a    Action
		next Status
		job  string
	}{
		{G1, 1, SelectOption, G2, "skill_02"},
		{G2, 2, SelectOption, Client, ""},
		{G3, 3, SelectOption, G4, "skill_04"},
		{G4, 4, Approve, Building, "skill_05"},
		{G5, 5, Approve, G6, "skill_06"},
		{G6, 6, Approve, Done, ""},
	}
	for _, c := range steps {
		o, err := Decide(c.s, c.g, c.a)
		if err != nil || o.Next != c.next || o.Job != c.job {
			t.Errorf("%s gate %d %s: got %+v %v", c.s, c.g, c.a, o, err)
		}
	}
}

// AC-03 / D3-02: deciding a later gate while an earlier one is open is refused.
func TestGateNotOpen(t *testing.T) {
	for _, c := range []struct {
		s Status
		g int
	}{{G2, 3}, {G3, 5}, {Client, 2}, {Building, 5}, {G1, 2}, {G2, 0}, {G2, 7}} {
		if _, err := Decide(c.s, c.g, Approve); err != ErrGateNotOpen {
			t.Errorf("%s gate %d: want ErrGateNotOpen, got %v", c.s, c.g, err)
		}
	}
}

// AC-04 / D3-03: anything outside the enum is not an action.
func TestParseActionRejectsFreeText(t *testing.T) {
	for _, s := range []string{"để anh xem", "ừ", "OK", "APPROVE", "", "approve "} {
		if _, ok := ParseAction(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
	if a, ok := ParseAction("request_changes"); !ok || a != RequestChanges {
		t.Fatal("valid action rejected")
	}
}

func TestActionsPerGate(t *testing.T) {
	if _, err := Decide(G4, 4, SelectOption); err != ErrActionNotAllowed {
		t.Error("gate 4 takes approve, not select_option")
	}
	if _, err := Decide(G5, 5, RequestChanges); err != ErrActionNotAllowed {
		t.Error("gate 5 only confirms the Master")
	}
	o, err := Decide(G3, 3, RequestChanges)
	if err != nil || o.Next != G3 || o.Job != "skill_03" {
		t.Errorf("request_changes must rerun the same Skill and keep the gate: %+v %v", o, err)
	}
}

func TestCancelAndFinalStates(t *testing.T) {
	for _, s := range []Status{G1, G2, Client, G3, G4, Building, G5, G6} {
		if err := CancelFrom(s); err != nil {
			t.Errorf("cancel from %s refused", s)
		}
	}
	for _, s := range []Status{Done, Closed} {
		if CancelFrom(s) == nil {
			t.Errorf("cancel from %s allowed", s)
		}
		if _, err := Decide(s, 6, Approve); err != ErrFinal {
			t.Errorf("decision on %s: %v", s, err)
		}
	}
}

func TestClientResponse(t *testing.T) {
	if o, _ := ClientResponse(Client, true); o.Next != G3 || o.Job != "skill_03" {
		t.Errorf("agree: %+v", o)
	}
	if o, _ := ClientResponse(Client, false); o.Next != Closed || o.Job != "" {
		t.Errorf("decline: %+v", o)
	}
	if _, err := ClientResponse(G2, true); err != ErrGateNotOpen {
		t.Error("client response outside Client state accepted")
	}
}

// BR-09 / AC-01: a Skill only runs when its gate is the open stage.
func TestJobAllowed(t *testing.T) {
	if JobAllowed("skill_02", G1) {
		t.Error("skill_02 ran while Gate 1 is undecided")
	}
	if JobAllowed("skill_05", G3) {
		t.Error("skill_05 ran while Gate 3 is open (AC-03)")
	}
	if !JobAllowed("skill_05", Building) || !JobAllowed("skill_02", G2) {
		t.Error("valid job refused")
	}
	if g, s := ReportGate("skill_05", Building); g != 5 || s != G5 {
		t.Errorf("skill_05 report: %d %s", g, s)
	}
	if g, s := ReportGate("skill_03", G3); g != 3 || s != G3 {
		t.Errorf("skill_03 report: %d %s", g, s)
	}
}
