package contextfabric

// Arm matrix for the engine-committed anchor hint bridge and the confirmed
// anchor pool fallback (CHAOS-9320). Each row is one follow-up turn driven
// through the real Engine.Investigate; the pinned strings are what the engine
// handed the graph port (confirmed anchor selection, scope anchor kind, carried
// hint) and what the anchor binding line recorded. A confirmed anchor reaches
// resolution from two sources: a redeemed ancr_ receipt (structure.go
// confirmedAnchorSelection, first loop) and the remembered ledger entry (second
// loop). Both are driven.

import (
	"context"
	"fmt"
	"testing"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

func anchorValid(context.Context, string, contractsv1.ContextFabricSubjectKind, string, string) (bool, AnchorVerificationReason) {
	return true, AnchorVerificationValid
}

func anchorMemberValid(context.Context, storage.Principal, RequestedScope, ResolvedGraphBinding, contractsv1.ContextFabricSubjectKind, string, string) (bool, AnchorVerificationReason) {
	return true, AnchorVerificationValid
}

type armSeen struct {
	anchorSelected bool
	anchor, scope  string
	carried        string
	admission      string
	carry          string
	boundKind      string
}

func (s armSeen) String() string {
	return fmt.Sprintf("anchor=%s scope=%q carried=%s admission=%s carry=%s boundKind=%s", s.anchor, s.scope, s.carried, s.admission, s.carry, s.boundKind)
}

func observeArm(rig *anchorProbeRig, line AnchorBindingTransitionEvent) armSeen {
	call := rig.graph.calls[len(rig.graph.calls)-1]
	seen := armSeen{anchor: "nil", scope: string(call.scopeKind), carried: "none", admission: string(line.Admission), carry: string(line.BoundAnchorCarry), boundKind: string(line.BoundAnchorKind)}
	if call.anchor != nil {
		seen.anchorSelected = true
		seen.anchor = string(call.anchor.Kind) + "/" + call.anchor.CanonicalID
	}
	if hints := carriedHintsOf(rig); len(hints) == 1 {
		seen.carried = string(hints[0].Kind) + "/" + hints[0].ID
	}
	return seen
}

type ledgerArm struct {
	modelKind                   SubjectKind
	carryOn, countOn            bool
	state                       string
	anchor, scope, carried      string
	admission, carry, boundKind string
}

func (a ledgerArm) want() armSeen {
	return armSeen{anchorSelected: a.anchor != "nil", anchor: a.anchor, scope: a.scope, carried: a.carried, admission: a.admission, carry: a.carry, boundKind: a.boundKind}
}

// ledgerArms: turn one proves alpha (ledger anchor + binding); turn two is
// the follow-up. state: admitted = same question under the parent with the
// binding readable; absent = the parent's binding removed (a snapshot saved
// before the binding); changed = a different question, which refuses the carry.
var ledgerArms = []ledgerArm{
	{"", false, false, "admitted", "repository/repository:probe-alpha", "", "repository/repository:probe-alpha", "admitted", "switch_off", "switch_off"},
	{"", false, false, "absent", "repository/repository:probe-alpha", "", "repository/repository:probe-alpha", "not_applicable", "switch_off", "switch_off"},
	{"", false, false, "changed", "nil", "", "none", "refused_question_changed", "switch_off", "switch_off"},
	{"", false, true, "admitted", "repository/repository:probe-alpha", "repository", "repository/repository:probe-alpha", "admitted", "switch_off", "applied_carried"},
	{"", false, true, "absent", "repository/repository:probe-alpha", "", "repository/repository:probe-alpha", "not_applicable", "switch_off", "none"},
	{"", false, true, "changed", "nil", "", "none", "refused_question_changed", "switch_off", "none"},
	{"", true, false, "admitted", "repository/repository:probe-alpha", "", "repository/repository:probe-alpha", "admitted", "injected", "switch_off"},
	{"", true, false, "absent", "nil", "", "none", "not_applicable", "none", "switch_off"},
	{"", true, false, "changed", "nil", "", "none", "admitted_follow_up", "follow_up_offered", "switch_off"},
	{"", true, true, "admitted", "repository/repository:probe-alpha", "repository", "repository/repository:probe-alpha", "admitted", "injected", "applied_carried"},
	{"", true, true, "absent", "nil", "", "none", "not_applicable", "none", "none"},
	{"", true, true, "changed", "nil", "", "none", "admitted_follow_up", "follow_up_offered", "none"},
	{SubjectProject, false, false, "admitted", "repository/repository:probe-alpha", "project", "repository/repository:probe-alpha", "admitted", "switch_off", "switch_off"},
	{SubjectProject, false, false, "absent", "repository/repository:probe-alpha", "project", "repository/repository:probe-alpha", "not_applicable", "switch_off", "switch_off"},
	{SubjectProject, false, false, "changed", "nil", "project", "none", "refused_question_changed", "switch_off", "switch_off"},
	{SubjectProject, false, true, "admitted", "repository/repository:probe-alpha", "repository", "repository/repository:probe-alpha", "admitted", "switch_off", "applied_carried"},
	{SubjectProject, false, true, "absent", "repository/repository:probe-alpha", "project", "repository/repository:probe-alpha", "not_applicable", "switch_off", "none"},
	{SubjectProject, false, true, "changed", "nil", "project", "none", "refused_question_changed", "switch_off", "none"},
	{SubjectProject, true, false, "admitted", "repository/repository:probe-alpha", "project", "repository/repository:probe-alpha", "admitted", "injected", "switch_off"},
	{SubjectProject, true, false, "absent", "nil", "project", "none", "not_applicable", "none", "switch_off"},
	{SubjectProject, true, false, "changed", "nil", "project", "none", "admitted_follow_up", "follow_up_offered", "switch_off"},
	{SubjectProject, true, true, "admitted", "repository/repository:probe-alpha", "repository", "repository/repository:probe-alpha", "admitted", "injected", "applied_carried"},
	{SubjectProject, true, true, "absent", "nil", "project", "none", "not_applicable", "none", "none"},
	{SubjectProject, true, true, "changed", "nil", "project", "none", "admitted_follow_up", "follow_up_offered", "none"},
}

func runLedgerArm(t *testing.T, a ledgerArm) armSeen {
	t.Helper()
	o := carryTurnOptions{carryOn: a.carryOn, countOn: a.countOn, before: func(r *anchorProbeRig) { r.interpreter.read(a.modelKind, false) }}
	switch a.state {
	case "absent":
		o.edit = mutateStoredBindings(func(s *PersistedSemanticState) { setBindingMember(s, nil) })
	case "changed":
		o.mutate = func(r *InvestigationRequest) { r.Question += " Include the drivers." }
	}
	rig, _, two := bindingCarryTurnsWith(t, o, emptyProbeResponse())
	return observeArm(rig, two.transitions[0])
}

// TestTheLedgerAnchorArmsHandTheResolverTheirCurrentInputs pins, for every
// COUNT x CARRY x binding-state x model-kind arm, the inputs of the bridge (carry
// off: the ledger hint) and of the scope the pool fallback decides on.
func TestTheLedgerAnchorArmsHandTheResolverTheirCurrentInputs(t *testing.T) {
	for _, a := range ledgerArms {
		name := fmt.Sprintf("model=%q/carry=%v/count=%v/%s", a.modelKind, a.carryOn, a.countOn, a.state)
		t.Run(name, func(t *testing.T) {
			if got, want := runLedgerArm(t, a), a.want(); got != want {
				t.Fatalf("handed the resolver\n got %s\nwant %s", got, want)
			}
		})
	}
}

type receiptArm struct {
	modelKind                   SubjectKind
	carryOn, countOn            bool
	anchor, scope, carried      string
	admission, carry, boundKind string
}

func (a receiptArm) want() armSeen {
	return armSeen{anchorSelected: true, anchor: a.anchor, scope: a.scope, carried: a.carried, admission: a.admission, carry: a.carry, boundKind: a.boundKind}
}

// receiptArms: turn three redeems the anchor receipt turn two offered, so the
// confirmed anchor comes from the receipt (structure.go confirmedAnchorSelection
// first loop), never from the ledger.
var receiptArms = []receiptArm{
	{SubjectRepository, false, false, "repository/repository:need-r2", "repository", "none", "admitted", "switch_off", "switch_off"},
	{SubjectRepository, false, true, "repository/repository:need-r2", "repository", "none", "admitted", "switch_off", "agrees"},
	{SubjectRepository, true, false, "repository/repository:need-r2", "repository", "none", "admitted", "receipt_superseded", "switch_off"},
	{SubjectRepository, true, true, "repository/repository:need-r2", "repository", "none", "admitted", "receipt_superseded", "agrees"},
	{"", false, false, "repository/repository:need-r2", "", "none", "admitted", "switch_off", "switch_off"},
	{"", false, true, "repository/repository:need-r2", "repository", "none", "admitted", "switch_off", "applied_receipt"},
	{"", true, false, "repository/repository:need-r2", "", "none", "admitted", "receipt_superseded", "switch_off"},
	{"", true, true, "repository/repository:need-r2", "repository", "none", "admitted", "receipt_superseded", "applied_receipt"},
	{SubjectProject, false, false, "repository/repository:need-r2", "project", "none", "admitted", "switch_off", "switch_off"},
	{SubjectProject, false, true, "repository/repository:need-r2", "repository", "none", "admitted", "switch_off", "applied_receipt"},
	{SubjectProject, true, false, "repository/repository:need-r2", "project", "none", "admitted", "receipt_superseded", "switch_off"},
	{SubjectProject, true, true, "repository/repository:need-r2", "repository", "none", "admitted", "receipt_superseded", "applied_receipt"},
	{SubjectTeam, false, false, "repository/repository:need-r2", "", "none", "admitted", "switch_off", "switch_off"},
	{SubjectTeam, false, true, "repository/repository:need-r2", "repository", "none", "admitted", "switch_off", "applied_receipt"},
	{SubjectTeam, true, false, "repository/repository:need-r2", "", "none", "admitted", "receipt_superseded", "switch_off"},
	{SubjectTeam, true, true, "repository/repository:need-r2", "repository", "none", "admitted", "receipt_superseded", "applied_receipt"},
}

func runReceiptArm(t *testing.T, a receiptArm) armSeen {
	t.Helper()
	rig, _, two := bindingCarryTurnsWith(t, carryTurnOptions{carryOn: a.carryOn, countOn: a.countOn}, anchorOfferingResponse())
	if two.result.StructureNeeds == nil || len(two.result.StructureNeeds.AnchorOptions) != 1 {
		t.Fatalf("premise: turn two must offer one anchor, got %+v", two.result.StructureNeeds)
	}
	rig.engine.anchorVerifier = anchorValid
	rig.engine.anchorMembershipVerifier = anchorMemberValid
	rig.interpreter.read(a.modelKind, false)
	request := continuingNeedTurnAgain(needTurnRequest("request_carry_three", true), needTurnRequest("request_carry_two", true), two.result.ResultID)
	request.PriorAnchorReceipts = []BoundSubjectReceipt{{ResultID: two.result.ResultID, ReceiptID: two.result.StructureNeeds.AnchorOptions[0].ReceiptID}}
	three := rig.turn(t, request, emptyProbeResponse())
	return observeArm(rig, three.transitions[0])
}

// TestARedeemedAnchorReceiptArmsHandTheResolverTheirCurrentInputs is the
// receipt-sourced counterpart of the ledger table above.
func TestARedeemedAnchorReceiptArmsHandTheResolverTheirCurrentInputs(t *testing.T) {
	for _, a := range receiptArms {
		name := fmt.Sprintf("model=%q/carry=%v/count=%v", a.modelKind, a.carryOn, a.countOn)
		t.Run(name, func(t *testing.T) {
			if got, want := runReceiptArm(t, a), a.want(); got != want {
				t.Fatalf("handed the resolver\n got %s\nwant %s", got, want)
			}
		})
	}
}

// TestAnAnchorSelectionNeverReachesResolutionWithoutAScopeKindOnceCountIsOn
// states what the two tables mean for the pool fallback: the fallback only
// runs when the scope kind is empty and an anchor selection exists. With COUNT
// off such an input exists (from the ledger and from a redeemed receipt); with
// COUNT on and CARRY on none does; with COUNT on and CARRY off only the ledger
// arm with no admitted binding still hands one.
func TestAnAnchorSelectionNeverReachesResolutionWithoutAScopeKindOnceCountIsOn(t *testing.T) {
	reached := map[string]bool{}
	note := func(source string, carry, count, hit bool) {
		key := fmt.Sprintf("%s/carry=%v/count=%v", source, carry, count)
		reached[key] = reached[key] || hit
	}
	for _, a := range ledgerArms {
		note("ledger", a.carryOn, a.countOn, a.want().anchorSelected && a.scope == "")
	}
	for _, a := range receiptArms {
		note("receipt", a.carryOn, a.countOn, a.scope == "")
	}
	want := map[string]bool{
		"ledger/carry=false/count=false": true, "ledger/carry=true/count=false": true,
		"ledger/carry=false/count=true": true, "ledger/carry=true/count=true": false,
		"receipt/carry=false/count=false": true, "receipt/carry=true/count=false": true,
		"receipt/carry=false/count=true": false, "receipt/carry=true/count=true": false,
	}
	for key, w := range want {
		if reached[key] != w {
			t.Errorf("%s: fallback inputs reachable = %v, want %v", key, reached[key], w)
		}
	}
}
