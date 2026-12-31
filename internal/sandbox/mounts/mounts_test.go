package mounts

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// namedString is a defined string type: its reflection Kind is String, but it
// is not assignable to a plain string. It drives the hook's assertion-failure
// branch, which a plain string never reaches.
type namedString string

// mustEvalSymlinks returns path with symlinks resolved, for asserting against
// the canonicalized mount source. Test temp dirs may themselves contain
// symlinks (e.g. macOS /var -> /private/var).
func mustEvalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", path, err)
	}
	return resolved
}

func TestDecodeMountsShortAndLongForms(t *testing.T) {
	got, err := DecodeMounts(map[string]any{
		"/home/dev/.m2": "~/.m2",
		"/home/dev/ref": map[string]any{
			"source":   "/opt/company/reference",
			"readonly": true,
		},
	})
	if err != nil {
		t.Fatalf("DecodeMounts: %v", err)
	}
	if mount := got["/home/dev/.m2"]; mount.Source != "~/.m2" || mount.Readonly {
		t.Errorf("short mount = %+v", mount)
	}
	if mount := got["/home/dev/ref"]; mount.Source != "/opt/company/reference" || !mount.Readonly {
		t.Errorf("long mount = %+v", mount)
	}
}

func TestDecodeMountsIgnoresUnknownFields(t *testing.T) {
	got, err := DecodeMounts(map[string]any{
		"/home/dev/.m2": map[string]any{"source": "~/.m2", "read-only": true},
	})
	if err != nil {
		t.Fatalf("DecodeMounts: %v", err)
	}
	if mount := got["/home/dev/.m2"]; mount.Source != "~/.m2" || mount.Readonly {
		t.Errorf("unknown field must be ignored (lenient), got %+v", mount)
	}
}

func TestDecodeMountsRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		raw  any
	}{
		{"not a mapping", []string{"~/.m2"}},
		{"invalid value", map[string]any{"/home/dev/.m2": true}},
		{"source not string", map[string]any{"/home/dev/.m2": map[string]any{"source": true}}},
		{"readonly not boolean", map[string]any{"/home/dev/.m2": map[string]any{"readonly": "yes"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeMounts(tc.raw); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestDecodeMountsNil(t *testing.T) {
	got, err := DecodeMounts(nil)
	if err != nil {
		t.Fatalf("DecodeMounts: %v", err)
	}
	// The nil input must short-circuit to an allocated (non-nil) map, matching
	// every other return path: mapstructure always populates a fresh map.
	if got == nil {
		t.Fatal("DecodeMounts(nil) = nil map, want an allocated empty map")
	}
	if len(got) != 0 {
		t.Errorf("DecodeMounts(nil) = %+v, want empty", got)
	}
}

func TestStringToBindMountHookRejectsNonStringSource(t *testing.T) {
	hook := stringToBindMountHook()
	_, err := hook(reflect.TypeFor[namedString](), reflect.TypeFor[BindMount](), namedString("~/.m2"))
	if err == nil {
		t.Fatal("expected the hook to reject a non-string source")
	}
}

// TestResolveBindMountsResolvesSymlinkSource guards against handing microsandbox
// a bind-mount source whose path contains a symlink: virtiofs rejects it with a
// cryptic "Not a directory" error (e.g. macOS /tmp -> /private/tmp).
func TestResolveBindMountsResolvesSymlinkSource(t *testing.T) {
	realDir := t.TempDir()
	nested := filepath.Join(realDir, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}

	got, err := ResolveBindMounts(Mounts{
		"/home/dev/.m2": {Source: filepath.Join(linkDir, "nested")},
	})
	if err != nil {
		t.Fatalf("ResolveBindMounts: %v", err)
	}
	source := got["/home/dev/.m2"].Source
	if want := mustEvalSymlinks(t, nested); source != want {
		t.Errorf("source = %q, want resolved %q", source, want)
	}
}

func TestResolveBindMountsExpandsHome(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".m2")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	got, err := ResolveBindMounts(Mounts{
		"/home/dev/.m2": {Source: "~/.m2"},
	})
	if err != nil {
		t.Fatalf("ResolveBindMounts: %v", err)
	}
	mount, ok := got["/home/dev/.m2"]
	if !ok {
		t.Fatalf("missing resolved mount: %+v", got)
	}
	if want := mustEvalSymlinks(t, source); mount.Source != want {
		t.Errorf("source = %q, want %q", mount.Source, want)
	}
	if mount.Readonly {
		t.Error("expected a writable mount by default")
	}
}

// TestResolveBindMountsExpandsBareTilde guards the `source: ~` form, where
// TrimPrefix must not leave the tilde in place (which would yield $HOME/~).
func TestResolveBindMountsExpandsBareTilde(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	got, err := ResolveBindMounts(Mounts{"/home/dev/host": {Source: "~"}})
	if err != nil {
		t.Fatalf("ResolveBindMounts: %v", err)
	}
	source := got["/home/dev/host"].Source
	if want := mustEvalSymlinks(t, home); source != want {
		t.Errorf("source = %q, want %q", source, want)
	}
}

// TestResolveBindMountsWrapsSourceError guards the wrapping of a source
// resolution failure: the cause must stay reachable through errors.Is so a
// caller can classify a missing host directory. Formatting it with %v would
// preserve the text but sever the chain.
func TestResolveBindMountsWrapsSourceError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")

	_, err := ResolveBindMounts(Mounts{"/home/dev/.m2": {Source: missing}})
	if err == nil {
		t.Fatal("expected an error for a missing source")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v does not wrap fs.ErrNotExist", err)
	}
	if !strings.Contains(err.Error(), "/home/dev/.m2") {
		t.Errorf("error %q does not name the mount target", err)
	}
}

// TestResolveBindMountsReportsSymlinkSourceError guards that the failed
// canonicalization is what surfaces: EvalSymlinks reports the symlink's
// *target* as the missing path, while a later os.Stat on the unresolved source
// would report the link itself.
func TestResolveBindMountsReportsSymlinkSourceError(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nothing")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}

	_, err := ResolveBindMounts(Mounts{"/home/dev/.m2": {Source: link}})
	if err == nil {
		t.Fatal("expected an error for a dangling symlink source")
	}
	if !strings.Contains(err.Error(), target) {
		t.Errorf("error %q does not name the symlink target %q", err, target)
	}
}

// TestResolveBindMountsNamesConfiguredSourceForMissingPath guards that a
// missing mount source reports the configured (expanded) path, not the first
// missing ancestor that filepath.EvalSymlinks surfaces: the user typed the
// deep path, and the error must say which path to fix.
func TestResolveBindMountsNamesConfiguredSourceForMissingPath(t *testing.T) {
	source := filepath.Join(t.TempDir(), "deep", "missing", "path")

	_, err := ResolveBindMounts(Mounts{"/home/dev/.m2": {Source: source}})
	if err == nil {
		t.Fatal("expected an error for a missing source")
	}
	if !strings.Contains(err.Error(), source) {
		t.Errorf("error %q does not name the configured source %q", err, source)
	}
}

// TestResolveBindMountsRejectsRelativeSourceThatExists guards the absolute-path
// requirement itself. A relative source that exists resolves fine, so only the
// explicit check turns it into an error.
func TestResolveBindMountsRejectsRelativeSourceThatExists(t *testing.T) {
	t.Chdir(t.TempDir())

	_, err := ResolveBindMounts(Mounts{"/home/dev/.m2": {Source: "."}})
	if err == nil {
		t.Fatal("expected a relative source to be rejected even when it exists")
	}
	if !strings.Contains(err.Error(), "must be absolute") {
		t.Errorf("error %q does not explain the absolute-path requirement", err)
	}
}

func TestResolveBindMountsKeepsConfiguredSource(t *testing.T) {
	got, err := ResolveBindMounts(Mounts{
		"/home/dev/.m2": {Source: t.TempDir(), ConfiguredSource: "~/.m2"},
	})
	if err != nil {
		t.Fatalf("ResolveBindMounts: %v", err)
	}
	if diff := cmp.Diff("~/.m2", got["/home/dev/.m2"].ConfiguredSource); diff != "" {
		t.Errorf("ConfiguredSource (-want +got):\n%s", diff)
	}
}

func TestResolveBindMountsDefaultsConfiguredSourceToSource(t *testing.T) {
	dir := t.TempDir()
	got, err := ResolveBindMounts(Mounts{
		"/home/dev/.m2": {Source: dir},
	})
	if err != nil {
		t.Fatalf("ResolveBindMounts: %v", err)
	}
	if diff := cmp.Diff(dir, got["/home/dev/.m2"].ConfiguredSource); diff != "" {
		t.Errorf("ConfiguredSource (-want +got):\n%s", diff)
	}
}

func TestResolveBindMountsKeepsReadonly(t *testing.T) {
	got, err := ResolveBindMounts(Mounts{
		"/home/dev/ref": {Source: t.TempDir(), Readonly: true},
	})
	if err != nil {
		t.Fatalf("ResolveBindMounts: %v", err)
	}
	if !got["/home/dev/ref"].Readonly {
		t.Error("expected readonly to be preserved")
	}
}

func TestResolveBindMountsCleansTarget(t *testing.T) {
	got, err := ResolveBindMounts(Mounts{
		"/home/dev/./cache/": {Source: t.TempDir()},
	})
	if err != nil {
		t.Fatalf("ResolveBindMounts: %v", err)
	}
	if _, ok := got["/home/dev/cache"]; !ok {
		t.Errorf("expected cleaned target /home/dev/cache, got %+v", got)
	}
}

func TestResolveBindMountsRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "settings.xml")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		mounts Mounts
		// wantErr pins the diagnostic of a branch that a later check would
		// otherwise mask: an empty source and a relative source both end in
		// the absolute-path error if their own branch is removed.
		wantErr string
	}{
		{"reserved workspace", Mounts{"/workspace": {Source: dir}}, ""},
		{"reserved tmp", Mounts{"/tmp": {Source: dir}}, ""},
		{"reserved home", Mounts{"/home/dev": {Source: dir}}, ""},
		{"ancestor of home", Mounts{"/home": {Source: dir}}, ""},
		{"root target", Mounts{"/": {Source: dir}}, ""},
		{"nested in workspace", Mounts{"/workspace/vendor": {Source: dir}}, ""},
		{"nested in tmp", Mounts{"/tmp/cache": {Source: dir}}, ""},
		{"relative target", Mounts{"home/dev/.m2": {Source: dir}}, ""},
		{"empty source", Mounts{"/home/dev/.m2": {Source: ""}}, "source must not be empty"},
		{"relative source", Mounts{"/home/dev/.m2": {Source: "relative/path"}}, "must be absolute or start with ~/"},
		{"missing source", Mounts{"/home/dev/.m2": {Source: filepath.Join(dir, "nope")}}, ""},
		{"source is a file", Mounts{"/home/dev/.m2": {Source: file}}, ""},
		{"duplicate target", Mounts{"/home/dev/.m2": {Source: dir}, "/home/dev/./.m2": {Source: dir}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResolveBindMounts(tc.mounts)
			if err == nil {
				t.Fatal("expected an error")
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

// TestResolveBindMountsAllowsNestedHomeMount documents that mounting into the
// home volume is supported; it is the primary use case (e.g. ~/.m2).
func TestResolveBindMountsAllowsNestedHomeMount(t *testing.T) {
	if _, err := ResolveBindMounts(Mounts{
		"/home/dev/.m2": {Source: t.TempDir()},
	}); err != nil {
		t.Fatalf("expected a nested home mount to be allowed: %v", err)
	}
}

func TestFingerprintIsStableAndOrderIndependent(t *testing.T) {
	a := Mounts{
		"/home/dev/.m2": {Source: "/host/.m2"},
		"/home/dev/ref": {Source: "/host/ref", Readonly: true},
	}
	b := Mounts{
		"/home/dev/ref": {Source: "/host/ref", Readonly: true},
		"/home/dev/.m2": {Source: "/host/.m2"},
	}
	if Fingerprint(a) != Fingerprint(b) {
		t.Error("fingerprint must not depend on map iteration order")
	}
	if Fingerprint(nil) == Fingerprint(a) {
		t.Error("empty and non-empty mount sets must differ")
	}
}

func TestFingerprintDetectsFieldChanges(t *testing.T) {
	base := Mounts{"/home/dev/.m2": {Source: "/host/.m2"}}
	readonly := Mounts{"/home/dev/.m2": {Source: "/host/.m2", Readonly: true}}
	otherSource := Mounts{"/home/dev/.m2": {Source: "/host/other"}}
	otherTarget := Mounts{"/home/dev/m2": {Source: "/host/.m2"}}

	if Fingerprint(base) == Fingerprint(readonly) {
		t.Error("readonly change must alter the fingerprint")
	}
	if Fingerprint(base) == Fingerprint(otherSource) {
		t.Error("source change must alter the fingerprint")
	}
	if Fingerprint(base) == Fingerprint(otherTarget) {
		t.Error("target change must alter the fingerprint")
	}
}

func TestMountTargetsSorted(t *testing.T) {
	got := MountTargets(Mounts{
		"/home/dev/z": {},
		"/home/dev/a": {},
	})
	if len(got) != 2 || got[0] != "/home/dev/a" || got[1] != "/home/dev/z" {
		t.Errorf("MountTargets = %v, want sorted", got)
	}
}

// TestResolveBindMountsHomeDirUnresolvable covers the branch where the host
// home directory cannot be determined, so `~/` cannot be expanded. The error
// must come from the home lookup: if that branch is removed, the unexpanded
// relative path is rejected later with the absolute-path message instead.
func TestResolveBindMountsHomeDirUnresolvable(t *testing.T) {
	t.Setenv("HOME", "")

	_, err := ResolveBindMounts(Mounts{
		"/home/dev/.m2": {Source: "~/.m2"},
	})
	if err == nil {
		t.Fatal("expected an error when the home directory cannot be resolved")
	}
	if !strings.Contains(err.Error(), "HOME") {
		t.Errorf("error %q does not report the unresolvable home directory", err)
	}
}

func TestDescribeNamesEachMountWithItsSourceAndAccess(t *testing.T) {
	got := Describe(Mounts{
		"/home/dev/z": {Source: "/host/z"},
		"/host":       {Source: "/", Readonly: true},
	})
	want := []string{"/home/dev/z ← /host/z (read-write)", "/host ← / (read-only)"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Describe = %q, want %q (-want +got):\n%s", got, want, diff)
	}
}

func TestDescribeEmptyMountsIsEmpty(t *testing.T) {
	if got := Describe(nil); len(got) != 0 {
		t.Errorf("Describe(nil) = %q, want empty", got)
	}
}
