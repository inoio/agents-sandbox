package viperconfig

import (
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

// TestResolverSlug pins the config-write target: a built resolver reports the
// slug it was built for, and a nil resolver reports an empty slug so the caller
// falls back to its own.
func TestResolverSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	r, err := NewResolver(nil, configpaths.Get(), "widget-bbb")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if got := r.Slug(); got != "widget-bbb" {
		t.Errorf("Slug = %q, want widget-bbb", got)
	}
	var nilResolver *Resolver
	if got := nilResolver.Slug(); got != "" {
		t.Errorf("nil resolver Slug = %q, want empty", got)
	}
}

// TestResolverConfigCloneCopiesDockerAndComposeSources pins that the deep copy
// owns both capability source slices, so mutating the returned config cannot
// change later resolver reads.
func TestResolverConfigCloneCopiesDockerAndComposeSources(t *testing.T) {
	wantDocker := []DockerSourceValue{{Source: DockerSourceDockerConfig, Value: true}}
	wantCompose := []ComposeSourceValue{{Source: ComposeSourceConfig, Value: false}}
	r := NewResolverWithConfig(Config{
		dockerSources:  slices.Clone(wantDocker),
		composeSources: slices.Clone(wantCompose),
	})

	got := r.Config()
	if diff := cmp.Diff(wantDocker, got.DockerSources()); diff != "" {
		t.Fatalf("Config().DockerSources() = %+v, want %+v (-want +got):\n%s", got.DockerSources(), wantDocker, diff)
	}
	if diff := cmp.Diff(wantCompose, got.ComposeSources()); diff != "" {
		t.Fatalf("Config().ComposeSources() = %+v, want %+v (-want +got):\n%s", got.ComposeSources(), wantCompose, diff)
	}

	got.dockerSources[0].Value = false
	got.composeSources[0].Value = true
	again := r.Config()
	if diff := cmp.Diff(wantDocker, again.DockerSources()); diff != "" {
		t.Errorf("mutating Config() docker sources changed the resolver (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(wantCompose, again.ComposeSources()); diff != "" {
		t.Errorf("mutating Config() compose sources changed the resolver (-want +got):\n%s", diff)
	}
}

// TestResolverWorkspaceOnSensitiveBindDefaultsToAsk pins the accessor's nil and
// zero-resolver fallback to ask.
func TestResolverWorkspaceOnSensitiveBindDefaultsToAsk(t *testing.T) {
	var nilResolver *Resolver
	if got := nilResolver.WorkspaceOnSensitiveBind(); got != "ask" {
		t.Errorf("nil resolver WorkspaceOnSensitiveBind() = %q, want ask", got)
	}
	var empty Resolver
	if got := empty.WorkspaceOnSensitiveBind(); got != "ask" {
		t.Errorf("empty resolver WorkspaceOnSensitiveBind() = %q, want ask", got)
	}
}
