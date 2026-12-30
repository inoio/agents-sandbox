package configpaths_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

// TestConfigScopesOrderAndDirs pins the ordered authority: [generic user,
// per-slug user, project], with dirs from the corresponding accessors, so the
// readers and writers every later scope task adds can rely on the order.
func TestConfigScopesOrderAndDirs(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	want := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
		{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
	}
	if got := configpaths.ConfigScopes(paths, "widget-bbb"); !reflect.DeepEqual(got, want) {
		t.Errorf("ConfigScopes() = %+v, want %+v", got, want)
	}
}

// TestConfigScopesOmitsPerSlugForEmptySlug pins the empty-slug exception: only
// [generic user, project], never an empty per-slug dir a merged file could
// otherwise land in.
func TestConfigScopesOmitsPerSlugForEmptySlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	want := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
	}
	if got := configpaths.ConfigScopes(paths, ""); !reflect.DeepEqual(got, want) {
		t.Errorf("ConfigScopes() = %+v, want %+v", got, want)
	}
}

// groupScopeFixture builds a real-path layout with two nested groups under
// the pinned $HOME and returns the canonical outer and inner config dirs. The
// workspace root locator reports the project under the inner group.
func groupScopeFixture(t *testing.T) (outerConfigDir, innerConfigDir string) {
	t.Helper()
	pinHostDirs(t)
	configpathstest.WithRealConfigPaths(t)
	homePath, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	home := physicalDir(t, homePath)
	outer := filepath.Join(home, "projects")
	inner := filepath.Join(outer, "group")
	root := filepath.Join(inner, "proj")
	for _, dir := range []string{
		filepath.Join(outer, configpaths.ProjectConfigDir),
		filepath.Join(inner, configpaths.ProjectConfigDir),
		root,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	t.Chdir(root)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) {
		return root, true
	})
	return filepath.Join(outer, configpaths.ProjectConfigDir), filepath.Join(inner, configpaths.ProjectConfigDir)
}

// TestConfigScopesWithGroupsOrderAndDirs pins the group scope chain: generic
// user, groups outer to inner, then per-slug user and the project.
func TestConfigScopesWithGroupsOrderAndDirs(t *testing.T) {
	outerGroup, innerGroup := groupScopeFixture(t)
	paths := configpaths.Get()
	want := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopeGroup, Dir: outerGroup},
		{Kind: configpaths.ScopeGroup, Dir: innerGroup},
		{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
		{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
	}
	if got := configpaths.ConfigScopesWithGroups(paths, "widget-bbb"); !reflect.DeepEqual(got, want) {
		t.Errorf("ConfigScopesWithGroups() = %+v, want %+v", got, want)
	}
}

// TestConfigScopesWithGroupsOmitsPerSlugForEmptySlug pins that an empty slug
// omits only the per-slug scope while keeping both group scopes.
func TestConfigScopesWithGroupsOmitsPerSlugForEmptySlug(t *testing.T) {
	outerGroup, innerGroup := groupScopeFixture(t)
	paths := configpaths.Get()
	want := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopeGroup, Dir: outerGroup},
		{Kind: configpaths.ScopeGroup, Dir: innerGroup},
		{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
	}
	if got := configpaths.ConfigScopesWithGroups(paths, ""); !reflect.DeepEqual(got, want) {
		t.Errorf("ConfigScopesWithGroups(empty slug) = %+v, want %+v", got, want)
	}
}

// TestConfigScopesWithGroupsWithoutProjectLayerKeepsGroups pins that hiding an
// unapproved project layer drops only the project scope; group scopes remain.
func TestConfigScopesWithGroupsWithoutProjectLayerKeepsGroups(t *testing.T) {
	outerGroup, innerGroup := groupScopeFixture(t)
	paths := configpaths.WithoutProjectLayer(configpaths.Get())
	want := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopeGroup, Dir: outerGroup},
		{Kind: configpaths.ScopeGroup, Dir: innerGroup},
		{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
	}
	if got := configpaths.ConfigScopesWithGroups(paths, "widget-bbb"); !reflect.DeepEqual(got, want) {
		t.Errorf("ConfigScopesWithGroups(without project) = %+v, want %+v", got, want)
	}
}

// TestConfigScopesStaysGroupFree pins the staging switch: existing readers keep
// using ConfigScopes and never see group scopes in this slice.
func TestConfigScopesStaysGroupFree(t *testing.T) {
	groupScopeFixture(t)
	paths := configpaths.Get()
	want := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
		{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
	}
	if got := configpaths.ConfigScopes(paths, "widget-bbb"); !reflect.DeepEqual(got, want) {
		t.Errorf("ConfigScopes() = %+v, want group-free %+v", got, want)
	}
}

// TestConfigScopesWithGroupsOmitsGroupsWhenRootOrHomeUnavailable pins that a
// failed workspace-root locator or user-home resolution simply yields no group
// scopes rather than an error.
func TestConfigScopesWithGroupsOmitsGroupsWhenRootOrHomeUnavailable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	inner := configpaths.Get()

	t.Run("empty workspace root", func(t *testing.T) {
		paths := inner
		want := []configpaths.ConfigScope{
			{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
			{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
			{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
		}
		if got := configpaths.ConfigScopesWithGroups(paths, "widget-bbb"); !reflect.DeepEqual(got, want) {
			t.Errorf("ConfigScopesWithGroups() = %+v, want %+v", got, want)
		}
	})

	t.Run("user home error", func(t *testing.T) {
		home := t.TempDir()
		workspace := filepath.Join(home, "group", "proj")
		if err := os.MkdirAll(filepath.Join(home, "group", configpaths.ProjectConfigDir), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(workspace, 0o750); err != nil {
			t.Fatal(err)
		}
		paths := failingHomePaths{
			ConfigPaths: inner,
			home:        home,
			root:        workspace,
			err:         errors.New("no home"),
		}
		want := []configpaths.ConfigScope{
			{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
			{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
			{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
		}
		if got := configpaths.ConfigScopesWithGroups(paths, "widget-bbb"); !reflect.DeepEqual(got, want) {
			t.Errorf("ConfigScopesWithGroups() = %+v, want %+v", got, want)
		}
	})
}

type failingHomePaths struct {
	configpaths.ConfigPaths

	home string
	root string
	err  error
}

func (p failingHomePaths) WorkspaceRoot() string        { return p.root }
func (p failingHomePaths) UserHomeDir() (string, error) { return p.home, p.err }

// TestConfigScopesWithGroupsHonorsApprovedGroupDirs pins that the approval
// filter drops unapproved groups while keeping the rest of the chain, and
// survives WithoutProjectLayer.
func TestConfigScopesWithGroupsHonorsApprovedGroupDirs(t *testing.T) {
	outerGroup, innerGroup := groupScopeFixture(t)
	paths := configpaths.Get()
	filtered := configpaths.WithApprovedGroupDirs(paths, func(dir string) bool { return dir == innerGroup })
	want := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopeGroup, Dir: innerGroup},
		{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
		{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
	}
	if got := configpaths.ConfigScopesWithGroups(filtered, "widget-bbb"); !reflect.DeepEqual(got, want) {
		t.Errorf("ConfigScopesWithGroups(filtered) = %+v, want %+v", got, want)
	}
	if outerGroup == innerGroup {
		t.Fatal("fixture groups should differ")
	}
	withoutProject := configpaths.WithoutProjectLayer(filtered)
	wantNoProject := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopeGroup, Dir: innerGroup},
		{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
	}
	if got := configpaths.ConfigScopesWithGroups(withoutProject, "widget-bbb"); !reflect.DeepEqual(got, wantNoProject) {
		t.Errorf("ConfigScopesWithGroups(without project, filtered) = %+v, want %+v", got, wantNoProject)
	}
	fresh := configpaths.WithProjectLayer(filtered)
	wantAllGroups := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopeGroup, Dir: outerGroup},
		{Kind: configpaths.ScopeGroup, Dir: innerGroup},
		{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir("widget-bbb")},
		{Kind: configpaths.ScopeProject, Dir: paths.ProjectConfigDir()},
	}
	if got := configpaths.ConfigScopesWithGroups(fresh, "widget-bbb"); !reflect.DeepEqual(got, wantAllGroups) {
		t.Errorf("WithProjectLayer did not clear the group filter: %+v", got)
	}
}

// TestConfigScopeFileJoins pins the four joins a scope knows: the three env/secret
// file names via the shared constants and the agent config dir by name.
func TestConfigScopeFileJoins(t *testing.T) {
	s := configpaths.ConfigScope{Dir: "/base"}
	if got, want := s.EnvFile(), filepath.Join("/base", configpaths.EnvFileName); got != want {
		t.Errorf("EnvFile() = %q, want %q", got, want)
	}
	if got, want := s.EnvSecretFile(), filepath.Join("/base", configpaths.EnvSecretFileName); got != want {
		t.Errorf("EnvSecretFile() = %q, want %q", got, want)
	}
	if got, want := s.EnvSecretYAMLFile(), filepath.Join("/base", configpaths.EnvSecretFileName+".yaml"); got != want {
		t.Errorf("EnvSecretYAMLFile() = %q, want %q", got, want)
	}
	if got, want := s.AgentConfigDir("opencode2"), filepath.Join("/base", "opencode2"); got != want {
		t.Errorf("AgentConfigDir() = %q, want %q", got, want)
	}
}

// TestScopeDirsMapsOrder pins that ScopeDirs is a plain order-preserving map.
func TestScopeDirsMapsOrder(t *testing.T) {
	scopes := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: "one"},
		{Kind: configpaths.ScopePerSlugUser, Dir: "two"},
		{Kind: configpaths.ScopeProject, Dir: "three"},
	}
	want := []string{"one", "two", "three"}
	if got := configpaths.ScopeDirs(scopes); !reflect.DeepEqual(got, want) {
		t.Errorf("ScopeDirs() = %v, want %v", got, want)
	}
}
