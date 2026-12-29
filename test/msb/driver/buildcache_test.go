package driver

import (
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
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
		{
			// The key parts are not adjacent: the scope is keyed first, and a
			// later ref must still be keyed too (the derivation must not stop at
			// the first key).
			name:    "a later ref is keyed after an earlier scope",
			spec:    "type=registry,scope=layer-cache,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache",
			variant: "opencode",
			want:    "type=registry,scope=layer-cache-opencode,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache-opencode",
		},
		{
			// A not-keyed spec whose CSV re-serialization would differ from the
			// input (the space after the comma is quoted on a round trip) must be
			// returned byte-for-byte unchanged, not re-serialized.
			name:    "a not-keyed spec is returned byte-for-byte",
			spec:    "type=local, dest=/tmp/cache",
			variant: "pi",
			want:    "type=local, dest=/tmp/cache",
		},
		{
			// A malformed quote makes the CSV parser reject the spec; the plain
			// comma split must still find and key the ref.
			name:    "a malformed quote falls back to a plain split",
			spec:    `type=registry,ref="unterminated`,
			variant: "pi",
			want:    `type=registry,"ref=""unterminated:pi"`,
		},
		{
			// A tagless, slashless registry ref has colon == slash == -1, so the
			// tag separator test must be strictly greater than, not greater-or-equal.
			name:    "a tagless slashless registry ref gains the variant as its tag",
			spec:    "type=registry,ref=alpine",
			variant: "pi",
			want:    "type=registry,ref=alpine:pi",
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
		if diff := cmp.Diff(base, got); diff != "" {
			t.Errorf("withImageCache = %v, want %v unchanged (-want +got):\n%s", got, base, diff)
		}
	})

	t.Run("the launcher's own variable does not cross", func(t *testing.T) {
		inherited := []string{"AGENTS_SANDBOX_IMAGE_CACHE_FROM=type=registry,ref=elsewhere/cache:main"}
		got := withImageCache(base, inherited, "pi")
		if diff := cmp.Diff(base, got); diff != "" {
			t.Errorf(
				"withImageCache = %v, want %v: the launcher variable must not leak into the child (-want +got):\n%s",
				got,
				base,
				diff,
			)
		}
	})

	t.Run("cloning keeps concurrent prebuilds from aliasing", func(t *testing.T) {
		// The two concurrent prebuilds derive their env from IsolatedEnv's
		// result, whose capacity can exceed its length. Without a clone both
		// appends write the same backing slot and the first build sees the
		// second's key.
		shared := make([]string, 1, 2)
		shared[0] = "PATH=/usr/bin"
		inherited := []string{
			smokeImageCacheFromEnv + "=type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache",
		}
		first := withImageCache(shared, inherited, "opencode")
		second := withImageCache(shared, inherited, "pi")
		for name, tc := range map[string]struct {
			env  []string
			want string
		}{
			"first":  {first, launcherImageCacheFromEnv + "=type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache-opencode"},
			"second": {second, launcherImageCacheFromEnv + "=type=registry,ref=ghcr.io/inoio/agents-sandbox:msb-buildcache-pi"},
		} {
			if !slices.Contains(tc.env, tc.want) {
				t.Errorf("%s = %v, want it to keep %q", name, tc.env, tc.want)
			}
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
