package driver

import (
	"bytes"
	"encoding/csv"
	"slices"
	"strings"
)

// The suite's BuildKit cache overrides, forwarded into the prebuild child as the
// launcher's own config variables. They are namespaced the way the readiness
// timeouts are: the driver reads the suite's variable and writes the launcher's
// into the child, so a host that happens to export the launcher's variable keeps
// the isolation the allowlist provides (only the suite's namespace crosses).
const (
	smokeImageCacheFromEnv = "AGENTS_SANDBOX_MSB_IMAGE_CACHE_FROM"
	smokeImageCacheToEnv   = "AGENTS_SANDBOX_MSB_IMAGE_CACHE_TO"
	// launcherImageCacheFromEnv/To are the launcher config variables the
	// prebuild child reads (viperconfig's image-cache-from/image-cache-to).
	launcherImageCacheFromEnv = "AGENTS_SANDBOX_IMAGE_CACHE_FROM"
	launcherImageCacheToEnv   = "AGENTS_SANDBOX_IMAGE_CACHE_TO"
)

// withImageCache appends the launcher's cache variables, keyed to variant, to a
// prebuild child's env: for each suite cache variable set in inherited, the
// launcher variable with that spec's key suffixed by variant. A variable the
// suite did not set (or an empty one) crosses nothing, so an unconfigured run is
// byte-for-byte what the suite has always done. The suite keys each image's spec
// so every build restores and exports its own cache location; a single shared
// location would keep only the last build's chain (see keyCacheSpec).
func withImageCache(env, inherited []string, variant string) []string {
	// Clone before appending: the two concurrent prebuilds derive their env from
	// IsolatedEnv's result, whose slice capacity can exceed its length, so an
	// append without cloning could write into a backing array the other build's
	// env still shares.
	env = slices.Clone(env)
	for _, pair := range []struct{ harness, launcher string }{
		{smokeImageCacheFromEnv, launcherImageCacheFromEnv},
		{smokeImageCacheToEnv, launcherImageCacheToEnv},
	} {
		if spec := envValue(inherited, pair.harness); spec != "" {
			env = append(env, pair.launcher+"="+keyCacheSpec(spec, variant))
		}
	}
	return env
}

// imageCacheVariant is the stable per-image cache-key suffix: the agent name,
// suffixed for the docker-enabled image. It is not the image tag, which depends
// on the throwaway project directory, so the key is the same across runs and a
// nightly run restores the layers the previous one exported.
func imageCacheVariant(pair ProjectAgent) string {
	if pair.Docker {
		return pair.Agent + "-docker"
	}
	return pair.Agent
}

// keyCacheSpec appends variant to a BuildKit cache spec's key attribute: the gha
// backend's scope, or the registry backend's ref tag. Layer blobs are keyed by
// digest alone, so the extra locations cost no blob storage. A spec carrying
// neither a scope nor a ref is returned unchanged, since the backend's default
// is not ours to rename.
func keyCacheSpec(spec, variant string) string {
	parts := splitCacheSpec(spec)
	keyed := false
	for i, part := range parts {
		if value, ok := strings.CutPrefix(part, "scope="); ok {
			parts[i] = "scope=" + value + "-" + variant
			keyed = true
			continue
		}
		if value, ok := strings.CutPrefix(part, "ref="); ok {
			parts[i] = "ref=" + keyRegistryRef(value, variant)
			keyed = true
		}
	}
	if !keyed {
		return spec
	}
	return joinCacheSpec(parts)
}

// splitCacheSpec splits a cache spec into its comma-separated parts as CSV, so a
// quoted value may contain a comma the way buildx permits. A spec the CSV parser
// rejects (a malformed quote) falls back to a plain comma split, matching the
// launcher's own parser.
func splitCacheSpec(spec string) []string {
	parts, err := csv.NewReader(strings.NewReader(spec)).Read()
	if err != nil {
		return strings.Split(spec, ",")
	}
	return parts
}

// joinCacheSpec re-serializes the parts splitCacheSpec parsed, restoring the CSV
// quoting the parse strips so a quoted value carrying a comma survives the round
// trip as one field. A write error falls back to a plain join; a bytes.Buffer
// cannot produce one, and a cache spec is not worth failing the suite over.
func joinCacheSpec(parts []string) string {
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	// gomutants:disable-next-line BRANCH_IF,CONDITIONALS_NEGATION reason="csv.Writer over a bytes.Buffer cannot fail, so the fallback is unreachable"
	if err := writer.Write(parts); err != nil {
		return strings.Join(parts, ",")
	}
	writer.Flush()
	// gomutants:disable-next-line BRANCH_IF,CONDITIONALS_NEGATION reason="csv.Writer over a bytes.Buffer cannot fail, so the fallback is unreachable"
	if err := writer.Error(); err != nil {
		return strings.Join(parts, ",")
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// keyRegistryRef appends variant to the tag of a registry reference, giving the
// reference a tag when it has none. The tag separator is the last colon after
// the final slash, so a registry port (localhost:5000/cache:main) is not the tag.
func keyRegistryRef(ref, variant string) string {
	slash := strings.LastIndex(ref, "/")
	colon := strings.LastIndex(ref, ":")
	if colon > slash {
		return ref[:colon+1] + ref[colon+1:] + "-" + variant
	}
	return ref + ":" + variant
}
