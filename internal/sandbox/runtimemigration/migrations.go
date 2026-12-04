package runtimemigration

import "github.com/inoio/agents-sandbox/internal/sandbox/state"

// migration returns the named migration and whether it is present. A missing
// registry or entry is the pending state: the zero state.Migration.
//
// It is a pure document function and never opens a transaction, so a caller may
// use it on a document read under an already-held root transaction (flock is not
// reentrant).
func migration(root *state.RootState, name string) (state.Migration, bool) {
	m, ok := root.Migrations[name]
	return m, ok
}

// setMigration records a migration entry on root, initializing the registry if
// nil. Like migration it is a pure document function: the caller owns the
// transaction and commits it.
func setMigration(root *state.RootState, name string, m state.Migration) {
	if root.Migrations == nil {
		root.Migrations = map[string]state.Migration{}
	}
	root.Migrations[name] = m
}
