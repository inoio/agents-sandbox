package readback

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// MaxHashedBytes caps the size of a file whose content is hashed. A larger
// declared file (opencode2's ~13 MB churny database) is recorded opaque:
// size and mtime only. It is also the bound the write-back reads a candidate
// config file under, so a file the read-back recorded opaque is never copied
// back half-read.
const MaxHashedBytes = 256 * 1024

// ManifestEntry is one declared path or credential probe in a baseline
// manifest. It holds metadata and a digest, never a file or secret value.
type ManifestEntry struct {
	// Key is the sandbox-home-relative file path, "<agent>:<probe>" for a
	// database probe, or the declared glob for an overfull glob directory.
	Key string
	// Size is the entry's byte size, 0 for a probe or an overfull glob.
	Size int64
	// ModTime is the entry's modification time, zero for a probe or an
	// overfull glob.
	ModTime time.Time
	// Hash is the sha256 hex digest of the entry's content. It is empty only
	// for an opaque (over-cap) file entry; for a probe it is the digest of the
	// probed rows, and an overfull glob carries the unreadable digest.
	Hash string
}

// Manifest is the baseline of an agent's declared config and credential paths,
// taken when a session starts and refreshed when it ends. Change detection
// compares two manifests; the manifest itself never carries a value.
type Manifest struct {
	Entries []ManifestEntry
}

// TakeManifest records a ManifestEntry for every declared path of the named
// agent plus exactly one probe digest per agent credential probe. Files over
// MaxHashedBytes are recorded opaque (size+mtime, no hash); a probe entry
// carries neither size nor mtime, only the digest of the rows it read — or the
// sentinel hash when that read failed. An agent with no declared paths yields
// an empty manifest, never an error; a declared path that does not exist yet is
// simply absent, so a first run has nothing to compare against.
func TakeManifest(home, agentName string) (Manifest, error) {
	return collectReadBack(home, agentName).manifest, nil
}

// readBackCollection is one pass over an agent's home: the baseline manifest and
// the outcome of each credential probe. TakeManifest and Read share it, so a
// probe's manifest digest and the credentials Read reports come from the same
// database read and cannot disagree.
type readBackCollection struct {
	manifest        Manifest
	probes          []probeOutcome
	unreadableGlobs []string
}

// probeOutcome is one credential probe's result: the source key it is recorded
// under, the credentials it found, and whether its store was unreadable this run.
//
//exhaustruct:ignore
type probeOutcome struct {
	source      string
	credentials []Credential
	unreadable  bool
}

// collectReadBack walks the named agent's declared paths and runs its credential
// probes once, producing the manifest together with the probe outcomes.
func collectReadBack(home, agentName string) readBackCollection {
	var manifest Manifest
	var unreadableGlobs []string
	seen := map[string]bool{}
	// A home that cannot be opened (not created yet) has no declared file.
	if root, err := os.OpenRoot(home); err == nil {
		for _, declaredPath := range declaredReadBackPaths(agentName) {
			if !appendDeclaredPath(&manifest, seen, root, declaredPath) {
				unreadableGlobs = append(unreadableGlobs, declaredPath)
			}
		}
		_ = root.Close()
	}
	probes := appendCredentialProbes(&manifest, seen, home, agentName)
	sortEntries(manifest.Entries)
	return readBackCollection{manifest: manifest, probes: probes, unreadableGlobs: unreadableGlobs}
}

// appendCredentialProbes appends exactly one entry per credential probe the
// named agent declares, keyed "<agent>:<probe>" and carrying the digest of the
// rows the probe read — or the sentinel hash when that read failed, so an
// unreadable database never looks like a removed probe. It returns each probe's
// outcome for Read to report.
func appendCredentialProbes(
	manifest *Manifest,
	seen map[string]bool,
	home, agentName string,
) []probeOutcome {
	var outcomes []probeOutcome
	for _, probe := range declaredCredentialProbes(agentName) {
		key := probeSource(agentName, probe)
		if seen[key] {
			continue
		}
		result := runCredentialProbe(agentName, home, probe)
		seen[key] = true
		manifest.Entries = append(manifest.Entries, ManifestEntry{
			Key:     key,
			Size:    0,
			ModTime: time.Time{},
			Hash:    result.RowHash,
		})
		outcomes = append(outcomes, probeOutcome{
			source:      key,
			credentials: result.Credentials,
			unreadable:  result.Unreadable,
		})
	}
	return outcomes
}

// declaredReadBackPaths returns the home-relative paths the named agent's
// read-back declares, or nothing for an agent without a ReadBackDescriber
// (unknown, or not yet verified). An unverified agent yields an empty manifest,
// never an error.
func declaredReadBackPaths(agentName string) []string {
	// An unknown agent yields the nil Agent, for which AsReadBackDescriber is
	// false, so no separate lookup guard is needed.
	a, _ := agent.Lookup(agentName)
	describer, ok := agent.AsReadBackDescriber(a)
	if !ok {
		return nil
	}
	return describer.ReadBackPaths()
}

// declaredCredentialProbes returns the credential probes the named agent's
// read-back declares, or nothing for an agent without a ReadBackDescriber. An
// unverified agent yields no probe, never an error.
func declaredCredentialProbes(agentName string) []string {
	// An unknown agent yields the nil Agent, for which AsReadBackDescriber is
	// false, so no separate lookup guard is needed.
	a, _ := agent.Lookup(agentName)
	describer, ok := agent.AsReadBackDescriber(a)
	if !ok {
		return nil
	}
	return describer.CredentialProbes()
}

// probeSource names a credential probe in a Credential source or a manifest
// key: "<agent>:<probe>".
func probeSource(agentName, probe string) string {
	return agentName + ":" + probe
}

// maxGlobDirectoryEntries bounds the directory entries a glob declared path
// lists. The sandboxed agent controls the home, so an unbounded listing would let
// it stretch every read-back and grow the recorded manifest.
const maxGlobDirectoryEntries = 256

// appendDeclaredPath appends a manifest entry for every regular file a declared
// path selects: an exact home-relative path, read directly, or a glob whose
// pattern is its last element and matches the files of its directory. A glob
// whose directory holds more than maxGlobDirectoryEntries entries is recorded as
// one entry keyed by the glob, carrying the unreadable digest, so an overfull
// store is neither partly listed nor taken for an empty one. A file selected
// twice by overlapping declared paths is recorded once. A file over
// MaxHashedBytes is recorded opaque (size and mtime, no hash). It reports false
// for an overfull glob, whose files are undetermined.
func appendDeclaredPath(manifest *Manifest, seen map[string]bool, root *os.Root, declaredPath string) bool {
	directory, pattern := filepath.Dir(declaredPath), filepath.Base(declaredPath)
	if !isGlobPattern(pattern) {
		appendHomeFile(manifest, seen, root, declaredPath)
		return true
	}
	// A missing or unreadable directory lists no entries; a matching
	// subdirectory is refused below as not a regular file.
	// One entry past the bound is enough to tell an overfull directory.
	//
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any listing past the bound tells an overfull directory; reading one more entry changes only the memory spent"
	entries := readHomeDirectory(root, directory, maxGlobDirectoryEntries+1)
	if len(entries) > maxGlobDirectoryEntries {
		appendUnreadableGlob(manifest, declaredPath)
		return false
	}
	for _, entry := range entries {
		if matched, _ := filepath.Match(pattern, entry.Name()); matched {
			appendHomeFile(manifest, seen, root, filepath.Join(directory, entry.Name()))
		}
	}
	return true
}

// isGlobPattern reports whether a declared path element carries a
// filepath.Match metacharacter.
func isGlobPattern(element string) bool {
	return strings.ContainsAny(element, `*?[\`)
}

// appendHomeFile appends the manifest entry of the home-relative regular file
// key, once.
func appendHomeFile(manifest *Manifest, seen map[string]bool, root *os.Root, key string) {
	if seen[key] {
		return
	}
	file, ok := readHomeFile(root, key, MaxHashedBytes)
	if !ok {
		return
	}
	seen[key] = true
	manifest.Entries = append(manifest.Entries, describeFile(key, file))
}

// appendUnreadableGlob appends the one entry an overfull glob directory is
// recorded as: the glob as its key and the unreadable digest, so two overfull
// reads compare equal and a transition into or out of it is a change.
func appendUnreadableGlob(manifest *Manifest, declaredPath string) {
	manifest.Entries = append(manifest.Entries, ManifestEntry{
		Key: declaredPath, Size: 0, ModTime: time.Time{}, Hash: unreadableProbeHash,
	})
}

// describeFile records a home file's size and mtime under its home-relative
// key, and hashes its content when it was read. pi's settings entry hashes the
// state-free encoding (piStateFreeHash), so pi's own rewrites of the file are
// no content change.
func describeFile(key string, file homeFile) ManifestEntry {
	entry := ManifestEntry{Key: key, Size: file.size, ModTime: file.modTime, Hash: ""}
	if file.data == nil {
		return entry
	}
	entry.Hash = piStateFreeHash(key, file.data)
	return entry
}

// Changed returns the keys whose size, mtime, or hash differs from prev, plus
// keys present in one manifest and not the other, sorted. A probe entry carries
// neither a size nor an mtime, so it is compared on its hash alone. A file under
// a glob that is overfull in either manifest is not reported: only the glob
// entry's own appearance or disappearance is.
func (m Manifest) Changed(prev Manifest) []string {
	previous := indexEntries(prev.Entries)
	current := indexEntries(m.Entries)
	overfull := append(overfullGlobs(prev.Entries), overfullGlobs(m.Entries)...)

	var changed []string
	for key, entry := range current {
		other, seen := previous[key]
		if (!seen || differs(entry, other)) && !underAnyGlob(key, overfull) {
			changed = append(changed, key)
		}
	}
	for key := range previous {
		if _, seen := current[key]; !seen && !underAnyGlob(key, overfull) {
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	return changed
}

// overfullGlobs returns the keys of the overfull glob entries: their files were
// not listed, so a file under one has no evidence of a change either way. It
// takes every probe-shaped key; a credential probe's "<agent>:<probe>" carries no
// metacharacter, so as a pattern it selects no other key.
func overfullGlobs(entries []ManifestEntry) []string {
	var globs []string
	for _, entry := range entries {
		if isProbe(entry) {
			globs = append(globs, entry.Key)
		}
	}
	return globs
}

// overfullGlobPaths returns the declared glob paths recorded overfull in
// entries: the probe-shaped entries whose key is a glob. A credential probe's
// "<agent>:<probe>" is no glob, and a file named like one carries a size and an
// mtime.
func overfullGlobPaths(entries []ManifestEntry) []string {
	var globs []string
	for _, entry := range entries {
		if isProbe(entry) && isGlobPattern(filepath.Base(entry.Key)) {
			globs = append(globs, entry.Key)
		}
	}
	return globs
}

// underAnyGlob reports whether key is a file a glob selects, the glob key
// itself excluded, so the glob entry's own transition is still a change.
func underAnyGlob(key string, globs []string) bool {
	for _, glob := range globs {
		if matched, _ := filepath.Match(glob, key); matched && key != glob {
			return true
		}
	}
	return false
}

// indexEntries indexes entries by key.
func indexEntries(entries []ManifestEntry) map[string]ManifestEntry {
	indexed := make(map[string]ManifestEntry, len(entries))
	for _, entry := range entries {
		indexed[entry.Key] = entry
	}
	return indexed
}

// differs reports whether the current entry's size, mtime, or hash differs from
// the previous one. A probe entry is compared on its hash alone, and so is pi's
// settings entry: its digest is the state-free encoding of the content (see
// piStateFreeHash), and every rewrite of pi's own save moves the file's size and
// mtime without a change, so the state-free content alone decides.
func differs(current, previous ManifestEntry) bool {
	if current.Hash != previous.Hash {
		return true
	}
	if isProbe(current) || isPiSettingsDigest(current) {
		return false
	}
	return current.Size != previous.Size || !current.ModTime.Equal(previous.ModTime)
}

// isPiSettingsDigest reports whether the entry is a pi settings digest, taken
// over the content without pi's own state. An opaque entry (no digest was
// taken) compares by its metadata like any other file.
func isPiSettingsDigest(entry ManifestEntry) bool {
	return entry.Hash != "" && entry.Key == piSettingsKey
}

// sortEntries orders entries by key, so a manifest is deterministic.
func sortEntries(entries []ManifestEntry) {
	sort.Slice(entries, func(i, j int) bool { return entryKeyLess(entries[i], entries[j]) })
}

// entryKeyLess orders two entries by key. It is a strict weak ordering: an entry
// is never less than itself, so entries with equal keys keep their order.
func entryKeyLess(a, b ManifestEntry) bool {
	return a.Key < b.Key
}

// isProbe reports whether entry names a credential probe or an overfull glob
// rather than a file: neither carries a size nor an mtime, while every file
// entry carries at least one of them (a file's mtime is never zero). Both are
// compared on their digest alone and name no file to read.
func isProbe(entry ManifestEntry) bool {
	return entry.Size == 0 && entry.ModTime.IsZero()
}
