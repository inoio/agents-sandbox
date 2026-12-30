package transfer

import (
	"strings"
	"testing"
)

func TestSelectionListSwitchesTheNumberedItemsInOrder(t *testing.T) {
	list := NewSelectionList(
		[]SelectionState{SelectionUndecided, SelectionTake, SelectionLeave},
		[]int{1, 2, 0},
	)

	if got := list.Numbered(); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 0 {
		t.Fatalf("numbered = %v, want [1 2 0]", got)
	}
	if !list.Switch("1 2-3") {
		t.Fatal("Switch rejected valid numbers")
	}
	for index, want := range []SelectionState{SelectionTake, SelectionLeave, SelectionTake} {
		if got := list.State(index); got != want {
			t.Errorf("state[%d] = %v, want %v", index, got, want)
		}
		if !list.chosen[index] {
			t.Errorf("chosen[%d] = false after switching its number", index)
		}
	}
	if got := list.Selected(); len(got) != 2 || got[0] != 2 || got[1] != 0 {
		t.Errorf("selected = %v, want [2 0] in number order", got)
	}
}

func TestSelectionListRejectsInvalidNumbersWithoutSwitchingAnyItem(t *testing.T) {
	list := NewSelectionList(
		[]SelectionState{SelectionTake, SelectionLeave},
		[]int{0, 1},
	)

	if list.Switch("1 3") {
		t.Fatal("Switch accepted a number outside the list")
	}
	if list.State(0) != SelectionTake || list.State(1) != SelectionLeave || list.chosen[0] || list.chosen[1] {
		t.Fatalf("invalid input changed the list: states %v, chosen %v/%v",
			[]SelectionState{list.State(0), list.State(1)}, list.chosen[0], list.chosen[1])
	}
}

func TestSelectionListSettleUpdatesRecommendationsWithoutOverwritingAChoice(t *testing.T) {
	list := NewSelectionList(
		[]SelectionState{SelectionUndecided, SelectionTake, SelectionTake},
		[]int{0, 1, 2},
	)
	if !list.Switch("2") {
		t.Fatal("Switch rejected a valid number")
	}

	if !list.Settle(0, SelectionLeave) {
		t.Fatal("Settle did not apply the new recommendation to an undecided item")
	}
	if list.Settle(1, SelectionTake) {
		t.Fatal("Settle overwrote the user's choice")
	}
	if !list.Settle(2, SelectionLeave) {
		t.Fatal("Settle did not apply the new recommendation to an unchosen item")
	}
	if got, want := []SelectionState{list.State(0), list.State(1), list.State(2)},
		[]SelectionState{
			SelectionLeave,
			SelectionLeave,
			SelectionLeave,
		}; got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("settled states = %v, want %v", got, want)
	}
}

func TestSelectionListChooseRecordsTheStateAndChoice(t *testing.T) {
	list := NewSelectionList([]SelectionState{SelectionLeave}, []int{0})

	list.Choose(0, SelectionTake)

	if list.State(0) != SelectionTake || !list.chosen[0] {
		t.Fatalf("Choose did not record take: state %v, chosen %v", list.State(0), list.chosen[0])
	}
}

func TestSelectionListLeaveOutForcesTheItemOutUntilTheRecommendationChanges(t *testing.T) {
	list := NewSelectionList([]SelectionState{SelectionTake}, []int{0})

	if !list.LeaveOut(0) {
		t.Fatal("LeaveOut did not leave the invalid item out")
	}
	if list.chosen[0] {
		t.Fatal("LeaveOut marked an invalid item as chosen by the user")
	}
	if list.State(0) != SelectionLeave {
		t.Errorf("invalid item state = %v, want SelectionLeave", list.State(0))
	}
	if list.LeaveOut(0) {
		t.Fatal("LeaveOut reported a change when already left out")
	}
	if !list.Settle(0, SelectionTake) || list.State(0) != SelectionTake {
		t.Fatal("Settle did not restore a recommendation for an unchosen item")
	}
	list.Choose(0, SelectionTake)
	if !list.LeaveOut(0) || list.State(0) != SelectionLeave {
		t.Fatal("LeaveOut did not override a chosen item")
	}
	if list.Settle(0, SelectionTake) || list.State(0) != SelectionLeave {
		t.Fatal("Settle restored a recommendation over a chosen item")
	}
}

func TestSelectionTextUsesSharedLineAndByteLimits(t *testing.T) {
	if SelectionMaxLines != 200 {
		t.Fatalf("SelectionMaxLines = %d, want 200", SelectionMaxLines)
	}
	if SelectionMaxBytes != 16384 {
		t.Fatalf("SelectionMaxBytes = %d, want 16384", SelectionMaxBytes)
	}
	if SelectionTextTooLong(strings.Repeat("x", SelectionMaxBytes)) {
		t.Error("text at the byte limit was refused")
	}
	if !SelectionTextTooLong(strings.Repeat("x", SelectionMaxBytes+1)) {
		t.Error("text over the byte limit was accepted")
	}
	if SelectionTextTooLong(strings.Repeat("line\n", SelectionMaxLines-1)) {
		t.Error("text below the line limit was refused")
	}
	if !SelectionTextTooLong(strings.Repeat("line\n", SelectionMaxLines)) {
		t.Error("text at the line limit was accepted")
	}
}

func TestSelectionListNewDropsInvalidAndDuplicateNumbers(t *testing.T) {
	list := NewSelectionList(
		[]SelectionState{SelectionTake, SelectionLeave},
		[]int{-1, 2, 0, 0, 1, 2},
	)

	got := list.Numbered()
	if len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Fatalf("numbered = %v, want [0 1]", got)
	}
}

func TestSelectionListSettleDoesNotReportAChangeForTheSameState(t *testing.T) {
	list := NewSelectionList([]SelectionState{SelectionTake}, []int{0})

	if list.Settle(0, SelectionTake) {
		t.Error("Settle reported a change when the recommendation matched")
	}
	left := NewSelectionList([]SelectionState{SelectionLeave}, []int{0})
	if left.Settle(0, SelectionLeave) {
		t.Error("Settle reported a change when the recommendation matched")
	}
}

func TestParseSelectionNumbersHandlesSeparatorsRangesAndBounds(t *testing.T) {
	numbers, ok := ParseSelectionNumbers("1 5-7, 2,2", 7)
	if !ok {
		t.Fatal("ParseSelectionNumbers rejected valid numbers")
	}
	want := []int{1, 5, 6, 7, 2}
	if len(numbers) != len(want) {
		t.Fatalf("numbers = %v, want %v", numbers, want)
	}
	for index := range want {
		if numbers[index] != want[index] {
			t.Fatalf("numbers = %v, want %v", numbers, want)
		}
	}
	empty, ok := ParseSelectionNumbers("", 7)
	if !ok || len(empty) != 0 {
		t.Fatalf("ParseSelectionNumbers(\"\") = %v, %v; want no numbers, true", empty, ok)
	}
	for _, text := range []string{"0", "-1", "8", "7-6", "x", "1-", "2-"} {
		if _, ok := ParseSelectionNumbers(text, 7); ok {
			t.Errorf("ParseSelectionNumbers(%q) was accepted", text)
		}
	}
}
