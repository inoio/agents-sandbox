package viperconfig

import (
	"slices"
	"testing"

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
	if !slices.Equal(got.DockerSources(), wantDocker) {
		t.Fatalf("Config().DockerSources() = %+v, want %+v", got.DockerSources(), wantDocker)
	}
	if !slices.Equal(got.ComposeSources(), wantCompose) {
		t.Fatalf("Config().ComposeSources() = %+v, want %+v", got.ComposeSources(), wantCompose)
	}

	got.dockerSources[0].Value = false
	got.composeSources[0].Value = true
	again := r.Config()
	if !slices.Equal(again.DockerSources(), wantDocker) {
		t.Errorf("mutating Config() docker sources changed the resolver: %+v", again.DockerSources())
	}
	if !slices.Equal(again.ComposeSources(), wantCompose) {
		t.Errorf("mutating Config() compose sources changed the resolver: %+v", again.ComposeSources())
	}
}
