package driver

import (
	"slices"
	"testing"
)

// TestKeyCacheSpecAppendsVariantToTheKey pins that the suite gives each
// prebuilt image its own BuildKit cache location: a registry ref gains the
// variant on its tag (the msb workflow's dedicated ref), and a spec the
// derivation does not model is returned unchanged so an unknown backend is not
// renamed. The behavior mirrors the integration suite's keyCacheSpec, because
// both must key a registry spec the same way.
func TestKeyCacheSpecAppendsVariantToTheKey(t *testing.T) {
	tests := []struct {
		name    string
		spec    string
		variant string
		want    string
	}{
		{
			name:    "a registry ref gains the variant on its tag",
			spec:    "type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache",
			variant: "opencode",
			want:    "type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache-opencode",
		},
		{
			name:    "an export spec keeps its mode",
			spec:    "type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache,mode=max",
			variant: "opencode-docker",
			want:    "type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache-opencode-docker,mode=max",
		},
		{
			name:    "a tagless registry ref gains the variant as its tag",
			spec:    "type=registry,ref=example.com/cache",
			variant: "pi",
			want:    "type=registry,ref=example.com/cache:pi",
		},
		{
			name:    "a registry port is not the tag",
			spec:    "type=registry,ref=localhost:5000/cache:main",
			variant: "pi",
			want:    "type=registry,ref=localhost:5000/cache:main-pi",
		},
		{
			name:    "a gha scope gains the variant",
			spec:    "type=gha,scope=runner-image",
			variant: "pi",
			want:    "type=gha,scope=runner-image-pi",
		},
		{
			name:    "a spec with no key is left untouched",
			spec:    "type=local,dest=/tmp/cache",
			variant: "pi",
			want:    "type=local,dest=/tmp/cache",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := keyCacheSpec(tc.spec, tc.variant); got != tc.want {
				t.Errorf("keyCacheSpec(%q, %q) = %q, want %q", tc.spec, tc.variant, got, tc.want)
			}
		})
	}
}

// TestWithImageCacheForwardsKeyedSpecs pins the prebuild cache crossing: the
// suite's own cache variables are rewritten to the launcher's config variables
// with the image's variant appended, and a variable the child's environment
// must not see stays out. It mirrors the readiness-timeout crossing: only the
// suite's namespace reaches the child, so a host that exports the launcher's
// variable does not leak it in.
func TestWithImageCacheForwardsKeyedSpecs(t *testing.T) {
	base := []string{"PATH=/usr/bin"}

	t.Run("both specs are forwarded keyed", func(t *testing.T) {
		inherited := []string{
			smokeImageCacheFromEnv + "=type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache",
			smokeImageCacheToEnv + "=type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache,mode=max",
		}
		got := withImageCache(base, inherited, "opencode2")
		for _, want := range []string{
			"AGENTS_SANDBOX_IMAGE_CACHE_FROM=type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache-opencode2",
			"AGENTS_SANDBOX_IMAGE_CACHE_TO=type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache-opencode2,mode=max",
		} {
			if !slices.Contains(got, want) {
				t.Errorf("withImageCache missing %q in %v", want, got)
			}
		}
	})

	t.Run("an unset suite variable crosses nothing", func(t *testing.T) {
		got := withImageCache(base, nil, "opencode2")
		if !slices.Equal(got, base) {
			t.Errorf("withImageCache = %v, want %v unchanged", got, base)
		}
	})

	t.Run("the launcher's own variable does not cross", func(t *testing.T) {
		inherited := []string{"AGENTS_SANDBOX_IMAGE_CACHE_FROM=type=registry,ref=elsewhere/cache:main"}
		got := withImageCache(base, inherited, "pi")
		if !slices.Equal(got, base) {
			t.Errorf("withImageCache = %v, want %v: the launcher variable must not leak into the child", got, base)
		}
	})
}

// TestImageCacheVariantDistinguishesTheDockerImage pins that the docker-enabled
// image gets its own cache location: it is a different image from the plain
// agent build, so it must not share the plain one's tag.
func TestImageCacheVariantDistinguishesTheDockerImage(t *testing.T) {
	if got := imageCacheVariant(ProjectAgent{Agent: "opencode"}); got != "opencode" {
		t.Errorf("imageCacheVariant(plain) = %q, want opencode", got)
	}
	if got := imageCacheVariant(ProjectAgent{Agent: "opencode", Docker: true}); got != "opencode-docker" {
		t.Errorf("imageCacheVariant(docker) = %q, want opencode-docker", got)
	}
}
