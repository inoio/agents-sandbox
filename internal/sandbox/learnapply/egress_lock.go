package learnapply

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// modifyFindingKey is the Select key that accepts a proposed egress lock with
// exceptions.
const modifyFindingKey = "m"

const egressExceptionsPrompt = "Numbers of the hosts to leave out (space- or comma-separated, Enter for none)"

// egressReachabilityNote is the lock dialog's standing note: what the lock
// means and how more destinations get learned. The `--network public` flag
// replaces the lock's profile for that run only, so a learn session started
// with it observes and proposes destinations the lock would otherwise block.
const egressReachabilityNote = "Only these destinations will be reachable. Several providers can be learned by using them in one learn session; " +
	"to learn another provider later, run a learn session with `--network public`."

// maxEgressExceptionAnswers bounds the re-reads of an invalid answer.
const maxEgressExceptionAnswers = 5

// askEgressLock puts a proposed egress lock to the user. allow is its
// allow-list write as the plan resolved it. It reports whether the lock is
// accepted and which hosts an accepted Modify leaves out.
func askEgressLock(
	ui promptUI, finding analyser.Finding, allow *analyser.ConfigKeyWrite, notes []string,
) (bool, []string, error) {
	numbered, lines := numberedDestinations(finding.Evidence, allow)
	choices := []termio.Choice{
		{Key: applyFindingKey, Label: "Apply (accept all, default)", Description: "write the proposed change"},
		{Key: modifyFindingKey, Label: "Modify (accept with exceptions, by number)", Description: "leave hosts out"},
		{Key: skipFindingKey, Label: "Skip", Description: "leave it unchanged"},
	}
	if len(numbered) == 0 {
		choices = slices.Delete(choices, 1, 2)
	}
	// The default applies, so input typed for the agent must not answer.
	ui.DiscardTypeAhead()
	key, err := ui.Select(egressLockPrompt(finding.Evidence, lines, notes), choices, applyFindingKey)
	if err != nil {
		return false, nil, fmt.Errorf("ask to apply the lock: %w", err)
	}
	if key != modifyFindingKey {
		return key == applyFindingKey, nil, nil
	}
	excluded, err := askExcludedHosts(ui, numbered)
	return err == nil, excluded, err
}

// askExcludedHosts reads the numbers of the hosts to leave out, re-reading an
// invalid answer.
func askExcludedHosts(ui promptUI, numbered []string) ([]string, error) {
	prompt := egressExceptionsPrompt
	for range maxEgressExceptionAnswers {
		line, err := ui.Input(prompt, "")
		if err != nil {
			return nil, fmt.Errorf("ask which hosts to leave out: %w", err)
		}
		excluded, invalid, ok := parseEgressExceptions(line, numbered)
		if ok {
			return excluded, nil
		}
		prompt = fmt.Sprintf("%q is not a number from 1 to %d. %s", invalid, len(numbered), egressExceptionsPrompt)
	}
	return nil, fmt.Errorf("too many invalid inputs naming the hosts to leave out")
}

// parseEgressExceptions returns the hosts the numbers of an answer name, or the
// first token that is not a number of the list.
func parseEgressExceptions(line string, numbered []string) ([]string, string, bool) {
	var excluded []string
	for _, token := range strings.FieldsFunc(line, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		// Atoi yields 0 for an unparsable token and the clamped integer for an
		// out-of-range one, so the bounds alone reject both; a token with a
		// nonzero readable number is only invalid when out of range.
		number, _ := strconv.Atoi(token)
		if number < 1 || number > len(numbered) {
			return nil, token, false
		}
		if !slices.Contains(excluded, numbered[number-1]) {
			excluded = append(excluded, numbered[number-1])
		}
	}
	return excluded, "", true
}

// egressLockPrompt renders the lock dialog: the title, the entries, and the
// plan notes. It leaves the write texts out.
func egressLockPrompt(evidence analyser.Evidence, lines, notes []string) string {
	var prompt []string
	if evidence.Summary != "" {
		prompt = append(prompt, capitalize(evidence.Summary))
	}
	prompt = append(prompt, lines...)
	prompt = append(prompt, notes...)
	prompt = append(prompt, egressReachabilityNote, "", "Apply this change?")
	return strings.Join(prompt, "\n")
}

// capitalize upper-cases the first byte of an ASCII summary.
func capitalize(s string) string {
	if s == "" {
		// gomutants:disable-next-line RETURN_ZERO reason="the branch runs only when s is empty, so returning s and returning empty are the same"
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// numberedDestinations renders the entries of a lock and returns the hosts the
// user may leave out, in the order numbered: those the write adds. Entries
// already allowed and denied destinations take no number.
func numberedDestinations(evidence analyser.Evidence, allowWrite *analyser.ConfigKeyWrite) ([]string, []string) {
	var numbered, lines []string
	entry := func(host, suffix string) {
		if !slices.Contains(allowWrite.AddEntries, host) {
			lines = append(lines, "  = "+host+" (already allowed)"+suffix)
			return
		}
		numbered = append(numbered, host)
		lines = append(lines, fmt.Sprintf("  %d. %s%s", len(numbered), host, suffix))
	}
	if len(evidence.Destinations) > 0 {
		observed := "observed by the " + evidence.Channel
		if evidence.Count > 0 {
			observed = fmt.Sprintf("%d requests %s", evidence.Count, observed)
		}
		lines = append(lines, "Allowed ("+observed+"):")
		for _, destination := range evidence.Destinations {
			entry(destination, "")
		}
	}
	for _, host := range allowWrite.LoginHosts {
		entry(host, " (kept for the agent's login)")
	}
	allow, _ := allowWrite.Value.([]string)
	for _, host := range slices.Concat(allow, allowWrite.InheritedEntries) {
		if !slices.Contains(evidence.Destinations, host) && !slices.Contains(allowWrite.LoginHosts, host) {
			lines = append(lines, "  = "+host+" (already allowed)")
		}
	}
	if len(evidence.Denied) > 0 {
		lines = append(lines, "Denied, not allowed:")
		for _, destination := range evidence.Denied {
			lines = append(lines, "  - "+destination)
		}
	}
	return numbered, lines
}

// withEgressExceptions returns the finding with the excluded hosts taken out of
// what its allow-list write adds, for the planner to resolve again.
func withEgressExceptions(finding analyser.Finding, excluded []string) analyser.Finding {
	finding.Writes = slices.Clone(finding.Writes)
	for index, write := range finding.Writes {
		if !addsEntries(write) {
			continue
		}
		carved := *write.ConfigKey()
		// A non-nil list keeps an emptied write additive.
		carved.AddEntries = slices.DeleteFunc(append([]string{}, carved.AddEntries...), func(host string) bool {
			return slices.Contains(excluded, host)
		})
		finding.Writes[index].Action = &carved
	}
	return finding
}
