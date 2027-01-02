package readback

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// writeFile writes content to rel under home, creating parent directories.
func writeFile(t *testing.T, home, rel, content string) {
	t.Helper()
	full := filepath.Join(home, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
}

// writeFileSized writes a file of exactly size bytes to rel under home.
func writeFileSized(t *testing.T, home, rel string, size int) {
	t.Helper()
	writeFile(t, home, rel, string(make([]byte, size)))
}

// entryFor returns the manifest entry keyed key, and whether it exists.
func entryFor(m Manifest, key string) (ManifestEntry, bool) {
	for _, entry := range m.Entries {
		if entry.Key == key {
			return entry, true
		}
	}
	return ManifestEntry{}, false
}

// manifestEntriesWithoutProbe excludes the credential probe entry every
// opencode2 manifest records, so a test can assert what file entries were
// recorded.
func manifestEntriesWithoutProbe(m Manifest) []ManifestEntry {
	entries := make([]ManifestEntry, 0, len(m.Entries))
	for _, entry := range m.Entries {
		if entry.Key != opencode2ProbeKey {
			entries = append(entries, entry)
		}
	}
	return entries
}

func TestManifestChangedDetectsContentAndPresence(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")
	base, _ := TakeManifest(home, "opencode2")
	writeFile(t, home, ".config/opencode/opencode.jsonc", "b")
	next, _ := TakeManifest(home, "opencode2")
	if got := next.Changed(base); len(got) != 1 || got[0] != ".config/opencode/opencode.jsonc" {
		t.Fatalf("got %v", got)
	}
}

func TestManifestChangedIgnoresMetadataWhenHashedContentMatches(t *testing.T) {
	const (
		modelsPath = ".pi/agent/models.json"
		mcpPath    = ".pi/agent/mcp.json"
	)
	home := t.TempDir()
	writeFile(t, home, modelsPath, `{"providers":{"openai":{"model":"a"}}}`)
	writeFile(t, home, mcpPath, `{"mcpServers":{"docs":{"url":"https://docs.example"}}}`)

	baselineTime := time.Now().Add(-time.Hour)
	for _, key := range []string{modelsPath, mcpPath} {
		file := filepath.Join(home, key)
		require.NoError(t, os.Chtimes(file, baselineTime, baselineTime))
	}
	baseline := mustManifest(t, home, "pi")

	nextTime := baselineTime.Add(time.Second)
	for _, key := range []string{modelsPath, mcpPath} {
		file := filepath.Join(home, key)
		require.NoError(t, os.Chtimes(file, nextTime, nextTime))
	}
	next := mustManifest(t, home, "pi")

	if diff := cmp.Diff([]string(nil), next.Changed(baseline)); diff != "" {
		t.Errorf("metadata-only rewrites changed the manifest (-want +got):\n%s", diff)
	}
}

func TestManifestChangedDetectsContentWhenMetadataMatches(t *testing.T) {
	const key = ".pi/agent/models.json"
	home := t.TempDir()
	writeFile(t, home, key, `{"providers":{"openai":{"model":"a"}}}`)
	file := filepath.Join(home, key)
	modTime := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(file, modTime, modTime))
	baseline := mustManifest(t, home, "pi")

	writeFile(t, home, key, `{"providers":{"openai":{"model":"b"}}}`)
	require.NoError(t, os.Chtimes(file, modTime, modTime))
	next := mustManifest(t, home, "pi")

	if diff := cmp.Diff([]string{key}, next.Changed(baseline)); diff != "" {
		t.Errorf("content change with matching metadata was not detected (-want +got):\n%s", diff)
	}
}

func TestManifestOpaqueOverCap(t *testing.T) {
	home := t.TempDir()
	writeFileSized(t, home, ".config/opencode/opencode.jsonc", MaxHashedBytes+1)
	m, _ := TakeManifest(home, "opencode2")
	found := false
	for _, e := range m.Entries {
		if e.Key == ".config/opencode/opencode.jsonc" {
			found = true
			if e.Hash != "" {
				t.Fatal("over-cap file must be recorded opaque")
			}
		}
	}
	if !found {
		t.Fatal("an over-cap declared file must still appear as an opaque entry")
	}
}

func TestTakeManifestRecordsDeclaredFiles(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")
	m, err := TakeManifest(home, "opencode2")

	require.NoError(t, err)
	entry, ok := entryFor(m, ".config/opencode/opencode.jsonc")
	require.True(t, ok, "declared file must appear in the manifest")
	require.EqualValues(t, 1, entry.Size)
	require.NotEmpty(t, entry.Hash)
	require.False(t, entry.ModTime.IsZero(), "a file entry carries its mtime")
}

func TestTakeManifestDoesNotBlockOnAFIFOInsteadOfAConfigDirectory(t *testing.T) {
	home := t.TempDir()
	configDirectory := filepath.Join(home, ".config", "opencode")
	require.NoError(t, os.MkdirAll(filepath.Dir(configDirectory), 0o750))
	require.NoError(t, syscall.Mkfifo(configDirectory, 0o600))
	type readResult struct {
		manifest Manifest
		readBack ReadBack
		err      error
	}
	finished := make(chan readResult, 1)
	go func() {
		manifest, err := TakeManifest(home, "opencode2")
		if err != nil {
			finished <- readResult{err: err}
			return
		}
		readBack, err := Read(home, "opencode2", Manifest{})
		finished <- readResult{manifest: manifest, readBack: readBack, err: err}
	}()

	select {
	case result := <-finished:
		require.NoError(t, result.err)
		require.Empty(t, manifestEntriesWithoutProbe(result.manifest))
		require.Empty(t, result.readBack.ConfigPaths)
	case <-time.After(2 * time.Second):
		// Release a blocking open so a regression does not leave a reader behind.
		writer, err := os.OpenFile(configDirectory, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			defer func() { _ = writer.Close() }()
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
			}
		}
		t.Fatal("reading a FIFO in place of the config directory blocked")
	}
}

func TestTakeManifestHashesDistinctContentDistinctly(t *testing.T) {
	sameHome, otherHome := t.TempDir(), t.TempDir()
	writeFile(t, sameHome, ".config/opencode/opencode.jsonc", "a")
	writeFile(t, otherHome, ".config/opencode/opencode.jsonc", "a")
	changedHome := t.TempDir()
	writeFile(t, changedHome, ".config/opencode/opencode.jsonc", "b")

	sameEntry, ok := entryFor(mustOpencodeManifest(t, sameHome), ".config/opencode/opencode.jsonc")
	require.True(t, ok)
	otherEntry, ok := entryFor(mustOpencodeManifest(t, otherHome), ".config/opencode/opencode.jsonc")
	require.True(t, ok)
	changedEntry, ok := entryFor(mustOpencodeManifest(t, changedHome), ".config/opencode/opencode.jsonc")
	require.True(t, ok)

	require.Equal(t, sameEntry.Hash, otherEntry.Hash, "equal content hashes equally")
	require.NotEqual(t, sameEntry.Hash, changedEntry.Hash, "distinct content hashes distinctly")
}

func TestTakeManifestLeavesUndeclaredFilesOut(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")
	writeFile(t, home, "notes.txt", "irrelevant")

	m := mustOpencodeManifest(t, home)

	_, ok := entryFor(m, "notes.txt")
	require.False(t, ok, "an undeclared file must not be walked")
}

func TestTakeManifestExactFileSelectsNoSibling(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".claude/.credentials.json", "a")
	writeFile(t, home, ".claude/.credentials.json.bak", "b")

	m := mustManifest(t, home, "claude-code")

	require.Equal(t, []string{".claude/.credentials.json"}, manifestKeys(m),
		"an exact declared file selects itself, not a similarly named sibling")
}

func TestTakeManifestGlobSelectsDirectChildrenOnly(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")
	writeFile(t, home, ".config/opencode/other.jsonc", "b")
	writeFile(t, home, ".config/opencode/nested/deep.jsonc", "c")

	m := mustOpencodeManifest(t, home)

	require.Equal(
		t,
		[]string{".config/opencode/opencode.jsonc", ".config/opencode/other.jsonc"},
		manifestKeys(Manifest{Entries: manifestEntriesWithoutProbe(m)}),
		"a dir/* glob selects the files directly under it, not nested ones",
	)
}

func TestTakeManifestUnknownAgentIsEmpty(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")

	m, err := TakeManifest(home, "no-such-agent")

	require.NoError(t, err)
	require.Empty(t, m.Entries)
}

func TestTakeManifestMissingDeclaredPathIsNotAnError(t *testing.T) {
	m, err := TakeManifest(t.TempDir(), "opencode2")

	require.NoError(t, err)
	require.Empty(t, manifestEntriesWithoutProbe(m))
}

func TestManifestChangedIgnoresUnchangedManifest(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")

	base := mustOpencodeManifest(t, home)
	next := mustOpencodeManifest(t, home)

	require.Empty(t, next.Changed(base))
}

func TestManifestChangedReportsAddedAndRemovedKeys(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")
	base := mustOpencodeManifest(t, home)

	writeFile(t, home, ".config/opencode/other.jsonc", "b")
	next := mustOpencodeManifest(t, home)

	require.Equal(t, []string{".config/opencode/other.jsonc"}, next.Changed(base))
	require.Equal(t, []string{".config/opencode/other.jsonc"}, base.Changed(next))
}

func TestManifestChangedDetectsOpaqueSizeChange(t *testing.T) {
	home := t.TempDir()
	writeFileSized(t, home, ".config/opencode/opencode.jsonc", MaxHashedBytes+1)
	base := mustOpencodeManifest(t, home)

	writeFileSized(t, home, ".config/opencode/opencode.jsonc", MaxHashedBytes+2)
	next := mustOpencodeManifest(t, home)

	require.Equal(t, []string{".config/opencode/opencode.jsonc"}, next.Changed(base))
}

func TestManifestEntriesAreSortedByKey(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/z.jsonc", "z")
	writeFile(t, home, ".config/opencode/a.jsonc", "a")

	m := mustOpencodeManifest(t, home)

	require.Equal(
		t,
		[]string{".config/opencode/a.jsonc", ".config/opencode/z.jsonc", opencode2ProbeKey},
		manifestKeys(m),
	)
}

func manifestKeys(m Manifest) []string {
	keys := make([]string, 0, len(m.Entries))
	for _, entry := range m.Entries {
		keys = append(keys, entry.Key)
	}
	return keys
}

func mustOpencodeManifest(t *testing.T, home string) Manifest {
	t.Helper()
	m, err := TakeManifest(home, "opencode2")
	require.NoError(t, err)
	return m
}

// mustManifest is mustOpencodeManifest for any agent name.
func mustManifest(t *testing.T, home, agentName string) Manifest {
	t.Helper()
	m, err := TakeManifest(home, agentName)
	require.NoError(t, err)
	return m
}

// TestManifestHashCapBoundary pins the hash cap's literal bounds: a file exactly
// at 256 KiB is hashed, one byte more is opaque. The sizes are literal so the
// constant's own integer mutants change the outcome.
func TestManifestHashCapBoundary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		size   int
		hashed bool
	}{
		{name: "exactly at the cap", size: 256 * 1024, hashed: true},
		{name: "one byte over the cap", size: 256*1024 + 1, hashed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeFileSized(t, home, ".config/opencode/opencode.jsonc", tc.size)

			entry, ok := entryFor(mustOpencodeManifest(t, home), ".config/opencode/opencode.jsonc")

			require.True(t, ok)
			if tc.hashed {
				require.NotEmpty(t, entry.Hash, "a file at the cap is hashed")
			} else {
				require.Empty(t, entry.Hash, "a file over the cap stays opaque")
			}
		})
	}
}

// TestAppendDeclaredPathDedupesOverlappingPaths: a file two declared paths both
// select is recorded once, because the first marks it seen.
func TestAppendDeclaredPathDedupesOverlappingPaths(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")
	var manifest Manifest
	seen := map[string]bool{}
	root, err := os.OpenRoot(home)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	appendDeclaredPath(&manifest, seen, root, ".config/opencode/*")
	appendDeclaredPath(&manifest, seen, root, ".config/opencode/opencode.jsonc")

	require.Len(t, manifest.Entries, 1, "a file selected by two declared paths is recorded once")
}

// TestAppendDeclaredPathRecordsTheUnseenFilesAfterASeenOne: a glob over a
// directory whose first file an earlier declared path already recorded still
// records the rest.
func TestAppendDeclaredPathRecordsTheUnseenFilesAfterASeenOne(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/a.json", "a")
	writeFile(t, home, ".config/opencode/b.json", "b")
	var manifest Manifest
	seen := map[string]bool{}
	root, err := os.OpenRoot(home)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	appendDeclaredPath(&manifest, seen, root, ".config/opencode/a.json")
	appendDeclaredPath(&manifest, seen, root, ".config/opencode/*")

	require.Len(t, manifest.Entries, 2)
}

// TestChangedReportsAKeyPresentInOneManifestOnly: a key present in the current
// manifest and absent from the baseline is a change, even when its entry is the
// zero value.
func TestChangedReportsAKeyPresentInOneManifestOnly(t *testing.T) {
	next := Manifest{Entries: []ManifestEntry{{Key: "only"}}}

	require.Equal(t, []string{"only"}, next.Changed(Manifest{}))
	require.Equal(t, []string{"only"}, (Manifest{}).Changed(next))
}

// TestChangedSortsItsKeys: Changed returns its keys sorted, however the entries
// are ordered.
func TestChangedSortsItsKeys(t *testing.T) {
	baseline := Manifest{Entries: []ManifestEntry{
		{Key: "c", Hash: "1"}, {Key: "a", Hash: "1"}, {Key: "b", Hash: "1"},
	}}
	next := Manifest{Entries: []ManifestEntry{
		{Key: "c", Hash: "2"}, {Key: "a", Hash: "2"}, {Key: "b", Hash: "2"},
	}}

	require.Equal(t, []string{"a", "b", "c"}, next.Changed(baseline))
}

// TestDiffersComparesOpaqueFileOnSizeAndMtime: an opaque file has no hash, so
// its size or mtime changes remain evidence.
func TestDiffersComparesOpaqueFileOnSizeAndMtime(t *testing.T) {
	base := ManifestEntry{Key: "f", Size: 1, ModTime: time.Unix(1, 0)}

	require.False(t, differs(base, base))
	require.True(t, differs(ManifestEntry{Key: "f", Size: 2, ModTime: base.ModTime}, base),
		"a size change differs")
	require.True(t, differs(ManifestEntry{Key: "f", Size: 1, ModTime: time.Unix(2, 0)}, base),
		"an mtime change differs")
}

// TestDiffersComparesProbeOnHashAlone: a probe entry is compared on its hash
// alone, so a file's size and mtime never make an unchanged probe differ.
func TestDiffersComparesProbeOnHashAlone(t *testing.T) {
	probe := ManifestEntry{Key: opencode2ProbeKey, Hash: "h"}
	previous := ManifestEntry{Key: opencode2ProbeKey, Size: 5, ModTime: time.Unix(3, 0), Hash: "h"}

	require.False(t, differs(probe, previous), "a probe ignores size and mtime")
	require.True(t, differs(ManifestEntry{Key: opencode2ProbeKey, Hash: "other"}, previous))
}

// TestIsProbeClassifiesSizeAndMtime pins the classifier: only an entry with
// both a zero size and a zero mtime is a probe.
func TestIsProbeClassifiesSizeAndMtime(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry ManifestEntry
		want  bool
	}{
		{name: "probe", entry: ManifestEntry{Size: 0, ModTime: time.Time{}}, want: true},
		{name: "file with content", entry: ManifestEntry{Size: 5}, want: false},
		{name: "empty file with mtime", entry: ManifestEntry{Size: 0, ModTime: time.Unix(1, 0)}, want: false},
		{name: "one byte file", entry: ManifestEntry{Size: 1}, want: false},
		{name: "negative size", entry: ManifestEntry{Size: -1}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isProbe(tc.entry))
		})
	}
}

// TestSortEntriesOrdersByKey: sortEntries sorts a manifest's entries by key.
func TestSortEntriesOrdersByKey(t *testing.T) {
	entries := []ManifestEntry{{Key: "b"}, {Key: "c"}, {Key: "a"}}

	sortEntries(entries)

	require.Equal(t, []string{"a", "b", "c"}, manifestKeys(Manifest{Entries: entries}))
}

// TestEntryKeyLessIsAStrictWeakOrdering: distinct keys order by value, and a key
// is never less than itself, so equal keys keep their order.
func TestEntryKeyLessIsAStrictWeakOrdering(t *testing.T) {
	a := ManifestEntry{Key: "a"}
	b := ManifestEntry{Key: "b"}

	require.True(t, entryKeyLess(a, b))
	require.False(t, entryKeyLess(b, a))
	require.False(t, entryKeyLess(a, a), "equal keys are not ordered")
}

// readBacklessAgent is a registered stub that does not implement
// agent.ReadBackDescriber, so tests can drive the "no read-back capability"
// branch.
type readBacklessAgent struct{ name string }

func (a readBacklessAgent) Name() string             { return a.name }
func (readBacklessAgent) ConfigDirName() string      { return "stub" }
func (readBacklessAgent) Experimental() bool         { return false }
func (readBacklessAgent) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }

// withReadBacklessAgent registers a describer-less stub under name for the test,
// restoring the built-in afterward.
func withReadBacklessAgent(t *testing.T, name string) {
	t.Helper()
	original, ok := agent.Lookup(name)
	require.True(t, ok, "the replaced name must be a registered agent")
	agent.Register(readBacklessAgent{name: name})
	t.Cleanup(func() { agent.Register(original) })
}

// TestTakeManifestAgentWithoutDescriberIsEmpty: an agent without a
// ReadBackDescriber yields an empty manifest, never a panic or an error.
func TestTakeManifestAgentWithoutDescriberIsEmpty(t *testing.T) {
	withReadBacklessAgent(t, "codex")
	home := t.TempDir()
	writeFile(t, home, ".codex/auth.json", "{}")

	manifest, err := TakeManifest(home, "codex")

	require.NoError(t, err)
	require.Empty(t, manifest.Entries)
}

// TestAppendCredentialProbesSkipsASeenSource: a probe source already recorded is
// not probed or appended again.
func TestAppendCredentialProbesSkipsASeenSource(t *testing.T) {
	var manifest Manifest
	seen := map[string]bool{probeSource("opencode2", opencode2ProbeID): true}

	outcomes := appendCredentialProbes(&manifest, seen, t.TempDir(), "opencode2")

	require.Empty(t, outcomes)
	require.Empty(t, manifest.Entries)
}

func TestTakeManifestRecordsAnOverfullGlobDirectoryAsOneUnreadableEntry(t *testing.T) {
	home := t.TempDir()
	for index := range 257 {
		writeFile(t, home, filepath.Join(".kimi-code/credentials", fmt.Sprintf("%05d.json", index)), "{}")
	}

	m := mustManifest(t, home, "kimi-code")

	var globEntries []ManifestEntry
	for _, entry := range m.Entries {
		if strings.HasPrefix(entry.Key, ".kimi-code/credentials/") {
			globEntries = append(globEntries, entry)
		}
	}
	require.Equal(t, []ManifestEntry{{
		Key: ".kimi-code/credentials/*.json", Size: 0, ModTime: time.Time{}, Hash: unreadableProbeHash,
	}}, globEntries,
		"a glob directory over the entry bound is one unreadable entry, not a partial listing")
}

func TestTakeManifestListsAFullGlobDirectory(t *testing.T) {
	home := t.TempDir()
	for index := range 256 {
		writeFile(t, home, filepath.Join(".kimi-code/credentials", fmt.Sprintf("%05d.json", index)), "{}")
	}

	m := mustManifest(t, home, "kimi-code")

	require.Len(t, m.Entries, 256, "a glob directory at the 256-entry bound is listed file by file")
}

func TestTakeManifestReadsAnExactPathWithoutListingItsDirectory(t *testing.T) {
	home := t.TempDir()
	for index := range 257 {
		writeFile(t, home, filepath.Join(".claude", fmt.Sprintf("junk-%05d", index)), "x")
	}
	writeFile(t, home, ".claude/.credentials.json", "{}")

	m := mustManifest(t, home, "claude-code")

	require.Equal(t, []string{".claude/.credentials.json"}, manifestKeys(m),
		"an exact declared file is read directly, whatever its directory holds")
	require.Equal(t, int64(2), m.Entries[0].Size, "the entry describes the file, not an unreadable listing")
	require.NotEqual(t, unreadableProbeHash, m.Entries[0].Hash)
}

func TestManifestChangedReportsOnlyTheGlobAcrossAnOverfullBaseline(t *testing.T) {
	overfull := ManifestEntry{
		Key: ".config/opencode/*", Size: 0, ModTime: time.Time{}, Hash: unreadableProbeHash,
	}
	file := ManifestEntry{
		Key: ".config/opencode/opencode.json", Size: 2, ModTime: time.Unix(1, 0), Hash: "a",
	}
	other := ManifestEntry{
		Key: ".kimi-code/config.toml", Size: 2, ModTime: time.Unix(1, 0), Hash: "b",
	}
	changedOther := other
	changedOther.Hash = "c"

	require.Equal(
		t,
		[]string{".config/opencode/*", ".kimi-code/config.toml"},
		Manifest{
			Entries: []ManifestEntry{file, changedOther},
		}.Changed(
			Manifest{Entries: []ManifestEntry{overfull, other}},
		),
		"a file under a glob that was overfull at the baseline has no evidence of a change",
	)
	require.Equal(t, []string{".config/opencode/*"},
		Manifest{Entries: []ManifestEntry{overfull}}.Changed(Manifest{Entries: []ManifestEntry{file}}),
		"a file under a glob that is overfull now is not reported removed")
}

func TestManifestChangedTreatsAFileNamedLikeAGlobAsAFile(t *testing.T) {
	starFile := ManifestEntry{Key: ".config/opencode/*", Size: 2, ModTime: time.Unix(1, 0), Hash: "a"}
	file := ManifestEntry{Key: ".config/opencode/opencode.json", Size: 2, ModTime: time.Unix(1, 0), Hash: "b"}
	changedFile := file
	changedFile.Hash = "c"

	require.Equal(
		t,
		[]string{".config/opencode/opencode.json"},
		Manifest{
			Entries: []ManifestEntry{starFile, changedFile},
		}.Changed(
			Manifest{Entries: []ManifestEntry{starFile, file}},
		),
		"an agent-named file whose name is a glob is a file, not an overfull glob hiding its siblings",
	)
}

// The pi settings group judges the digest the read-back takes for pi's settings
// at both points of a session. #1799: pi starts with the settings.json the
// launcher merged from the generic, per-slug, project, and sibling scopes, and
// rewrites it with its own state alone, so only the state-free content of the
// file decides whether the session changed a setting.
func TestManifestPiStateOnlyRewriteIsNoChange(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, piSettingsKey, mergedPiSettings)
	baseline, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	writeFile(t, home, piSettingsKey, piSettingsReindentedWithState)
	next, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	baselineEntry, ok := entryFor(baseline, piSettingsKey)
	require.True(t, ok)
	nextEntry, ok := entryFor(next, piSettingsKey)
	require.True(t, ok)
	require.NotEqual(t, baselineEntry.Size, nextEntry.Size, "pi's save moves the size like any save does")
	require.NotEqual(
		t, baselineEntry.ModTime, nextEntry.ModTime, "pi's save moves the mtime like any save does",
	)
	require.Empty(t, next.Changed(baseline), "a state-only rewrite is pi's bookkeeping, not a change")
}

// TestManifestPiChangedSettingStaysChanged: the same rewrite with a changed
// setting stays a change, so the strict seed-only warning still fires for it.
func TestManifestPiChangedSettingStaysChanged(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, piSettingsKey, mergedPiSettings)
	baseline, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	writeFile(t, home, piSettingsKey, piSettingsWithAChangedModel)
	next, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	require.Equal(t, []string{piSettingsKey}, next.Changed(baseline))
}

// TestManifestPiRewriteItCannotParseStaysChanged: a rewrite pi's settings
// parser cannot read keeps the plain digest, so it reports a change like any
// unreadable content.
func TestManifestPiRewriteItCannotParseStaysChanged(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, piSettingsKey, mergedPiSettings)
	baseline, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	writeFile(t, home, piSettingsKey, `{`)
	next, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	require.Equal(t, []string{piSettingsKey}, next.Changed(baseline))
}

// TestManifestPiTouchOnlyRewriteIsNoChange: pi's save of the very bytes it
// held moves nothing — the state-free digest judges the content, so a save
// without a state difference is silent, although its mtime moved.
func TestManifestPiTouchOnlyRewriteIsNoChange(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, piSettingsKey, mergedPiSettings)
	baseline, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	writeFile(t, home, piSettingsKey, mergedPiSettings)
	next, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	baselineEntry, ok := entryFor(baseline, piSettingsKey)
	require.True(t, ok)
	nextEntry, ok := entryFor(next, piSettingsKey)
	require.True(t, ok)
	require.NotEqual(t, baselineEntry.ModTime, nextEntry.ModTime, "the save moved the mtime")
	require.Empty(t, next.Changed(baseline), "a save that changed nothing is no change")
}

// TestManifestPiOverCapSettingsComparesItsMetadata: a settings file over the
// read cap is opaque at both points, and pi's rewrite of it — larger, and with
// a moved mtime — is still a change, so a digest it cannot read never quiets
// what it cannot read.
func TestManifestPiOverCapSettingsComparesItsMetadata(t *testing.T) {
	home := t.TempDir()
	writeFileSized(t, home, piSettingsKey, MaxHashedBytes+2)
	baseline, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	writeFileSized(t, home, piSettingsKey, MaxHashedBytes+3)
	next, err := TakeManifest(home, "pi")
	require.NoError(t, err)

	baselineEntry, ok := entryFor(baseline, piSettingsKey)
	require.True(t, ok)
	nextEntry, ok := entryFor(next, piSettingsKey)
	require.True(t, ok)
	require.Empty(t, baselineEntry.Hash, "an over-cap file is opaque at the baseline too")
	require.Empty(t, nextEntry.Hash)
	require.Equal(t, []string{piSettingsKey}, next.Changed(baseline), "the moved size alone is a change")
}
