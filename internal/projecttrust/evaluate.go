package projecttrust

import (
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// ChangeStatus names how an input differs from the approved projection.
type ChangeStatus string

// The change statuses.
const (
	StatusAdded    ChangeStatus = "new"
	StatusRemoved  ChangeStatus = "removed"
	StatusModified ChangeStatus = "changed"
)

// maxDiffCells bounds the line diff's table; inputs whose line counts multiply
// past it are shown as the whole old and new content.
const maxDiffCells = 1_000_000

// Change is one input that differs from the approved projection, with its
// differing entries as "- old" and "+ new" lines in order.
type Change struct {
	Path   string
	Kind   InputKind
	Status ChangeStatus
	Lines  []string
}

// Decision is the gate's verdict on the current projection.
type Decision struct {
	Approved bool
	// FirstApproval reports that nothing was approved before, so the change
	// list is all new configuration rather than a change since a previous
	// approval that never happened.
	FirstApproval bool
	Changes       []Change
	Current       Projection
}

// Evaluate compares the current projection with the recorded approval (the zero
// value when there is none). An empty projection and one matching the recorded
// approval — by digest, or input for input once the approval is normalized — are
// approved; otherwise every added, removed, and modified input is a change,
// sorted by path and kind.
func Evaluate(current Projection, approved state.ApprovedProjectLayer) Decision {
	if current.Empty() || approved.Digest == current.Digest() {
		return Decision{Approved: true, FirstApproval: false, Changes: nil, Current: current}
	}
	previousInputs := fromApproval(approved).Inputs
	firstApproval := len(previousInputs) == 0
	previous := map[string]Input{}
	for _, input := range previousInputs {
		previous[input.key()] = input
	}
	var changes []Change
	for _, input := range current.Inputs {
		before, existed := previous[input.key()]
		delete(previous, input.key())
		switch {
		case !existed:
			changes = append(changes, Change{
				Path: input.Path, Kind: input.Kind, Status: StatusAdded, Lines: prefixed("+ ", input.Entries),
			})
		case !slices.Equal(before.Entries, input.Entries) || before.Digest != input.Digest:
			changes = append(changes, Change{
				Path:   input.Path,
				Kind:   input.Kind,
				Status: StatusModified,
				Lines:  changedLines(before, input),
			})
		}
	}
	for _, input := range previous {
		changes = append(changes, Change{
			Path: input.Path, Kind: input.Kind, Status: StatusRemoved, Lines: prefixed("- ", input.Entries),
		})
	}
	if len(changes) == 0 {
		// The recorded digest can differ while the inputs, normalized, match: an
		// approval saved before empty inputs were dropped carries an input the
		// current projection does not. Nothing distinguishes the two, so approve.
		return Decision{Approved: true, FirstApproval: false, Changes: nil, Current: current}
	}
	slices.SortFunc(changes, func(a, b Change) int {
		return strings.Compare(a.Path+"\x00"+string(a.Kind), b.Path+"\x00"+string(b.Kind))
	})
	return Decision{Approved: false, FirstApproval: firstApproval, Changes: changes, Current: current}
}

// bytesChangedNote is shown for a file whose bytes changed in a way its lines
// do not show.
const bytesChangedNote = "(the file's bytes changed outside the lines shown)"

func changedLines(before, after Input) []string {
	if lines := lineDiff(before.Entries, after.Entries); len(lines) > 0 {
		return lines
	}
	return []string{bytesChangedNote}
}

// lineDiff lists the removed entries as "- entry" and the added ones as
// "+ entry", in order, from a longest common subsequence, so a moved or repeated
// line shows. Inputs too long to diff are shown whole.
func lineDiff(before, after []string) []string {
	if len(before)*len(after) > maxDiffCells {
		return append(prefixed("- ", before), prefixed("+ ", after)...)
	}
	// common[i][j] is the length of the longest common subsequence of
	// before[i:] and after[j:]. The extra sentinel row and column are appended
	// after the zero rows are allocated, keeping the allocation sizes free of
	// an unchecked length increment.
	common := make([][]int, len(before))
	for i := range common {
		common[i] = diffRow(len(after))
	}
	common = append(common, diffRow(len(after)))
	for i, beforeLine := range slices.Backward(before) {
		for j, afterLine := range slices.Backward(after) {
			if beforeLine == afterLine {
				// gomutants:disable-next-line INTEGER_INCREMENT reason="any positive step scales every table value alike, so each comparison the walk makes, and the diff, stays the same"
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var lines []string
	i, j := 0, 0
	for i < len(before) && j < len(after) {
		switch {
		case before[i] == after[j]:
			i++
			j++
		// gomutants:disable-next-line INTEGER_DECREMENT reason="on a mismatch common[i][j] is the max of common[i+1][j] and common[i][j+1], so comparing with common[i][j] decides the same way"
		case common[i+1][j] >= common[i][j+1]:
			lines = append(lines, "- "+before[i])
			i++
		default:
			lines = append(lines, "+ "+after[j])
			j++
		}
	}
	lines = append(lines, prefixed("- ", before[i:])...)
	return append(lines, prefixed("+ ", after[j:])...)
}

// diffRow returns a zero row with the trailing sentinel column. The sentinel is
// appended after the row allocation, so no allocation size is computed as
// len+1 and cannot overflow.
func diffRow(width int) []int {
	row := make([]int, width)
	return append(row, 0)
}

func prefixed(prefix string, entries []string) []string {
	var lines []string
	for _, entry := range entries {
		lines = append(lines, prefix+entry)
	}
	return lines
}

// fromApproval converts a recorded approval back into the projection it
// approved, normalized: an approval saved before empty inputs were dropped
// carries an input the current projection no longer produces, so an input whose
// entries are empty is dropped here too and cannot read as a removed input.
func fromApproval(approval state.ApprovedProjectLayer) Projection {
	var inputs []Input
	for _, input := range approval.Inputs {
		if len(input.Entries) == 0 {
			continue
		}
		inputs = append(inputs, Input{
			Path: input.Path, Kind: InputKind(input.Kind), Entries: input.Entries, Digest: input.Digest,
		})
	}
	return Projection{Inputs: inputs, reads: nil, groupDirIdentity: nil, groupHomeSources: nil}
}

// toApproval converts a projection into the record that approves it.
func toApproval(projection Projection) state.ApprovedProjectLayer {
	var inputs []state.TrustedInput
	for _, input := range projection.Inputs {
		inputs = append(inputs, state.TrustedInput{
			Path: input.Path, Kind: string(input.Kind), Entries: input.Entries, Digest: input.Digest,
		})
	}
	return state.ApprovedProjectLayer{Digest: projection.Digest(), Inputs: inputs}
}
