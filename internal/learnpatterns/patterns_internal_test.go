package learnpatterns

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
)

func TestScopeNameNamesEveryScopeKind(t *testing.T) {
	for kind, want := range map[configpaths.ScopeKind]string{
		configpaths.ScopeGenericUser: "user",
		configpaths.ScopeGroup:       "group",
		configpaths.ScopePerSlugUser: "repository user",
		configpaths.ScopeProject:     projectScope,
	} {
		if got := scopeName(kind); got != want {
			t.Errorf("scopeName(%v) = %q, want %q", kind, got, want)
		}
	}
}
