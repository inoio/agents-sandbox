package notify

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// messagePrefix is the fixed product-name prefix on every notification title.
// The agent's own name is deliberately not part of the message, so v1 and v2
// read the same.
const messagePrefix = "agents-sandbox: "

// The titles of a request for input and of a failed turn, and the bodies used
// when the session has no known title.
const (
	inputTitle = messagePrefix + "input requested"
	errorTitle = messagePrefix + "session error"
	doneBody   = "The agent finished."
	inputBody  = "The agent is waiting for your input."
	errorBody  = "The session reported an error."
)

// Tracker derives notification transitions from a stream of events, tracking
// each session independently plus the parent links, titles, and running
// background shells the subtree-aware done model needs.
type Tracker struct {
	spec     agent.EventStreamSpec
	states   map[string]state
	parentOf map[string]string
	titles   map[string]string
	// shells is, per session, the set of its running background shell ids.
	shells map[string]map[string]bool
	// lastInput records, per session, the envelope id of the input event that
	// last notified. A turn can ask for two approvals back to back in one step,
	// so the session is already awaiting input when the second arrives; its
	// distinct event id is what lets it notify again without a step boundary.
	lastInput map[string]string
}

type state int

const (
	stateIdle state = iota
	stateBusy
	stateAwaitingInput
	stateError
)

// NewTracker returns a Tracker starting with no known sessions and driven by
// spec. An absent session is treated as stateIdle.
func NewTracker(spec agent.EventStreamSpec) *Tracker {
	return &Tracker{
		spec:      spec,
		states:    map[string]state{},
		parentOf:  map[string]string{},
		titles:    map[string]string{},
		shells:    map[string]map[string]bool{},
		lastInput: map[string]string{},
	}
}

// Seed records the sessions from an agent's seed list: a non-empty parent ID
// marks the session as a child (the empty session id is skipped, so a malformed
// seed can never mark it a child), and a title names the session in later
// messages. Both are learned from the seed so a watcher that connected after
// creation still classifies and names its sessions.
func (t *Tracker) Seed(refs []agent.SessionRef) {
	for _, ref := range refs {
		if ref.ID == "" {
			continue
		}
		if ref.ParentID != "" {
			t.parentOf[ref.ID] = ref.ParentID
		}
		if ref.Title != "" {
			t.titles[ref.ID] = ref.Title
		}
	}
}

// ResetTransient clears the state that a fresh stream cannot replay: every
// child session's state and every running background shell. Top-level states
// persist, so a reconnect never loses a main session's busy/done transition;
// the cost is at most one plain done if a child was live at reconnect.
func (t *Tracker) ResetTransient() {
	for sessionID := range t.parentOf {
		delete(t.states, sessionID)
	}
	clear(t.shells)
}

// Handle feeds an event and returns a Notification when a configured
// transition fires for that event's session, else nil.
//
// Learnings (title, parent link, running shells) are recorded first so a
// lifecycle event that is also a busy event still marks its session busy. A
// child session never notifies for its own done/error/interrupt; under the
// subtree model its input request surfaces as its top-level ancestor's input,
// while off the subtree model (v1) it stays fully suppressed.
func (t *Tracker) Handle(e agent.StreamEvent) *Notification {
	t.observe(e)

	// An interrupt settles the session with no alert, for a child or a
	// top-level session: a child must settle or its parent's done never drains.
	// A session-less interrupt settles nothing.
	if eventTypeIn(e.Type, t.spec.InterruptedEvents) {
		if e.SessionID != "" {
			t.states[e.SessionID] = stateIdle
		}
		return nil
	}

	st := t.states[e.SessionID]
	switch {
	case eventTypeIn(e.Type, t.spec.BusyEvents):
		if st != stateError {
			t.states[e.SessionID] = stateBusy
		}
	case eventTypeIn(e.Type, t.spec.AwaitingInput):
		return t.handleInput(e, st)
	case eventTypeIn(e.Type, t.spec.IdleEvents):
		if st == stateBusy || st == stateAwaitingInput {
			t.states[e.SessionID] = stateIdle
			if !t.isChild(e.SessionID) {
				return t.sessionDone(e.SessionID)
			}
		}
	case eventTypeIn(e.Type, t.spec.ErrorEvents):
		if eventTypeIn(e.Type, t.spec.StickyErrorEvents) {
			t.states[e.SessionID] = stateError
		} else {
			t.states[e.SessionID] = stateIdle
		}
		if !t.isChild(e.SessionID) {
			return t.named(errorNotification(), e.SessionID)
		}
	}
	return nil
}

// handleInput applies the awaiting-input arm. A request notifies from busy or
// idle as before, and from awaiting input only when its envelope id is new for
// the session, so a second request in the same step (no step boundary to
// re-arm busy) still alerts while a repeat of the same event does not; it
// records the id either way. From stateError nothing fires. The child-input
// exception is part of the subtree model: off SubtreeDoneStates (v1), a child
// stays fully suppressed — its state updates, but it returns no notification.
func (t *Tracker) handleInput(e agent.StreamEvent, st state) *Notification {
	newRequest := e.EventID != "" && e.EventID != t.lastInput[e.SessionID]
	if st == stateError || (st != stateBusy && st != stateIdle && !newRequest) {
		return nil
	}
	t.lastInput[e.SessionID] = e.EventID
	t.states[e.SessionID] = stateAwaitingInput
	if t.isChild(e.SessionID) && !t.spec.SubtreeDoneStates {
		return nil
	}
	return t.sessionInput(e)
}

// observe records what an event teaches the tracker, independent of whether it
// notifies: a session title, a child's parent link, and a background shell's
// start or end.
func (t *Tracker) observe(e agent.StreamEvent) {
	// A shell end may carry no session id (the shell tool's shell.exited), so
	// it is handled before the empty-session-id guard.
	if eventTypeIn(e.Type, t.spec.ShellEndedEvents) {
		t.removeShell(e.ShellID)
		return
	}
	if e.SessionID == "" {
		return
	}
	if e.Title != "" {
		t.titles[e.SessionID] = e.Title
	}
	if e.ParentID != "" && eventTypeIn(e.Type, t.spec.SessionEvents) {
		t.parentOf[e.SessionID] = e.ParentID
	}
	if eventTypeIn(e.Type, t.spec.ShellStartedEvents) && e.ShellBackground && e.ShellID != "" {
		if t.shells[e.SessionID] == nil {
			t.shells[e.SessionID] = map[string]bool{}
		}
		t.shells[e.SessionID][e.ShellID] = true
	}
}

// removeShell deletes shellID from every session's running set. A tool shell's
// end carries no session id, so the owning session cannot be named; a shell id
// is unique, so scanning every set is unambiguous and a no-op when the start
// never added it (an empty id is never recorded, see observe).
func (t *Tracker) removeShell(shellID string) {
	for _, running := range t.shells {
		delete(running, shellID)
	}
}

// sessionInput attributes an input request to the session's top-level
// ancestor: a request from a subagent is the whole tree blocking on the user.
func (t *Tracker) sessionInput(e agent.StreamEvent) *Notification {
	sessionID := e.SessionID
	if t.isChild(sessionID) {
		sessionID = t.topLevelAncestor(sessionID)
	}
	notification := t.named(inputNotification(), sessionID)
	notification.EventID = e.EventID
	return notification
}

// sessionDone classifies a top-level done by what is still pending in the
// session tree. Every top-level idle transition emits it — the tracker never
// holds or synthesizes; the backend gates the alert. Off SubtreeDoneStates
// (v1), it is always the plain done.
func (t *Tracker) sessionDone(sessionID string) *Notification {
	var subagents, commands int
	if t.spec.SubtreeDoneStates {
		subagents = t.liveDescendants(sessionID)
		commands = len(t.shells[sessionID])
	}

	return t.named(doneNotification(subagents, commands), sessionID)
}

// doneNotification, inputNotification and errorNotification are the alerts of
// every source, without a session: a watched event stream and a hook in the VM.

// doneNotification titles a done that leaves subagents and commands running,
// and records the reasons that gate its alert.
func doneNotification(subagents, commands int) Notification {
	var reasons []DoneReason
	var parts []string
	if subagents > 0 {
		reasons = append(reasons, DoneSubagentsRunning)
		parts = append(parts, countLabel(subagents, "subagent"))
	}
	if commands > 0 {
		reasons = append(reasons, DoneCommandsRunning)
		parts = append(parts, countLabel(commands, "command")+" running")
	}
	title := messagePrefix + "agent done"
	if len(parts) > 0 {
		title += " (" + strings.Join(parts, ", ") + ")"
	}
	return Notification{
		SessionID: "", Trigger: TriggerDone, EventID: "", DoneReasons: reasons, Title: title, Body: doneBody,
	}
}

func inputNotification() Notification {
	return Notification{
		SessionID: "", Trigger: TriggerInput, EventID: "", DoneReasons: nil, Title: inputTitle, Body: inputBody,
	}
}

func errorNotification() Notification {
	return Notification{
		SessionID: "", Trigger: TriggerError, EventID: "", DoneReasons: nil, Title: errorTitle, Body: errorBody,
	}
}

// named attributes notification to the session, and names it in the body when
// its title is known.
func (t *Tracker) named(notification Notification, sessionID string) *Notification {
	notification.SessionID = sessionID
	if title := t.titles[sessionID]; title != "" {
		notification.Body = "in session '" + title + "'"
	}
	return &notification
}

// isChild reports whether the session is a subagent (has a recorded parent).
func (t *Tracker) isChild(sessionID string) bool {
	return t.parentOf[sessionID] != ""
}

// topLevelAncestor walks the parent chain to the session with no parent. A
// malformed chain (a self-parent or a cycle, from a bad seed or a replayed
// session.created) terminates by returning the first repeated session instead
// of spinning: the notify goroutine Watch joins on stop must always return.
func (t *Tracker) topLevelAncestor(sessionID string) string {
	visited := map[string]bool{sessionID: true}
	for parent := t.parentOf[sessionID]; parent != ""; parent = t.parentOf[sessionID] {
		if visited[parent] {
			return parent
		}
		visited[parent] = true
		sessionID = parent
	}
	return sessionID
}

// liveDescendants counts the descendant sessions that are still live (busy or
// awaiting input), so a done with one pending subagent can name it.
func (t *Tracker) liveDescendants(sessionID string) int {
	count := 0
	// Sorted iteration makes the walk order deterministic, so a loop-control
	// change (a break instead of a continue) cannot hide behind map order.
	for _, candidate := range slices.Sorted(maps.Keys(t.parentOf)) {
		if candidate == sessionID || !t.descendsFrom(candidate, sessionID) {
			continue
		}
		if st := t.states[candidate]; st == stateBusy || st == stateAwaitingInput {
			count++
		}
	}
	return count
}

// descendsFrom reports whether sessionID's parent chain reaches ancestor. A
// malformed chain (a cycle) terminates via the visited set.
func (t *Tracker) descendsFrom(sessionID, ancestor string) bool {
	visited := map[string]bool{sessionID: true}
	for parent := t.parentOf[sessionID]; parent != ""; parent = t.parentOf[parent] {
		if parent == ancestor {
			return true
		}
		if visited[parent] {
			return false
		}
		visited[parent] = true
	}
	return false
}

// countLabel renders a count with a pluralized noun, e.g. "1 subagent",
// "2 subagents".
func countLabel(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func eventTypeIn(typ string, eventTypes []string) bool {
	return slices.Contains(eventTypes, typ)
}
