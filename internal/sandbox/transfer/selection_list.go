package transfer

import (
	"slices"
	"strconv"
	"strings"
)

const (
	// SelectionMaxLines bounds how much one numbered selection can offer.
	SelectionMaxLines = 200
	// SelectionMaxBytes bounds the bytes in one numbered selection.
	SelectionMaxBytes = 16 << 10
)

// SelectionState is where a numbered setting stands in an import or save
// selection.
type SelectionState uint8

const (
	SelectionTake SelectionState = iota
	SelectionLeave
	SelectionUndecided
)

// SelectionList owns the shared numbering and state for import and save lines.
type SelectionList struct {
	states   []SelectionState
	chosen   []bool
	numbered []int
}

// NewSelectionList makes a list with the given numbered items, in display
// order. states and numbered are copied.
func NewSelectionList(states []SelectionState, numbered []int) *SelectionList {
	validNumbers := make([]int, 0, len(numbered))
	for _, index := range numbered {
		if index < 0 || index >= len(states) || slices.Contains(validNumbers, index) {
			continue
		}
		validNumbers = append(validNumbers, index)
	}
	return &SelectionList{
		states:   slices.Clone(states),
		chosen:   make([]bool, len(states)),
		numbered: validNumbers,
	}
}

// Numbered returns the item indexes in display order.
func (list *SelectionList) Numbered() []int { return slices.Clone(list.numbered) }

// State returns an item's current state.
func (list *SelectionList) State(index int) SelectionState { return list.states[index] }

// Choose records an explicit choice for an item.
func (list *SelectionList) Choose(index int, state SelectionState) {
	list.states[index] = state
	list.chosen[index] = true
}

// Settle follows a new recommendation until the user chose the item. It
// reports whether the item's state changed.
func (list *SelectionList) Settle(index int, recommendation SelectionState) bool {
	if list.chosen[index] || list.states[index] == recommendation {
		return false
	}
	list.states[index] = recommendation
	return true
}

// LeaveOut leaves an item out, overriding an earlier choice, without marking
// it as chosen. It reports whether the item's state changed.
func (list *SelectionList) LeaveOut(index int) bool {
	if list.states[index] == SelectionLeave {
		return false
	}
	list.states[index] = SelectionLeave
	return true
}

// Switch flips the numbered items such as "1 5-7". An invalid number switches
// nothing. A switched undecided item becomes selected.
func (list *SelectionList) Switch(numbers string) bool {
	positions, ok := ParseSelectionNumbers(numbers, len(list.numbered))
	if !ok {
		return false
	}
	for _, position := range positions {
		index := list.numbered[position-1]
		list.chosen[index] = true
		if list.states[index] == SelectionTake {
			list.states[index] = SelectionLeave
		} else {
			list.states[index] = SelectionTake
		}
	}
	return true
}

// Selected returns the selected item indexes in display order. Undecided
// import items are deliberately excluded; save lines must be explicitly
// preselected or switched on.
func (list *SelectionList) Selected() []int {
	var selected []int
	for _, index := range list.numbered {
		if list.states[index] == SelectionTake {
			selected = append(selected, index)
		}
	}
	return selected
}

// ParseSelectionNumbers returns the distinct numbers and ranges in text, each
// from 1 to highest; false when any number is outside that range.
func ParseSelectionNumbers(text string, highest int) ([]int, bool) {
	var numbers []int
	for _, field := range strings.FieldsFunc(text, func(character rune) bool {
		return character == ' ' || character == ','
	}) {
		from, to, isRange := strings.Cut(field, "-")
		if !isRange {
			to = from
		}
		// A failed Atoi returns 0 or an integer limit, which the bounds refuse.
		first, _ := strconv.Atoi(from)
		last, _ := strconv.Atoi(to)
		if first < 1 || last > highest || first > last {
			return nil, false
		}
		for number := first; number <= last; number++ {
			if !slices.Contains(numbers, number) {
				numbers = append(numbers, number)
			}
		}
	}
	return numbers, true
}

// SelectionTextTooLong reports whether a numbered selection exceeds its shared
// line or byte limit.
func SelectionTextTooLong(text string) bool {
	return strings.Count(text, "\n") >= SelectionMaxLines || len(text) > SelectionMaxBytes
}
