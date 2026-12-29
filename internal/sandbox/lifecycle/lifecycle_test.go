package lifecycle

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestOrderMatchesSpec pins the run lifecycle order, which mirrors the stage
// vocabulary documented in specs/vm/lifecycle.md. Renaming or reordering a
// stage fails here; keep this list and the doc's table in step.
func TestOrderMatchesSpec(t *testing.T) {
	want := []StageID{
		Preflight,
		UpgradeCheck,
		Prune,
		ResolveIdentity,
		ResolveVersion,
		PlanImage,
		EnsureHome,
		ResolveImageDisposition,
		EnsureImage,
		PlanReconfig,
		EnsureVM,
		SetupSandbox,
		Attach,
	}
	if got := Order(); !slices.Equal(got, want) {
		t.Errorf("Order() = %v, want %v", got, want)
	}
}

func TestRunRecordsStagesInListOrder(t *testing.T) {
	var ran []StageID
	stage := func(id StageID) Stage {
		return Stage{ID: id, Run: func() error { ran = append(ran, id); return nil }}
	}
	ordered := []Stage{stage(EnsureImage), stage(EnsureHome), stage(PlanReconfig)}
	reordered := []Stage{stage(EnsureHome), stage(EnsureImage), stage(PlanReconfig)}

	for _, tc := range []struct {
		name   string
		stages []Stage
		want   []StageID
	}{
		{name: "ordered", stages: ordered, want: []StageID{EnsureImage, EnsureHome, PlanReconfig}},
		{name: "reordered", stages: reordered, want: []StageID{EnsureHome, EnsureImage, PlanReconfig}},
		{name: "removed", stages: ordered[1:], want: []StageID{EnsureHome, PlanReconfig}},
		{name: "added", stages: append(slices.Clone(ordered), stage(EnsureVM)), want: []StageID{EnsureImage, EnsureHome, PlanReconfig, EnsureVM}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran = nil
			trace := &Trace{}
			if err := Run(trace, tc.stages); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := trace.Stages(); !slices.Equal(got, tc.want) {
				t.Errorf("trace = %v, want %v", got, tc.want)
			}
			if diff := cmp.Diff(tc.want, ran); diff != "" {
				t.Errorf("ran = %v, want the stages run in list order %v (-want +got):\n%s", ran, tc.want, diff)
			}
		})
	}
}

func TestRunStopsAtTheFailingStage(t *testing.T) {
	errStage := errors.New("ensure-home failed")
	laterRan := false
	trace := &Trace{}
	err := Run(trace, []Stage{
		{ID: EnsureImage, Run: func() error { return nil }},
		{ID: EnsureHome, Run: func() error { return errStage }},
		{ID: PlanReconfig, Run: func() error { laterRan = true; return nil }},
	})
	if !errors.Is(err, errStage) {
		t.Fatalf("Run error = %v, want %v", err, errStage)
	}
	if laterRan {
		t.Error("a stage after the failing one ran")
	}
	if got, want := trace.Stages(), []StageID{EnsureImage, EnsureHome}; !slices.Equal(got, want) {
		t.Errorf("trace = %v, want the failing stage recorded last %v", got, want)
	}
}

func TestNilTraceRecordsNothing(t *testing.T) {
	var trace *Trace
	trace.Record(Preflight)
	if got := trace.Stages(); got != nil {
		t.Errorf("nil trace Stages() = %v, want nil", got)
	}
	if err := Run(nil, []Stage{{ID: Preflight, Run: func() error { return nil }}}); err != nil {
		t.Errorf("Run with a nil trace: %v", err)
	}
}

func TestStagesReturnsACopy(t *testing.T) {
	trace := &Trace{}
	trace.Record(Preflight)
	trace.Stages()[0] = Attach
	if got := trace.Stages(); !slices.Equal(got, []StageID{Preflight}) {
		t.Errorf("trace = %v after mutating a returned slice, want it unchanged", got)
	}
}
