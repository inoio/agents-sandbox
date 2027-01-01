package agent

import (
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// aliasedStubAgent declares config-dir aliases, so name order and alias
// validation can be tested without depending on a registered profile.
type aliasedStubAgent struct {
	stubAgent

	aliases []string
}

func (a aliasedStubAgent) ConfigDirAliases() []string { return a.aliases }

func TestConfigDirNamesListPrimaryThenAliases(t *testing.T) {
	a := aliasedStubAgent{name: "widget2", aliases: []string{"widget", "gadget"}}

	got, err := ConfigDirNames(a)
	if err != nil {
		t.Fatalf("ConfigDirNames error = %v", err)
	}
	if diff := cmp.Diff([]string{"widget2", "widget", "gadget"}, got); diff != "" {
		t.Errorf("ConfigDirNames = %v, want %v (-want +got):\n%s", got, []string{"widget2", "widget", "gadget"}, diff)
	}
}

func TestConfigDirNamesWithoutAliasesIsThePrimaryOnly(t *testing.T) {
	got, err := ConfigDirNames(stubAgent{name: "widget"})
	if err != nil {
		t.Fatalf("ConfigDirNames error = %v", err)
	}
	if diff := cmp.Diff([]string{"widget"}, got); diff != "" {
		t.Errorf("ConfigDirNames = %v, want %v (-want +got):\n%s", got, []string{"widget"}, diff)
	}
}

func TestRegisteredConfigDirNamesIncludesPrimaryAndAliasesOnce(t *testing.T) {
	const (
		duplicateAliasAgent  = "test-duplicate-config-dir-alias"
		uniqueAfterDuplicate = "test-unique-config-dir-after-duplicate"
	)
	Register(aliasedStubAgent{
		name:    duplicateAliasAgent,
		aliases: []string{"opencode", uniqueAfterDuplicate},
	})
	t.Cleanup(func() { delete(registry, duplicateAliasAgent) })

	names := RegisteredConfigDirNames()
	// opencode2 is registered with primary "opencode2" and alias "opencode".
	primary := slices.Index(names, "opencode2")
	alias := slices.Index(names, "opencode")
	if primary < 0 || alias < 0 {
		t.Fatalf("RegisteredConfigDirNames = %v, want both opencode2 and opencode", names)
	}
	if primary > alias {
		t.Errorf("RegisteredConfigDirNames = %v, want opencode2's primary before its alias", names)
	}
	if count := countNames(names, "opencode"); count != 1 {
		t.Errorf("RegisteredConfigDirNames lists opencode %d times, want once: %v", count, names)
	}
	if count := countNames(names, "opencode2"); count != 1 {
		t.Errorf("RegisteredConfigDirNames lists opencode2 %d times, want once: %v", count, names)
	}
	if !slices.Contains(names, uniqueAfterDuplicate) {
		t.Errorf("RegisteredConfigDirNames = %v, want %q after the skipped duplicate", names, uniqueAfterDuplicate)
	}
}

func countNames(names []string, want string) int {
	count := 0
	for _, name := range names {
		if name == want {
			count++
		}
	}
	return count
}

// TestConfigDirNamesRejectNamesThatAreNotASinglePathElement guards the config
// mirror: a name like ".." would resolve to the launcher config root or a parent
// and could copy unrelated host files, including launcher secrets, into the VM.
func TestConfigDirNamesRejectNamesThatAreNotASinglePathElement(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "/", "//", "./", "a/b", "a/../b", "/abs", "../sibling", "foo/"} {
		t.Run("primary "+bad, func(t *testing.T) {
			if _, err := ConfigDirNames(stubAgent{name: bad}); err == nil {
				t.Errorf("ConfigDirNames with primary %q error = nil, want error", bad)
			}
		})
		t.Run("alias "+bad, func(t *testing.T) {
			a := aliasedStubAgent{name: "valid-primary", aliases: []string{"ok", bad}}
			if _, err := ConfigDirNames(a); err == nil {
				t.Errorf("ConfigDirNames with alias %q error = nil, want error", bad)
			}
		})
	}
}
