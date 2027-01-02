package learnapply

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// modifyFindingKey is the Select key that accepts a proposed egress lock with
// exceptions: the user names the numbered hosts to leave out.
const modifyFindingKey = "m"

// egressExceptionsPrompt reads the numbers to leave out. An empty answer
// leaves no host out.
const egressExceptionsPrompt = "Numbers of the hosts to leave out (space- or comma-separated; Enter for all):"

// maxEgressExceptionAnswers bounds the re-reads of an invalid answer, like
// Select bounds its retries.
const maxEgressExceptionAnswers = 5

// exceptionsInput is the capability the Modify choice needs: reading a
// free-text answer. The production UI is termio.Prompter; a UI without it
// offers only Apply and Skip.
type exceptionsInput interface {
	Input(prompt, defaultValue string) (string, error)
}

// askEgressLock puts a proposed egress lock to the user. allow is its
// additive allow-list write, already resolved to the list the plan would
// write. It reports whether the lock is accepted and the numbered hosts an
// accepted Modify leaves out, so the applier writes the list without them. End
// of input, or too many invalid number lines, returns the error the caller
// reports as a failure.
func askEgressLock(
	ui selectUI, finding analyser.Finding, allow *analyser.ConfigKeyWrite, notes []string,
) (bool, []string, error) {
	if allow == nil {
		return false, nil, fmt.Errorf("the finding proposes no egress lock")
	}
	numbered, lines := numberedDestinations(finding.Evidence, allow)
	exceptions, canModify := ui.(exceptionsInput)
	choices := []termio.Choice{
		{Key: applyFindingKey, Label: "Apply (accept all, default)", Description: "write the proposed change"},
	}
	if canModify && len(numbered) > 0 {
		choices = append(choices, termio.Choice{
			Key:         modifyFindingKey,
			Label:       "Modify (accept with exceptions, by number)",
			Description: "leave the numbered hosts out",
		})
	}
	choices = append(choices, termio.Choice{
		Key:         skipFindingKey,
		Label:       "Skip",
		Description: "leave it unchanged",
	})
	key, err := ui.Select(egressLockPrompt(finding.Evidence, lines, notes), choices, applyFindingKey)
	if err != nil {
		return false, nil, fmt.Errorf("ask to apply the lock: %w", err)
	}
	switch key {
	case applyFindingKey:
		return true, nil, nil
	case skipFindingKey:
		return false, nil, nil
	case modifyFindingKey:
		excluded, err := askExcludedHosts(exceptions, numbered)
		if err != nil {
			return false, nil, err
		}
		return true, excluded, nil
	default:
		return false, nil, nil
	}
}

// askExcludedHosts reads which numbered hosts the user leaves out. An empty
// answer excludes nothing; every answer is space- or comma-separated numbers
// from the list, re-read until a valid one (or five invalid answers, which fail
// the finding).
func askExcludedHosts(input exceptionsInput, numbered []string) ([]string, error) {
	prompt := egressExceptionsPrompt
	for range maxEgressExceptionAnswers {
		line, err := input.Input(prompt, "")
		if err != nil {
			return nil, fmt.Errorf("ask which hosts to leave out: %w", err)
		}
		excluded, invalid, ok := parseEgressExceptions(line, numbered)
		if ok {
			return excluded, nil
		}
		prompt = fmt.Sprintf(
			"%q is not a number from 1 to %d. %s",
			invalid, len(numbered), egressExceptionsPrompt,
		)
	}
	return nil, fmt.Errorf("too many invalid inputs naming the hosts to leave out")
}

// parseEgressExceptions splits an answer into the hosts those numbers leave
// out, deduplicated, and reports whether it parsed. It returns false (and the
// offending token) when a token is not a number from 1 to the list's length.
func parseEgressExceptions(line string, numbered []string) ([]string, string, bool) {
	var excluded []string
	for _, token := range strings.FieldsFunc(line, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	}) {
		number, err := strconv.Atoi(token)
		if err != nil || number < 1 || number > len(numbered) {
			return nil, token, false
		}
		entry := numbered[number-1]
		if !containsFold(excluded, entry) {
			excluded = append(excluded, entry)
		}
	}
	return excluded, "", true
}

// egressLockPrompt renders the question a proposed egress lock is accepted
// through: its title capitalized, the numbered entries it would add, the
// entries already allowed and the denied destinations apart, and each plan
// note. It renders no write text: the lock statements the list replaces are
// scanner claims, and the entries are what the user judges.
func egressLockPrompt(evidence analyser.Evidence, lines, notes []string) string {
	var prompt []string
	if evidence.Summary != "" {
		prompt = append(prompt, capitalize(evidence.Summary))
	}
	prompt = append(prompt, lines...)
	prompt = append(prompt, notes...)
	prompt = append(prompt, "", "Apply this change?")
	return strings.Join(prompt, "\n")
}

// capitalize upper-cases s's first byte, the one rendering lowercase summaries
// need as dialog titles.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// numberedDestinations renders the destinations a lock rests on and returns the
// hosts the user may leave out, in the order rendered: each used destination
// and each login host kept for the agent's login is numbered once, while the
// entries already allowed and the denied destinations stay unnumbered, because
// the write keeps them or never allows them.
func numberedDestinations(
	evidence analyser.Evidence, allowWrite *analyser.ConfigKeyWrite,
) ([]string, []string) {
	var numbered, lines []string
	number := func(entry string) int {
		if containsFold(numbered, entry) {
			return 0
		}
		numbered = append(numbered, entry)
		return len(numbered)
	}
	entryLine := func(index int, entry, suffix string) string {
		if index > 0 {
			return fmt.Sprintf("  %d. %s%s", index, entry, suffix)
		}
		return "  + " + entry + suffix
	}
	if len(evidence.Destinations) > 0 {
		observed := "observed by the " + evidence.Channel
		if evidence.Count > 0 {
			observed = fmt.Sprintf("%d requests %s", evidence.Count, observed)
		}
		lines = append(lines, "Allowed ("+observed+"):")
		for _, destination := range evidence.Destinations {
			lines = append(lines, entryLine(number(destination), destination, ""))
		}
	}
	for _, host := range allowWrite.LoginHosts {
		lines = append(lines, entryLine(number(host), host, " (kept for the agent's login)"))
	}
	allow, _ := allowWrite.Value.([]string)
	for _, entry := range slices.Concat(allow, allowWrite.InheritedEntries) {
		if !slices.Contains(evidence.Destinations, entry) && !slices.Contains(allowWrite.LoginHosts, entry) {
			lines = append(lines, "  = "+entry+" (already allowed)")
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

func containsFold(hosts []string, host string) bool {
	return slices.ContainsFunc(hosts, func(candidate string) bool {
		return strings.EqualFold(candidate, host)
	})
}

// withEgressExceptions returns the accepted modification: each additive
// allow-list write loses the hosts the user left out, so the planner resolves
// the written list without them. A host the write does not add anyway (it is
// already allowed) stays, because the write can never remove an entry.
func withEgressExceptions(finding analyser.Finding, excluded []string) analyser.Finding {
	finding.Writes = slices.Clone(finding.Writes)
	for index, write := range finding.Writes {
		setting := write.ConfigKey()
		if setting == nil || setting.AddEntries == nil || len(excluded) == 0 {
			continue
		}
		carved := *setting
		// An emptied slice keeps the write additive: the planner re-resolves
		// it instead of writing the analysed list the finding arrived with.
		carved.AddEntries = []string{}
		for _, host := range setting.AddEntries {
			if !containsFold(excluded, host) {
				carved.AddEntries = append(carved.AddEntries, host)
			}
		}
		finding.Writes[index].Action = &carved
	}
	return finding
}
