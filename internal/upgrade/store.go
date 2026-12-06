package upgrade

import "time"

// LauncherState is the launcher's own upgrade-check state: when the GitHub
// release check last ran and which newer versions the user asked not to be
// notified about again.
type LauncherState struct {
	LastChecked       time.Time
	DismissedVersions []string
}

// Store reads and mutates LauncherState. The production implementation is
// cmd/agents-sandbox's launcherStore, which keeps the state in the
// launcher-global state.yaml document (updates.launcher); a nil Store falls
// back to memoryStore, which checks normally but persists nothing.
//
// Update is the only mutation. Load followed by a write is two transactions, so
// a value derived from the loaded snapshot can land after a concurrent launcher
// already wrote newer state and clobber it. Update applies its mutation to the
// state as it is at write time, inside one locked transaction.
type Store interface {
	Load() (LauncherState, error)
	Update(mutate func(*LauncherState)) error
}

// memoryStore is the default Store for a caller that injects none. It keeps
// state in memory, so an unconfigured check behaves identically within one
// process and leaves no trace behind.
type memoryStore struct {
	state LauncherState
}

func (m *memoryStore) Load() (LauncherState, error) { return m.state, nil }

func (m *memoryStore) Update(mutate func(*LauncherState)) error {
	mutate(&m.state)
	return nil
}
