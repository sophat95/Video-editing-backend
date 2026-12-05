// Package gate is the pure 6-Gate state machine (QT-01 §7, architecture §11).
// It has no I/O and imports no Skill: callers ask it what a decision means, then persist the result.
package gate

import "errors"

type Status string

const (
	G1       Status = "g1"
	G2       Status = "g2"
	Client   Status = "client"
	G3       Status = "g3"
	G4       Status = "g4"
	Building Status = "building"
	G5       Status = "g5"
	G6       Status = "g6"
	Done     Status = "done"
	Closed   Status = "closed"
)

var Labels = map[Status]string{
	G1: "Chờ Gate 1", G2: "Chờ Gate 2", Client: "Chờ khách trả lời", G3: "Chờ Gate 3", G4: "Chờ Gate 4",
	Building: "Đang dựng", G5: "Chờ CEO tinh chỉnh", G6: "Chờ Gate 6", Done: "Hoàn tất", Closed: "Đóng",
}

func Valid(s Status) bool { _, ok := Labels[s]; return ok }

// Action is the decision enum that replaces free-text approval (BR-03, E3).
type Action string

const (
	Approve        Action = "approve"
	SelectOption   Action = "select_option"
	RequestChanges Action = "request_changes"
	Cancel         Action = "cancel"
)

func ParseAction(s string) (Action, bool) {
	switch a := Action(s); a {
	case Approve, SelectOption, RequestChanges, Cancel:
		return a, true
	}
	return "", false
}

var (
	ErrGateNotOpen      = errors.New("GATE_NOT_OPEN")
	ErrActionNotAllowed = errors.New("ACTION_NOT_ALLOWED")
	ErrFinal            = errors.New("PROJECT_FINAL")
)

// OpenGate is the gate awaiting a CEO decision in a status, or 0.
func OpenGate(s Status) int {
	return map[Status]int{G1: 1, G2: 2, G3: 3, G4: 4, G5: 5, G6: 6}[s]
}

// Allowed lists the actions each Gate accepts (QT-01 §5): Gate 5 only confirms the Master.
var Allowed = map[int][]Action{
	1: {SelectOption, RequestChanges, Cancel},
	2: {SelectOption, RequestChanges, Cancel},
	3: {SelectOption, RequestChanges, Cancel},
	4: {Approve, RequestChanges, Cancel},
	5: {Approve, Cancel},
	6: {Approve, RequestChanges, Cancel},
}

// SkillFor maps a gate to the Skill whose report it reviews.
func SkillFor(gate int) string { return "skill_0" + string(rune('0'+gate)) }

// Outcome is what a valid decision does. Job is the single Skill it opens (BR-04), or "".
type Outcome struct {
	Next Status
	Job  string
}

// Decide validates a decision at a gate for the current status.
func Decide(s Status, g int, a Action) (Outcome, error) {
	if s == Done || s == Closed {
		return Outcome{}, ErrFinal
	}
	if g < 1 || g > 6 || OpenGate(s) != g {
		return Outcome{}, ErrGateNotOpen
	}
	ok := false
	for _, x := range Allowed[g] {
		ok = ok || x == a
	}
	if !ok {
		return Outcome{}, ErrActionNotAllowed
	}
	switch a {
	case Cancel:
		return Outcome{Next: Closed}, nil
	case RequestChanges: // E4: same Skill again, same gate, attempt + 1
		return Outcome{Next: s, Job: SkillFor(g)}, nil
	}
	return map[int]Outcome{
		1: {Next: G2, Job: "skill_02"},
		2: {Next: Client},
		3: {Next: G4, Job: "skill_04"},
		4: {Next: Building, Job: "skill_05"},
		5: {Next: G6, Job: "skill_06"},
		6: {Next: Done},
	}[g], nil
}

// ClientResponse handles "Chờ khách trả lời": agree opens Skill 03, decline closes the project.
func ClientResponse(s Status, agree bool) (Outcome, error) {
	if s != Client {
		return Outcome{}, ErrGateNotOpen
	}
	if agree {
		return Outcome{Next: G3, Job: "skill_03"}, nil
	}
	return Outcome{Next: Closed}, nil
}

// CancelFrom allows closing from any state before Done (QT-01 §7).
func CancelFrom(s Status) error {
	if s == Done || s == Closed {
		return ErrFinal
	}
	return nil
}

// JobAllowed is the BR-09 check a worker runs inside the job transaction before executing a Skill.
func JobAllowed(kind string, s Status) bool {
	need := map[string]Status{"skill_01": G1, "skill_02": G2, "skill_03": G3, "skill_04": G4, "skill_05": Building, "skill_06": G6}
	want, ok := need[kind]
	return ok && want == s
}

// ReportGate is the gate whose report a Skill produces, and the status the project moves to afterwards.
func ReportGate(kind string, s Status) (int, Status) {
	g := int(kind[len(kind)-1] - '0')
	if kind == "skill_05" {
		return 5, G5
	}
	return g, s
}
