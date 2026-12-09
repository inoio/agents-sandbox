package runtimemigration

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

func TestMigrationRegistryRoundTrip(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(state.RootState{Migrations: map[string]state.Migration{
		MigrationName: {Status: state.MigrationCopying, Copied: []string{"a"}, Excluded: []string{"b"}},
	}}); err != nil {
		t.Fatalf("seedRootState: %v", err)
	}
	got, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("state.ReadRootState: %v", err)
	}
	m, ok := migration(got, MigrationName)
	if !ok || m.Status != state.MigrationCopying || len(m.Copied) != 1 || m.Copied[0] != "a" || len(m.Excluded) != 1 {
		t.Fatalf("migration = %+v, ok = %v", m, ok)
	}
}

func TestMigrationAbsentIsPending(t *testing.T) {
	var root state.RootState
	if m, ok := migration(&root, MigrationName); ok || m.Status != "" {
		t.Fatalf("migration() = %+v, %v; want zero and false", m, ok)
	}
}

func TestSetMigrationInitializesRegistry(t *testing.T) {
	var root state.RootState
	setMigration(&root, MigrationName, state.Migration{Status: state.MigrationDismissed})
	if root.Migrations[MigrationName].Status != state.MigrationDismissed {
		t.Fatalf("Migrations = %+v", root.Migrations)
	}
}

func TestMigrationAcknowledgedRoundTrips(t *testing.T) {
	if state.MigrationAcknowledged != "acknowledged" {
		t.Fatalf("MigrationAcknowledged = %q, want \"acknowledged\"", state.MigrationAcknowledged)
	}
	root := &state.RootState{}
	setMigration(root, LegacyRuntimeNoticeName, state.Migration{Status: state.MigrationAcknowledged})
	got, ok := migration(root, LegacyRuntimeNoticeName)
	if !ok || got.Status != state.MigrationAcknowledged {
		t.Fatalf("round-tripped migration = %+v (ok=%v), want acknowledged", got, ok)
	}
}

func TestWithRootStatePreservesOtherMigrations(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := seedRootState(state.RootState{Migrations: map[string]state.Migration{
		"other": {Status: state.MigrationCompleted},
	}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := state.WithRootState(true, func(tx *state.RootTxn) error {
		setMigration(tx.State(), MigrationName, state.Migration{Status: state.MigrationDismissed})
		return tx.Commit()
	}); err != nil {
		t.Fatalf("WithRootState: %v", err)
	}
	got, _ := state.ReadRootState()
	if got.Migrations["other"].Status != state.MigrationCompleted {
		t.Errorf("other migration lost: %+v", got.Migrations)
	}
	if got.Migrations[MigrationName].Status != state.MigrationDismissed {
		t.Errorf("runtime_home not set: %+v", got.Migrations)
	}
}

// TestSetMigrationRunsInsideAnOpenRootTransaction pins that setMigration is a
// pure document function: it must not acquire the root lock itself, because
// flock is not reentrant and its callers already hold it.
func TestSetMigrationRunsInsideAnOpenRootTransaction(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := state.WithRootState(true, func(tx *state.RootTxn) error {
		setMigration(tx.State(), MigrationName, state.Migration{Status: state.MigrationCopying})
		return tx.Commit()
	}); err != nil {
		t.Fatalf("setMigration inside an open root transaction: %v", err)
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("state.ReadRootState: %v", err)
	}
	if m, ok := migration(root, MigrationName); !ok || m.Status != state.MigrationCopying {
		t.Fatalf("migration = %+v (ok=%v), want copying", m, ok)
	}
}
