package reprovision

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	config "github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// hostCopyRecordPath is where, under the VM home, the launcher records what the
// drop-in copy wrote. It lives on the home volume beside the files it describes,
// so all are reset together.
const hostCopyRecordPath = ".local/state/agents-sandbox/host-copy.json"

// HostCopy is what a run knows about the drop-in copy of the host's agent config.
type HostCopy struct {
	// Enabled is whether this run copies (provision-host-config).
	Enabled bool
	// ConfigPaths are the VM paths of the config and credential files the copy
	// selects on this host, whether or not it is enabled.
	ConfigPaths []string
}

// hostCopyRecord is what the copy wrote and no run has taken back, keyed by
// home-relative path. A file since deleted on the host stays in it.
type hostCopyRecord struct {
	// Config holds the content of each config and credential file, whose keys
	// are taken back one by one.
	Config map[string][]byte `json:"config"`
	// Content holds a digest of every other file, which is taken back only
	// while it is unchanged.
	Content map[string]string `json:"content"`
}

func contentDigest(content []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

// hostCopyLedger keeps the record in the store in step with the home.
type hostCopyLedger struct {
	store  mainConfigStore
	cf     *ConfigFiles
	ui     termio.Logger
	path   string
	stored []byte
	record hostCopyRecord
	// unfinished is set when a removal failed on a volume without a record,
	// which then stays without one so the next run tries again.
	unfinished bool
}

// openHostCopyLedger reads the record. It fails when a record exists that cannot
// be read, since replacing it would lose track of what was copied.
func openHostCopyLedger(store mainConfigStore, cf *ConfigFiles, ui termio.Logger) (*hostCopyLedger, error) {
	path := filepath.Join(VMHomeDir, hostCopyRecordPath)
	stored, readable := store.read(path)
	if !readable {
		return nil, fmt.Errorf("read the record of copied host files %s", path)
	}
	ledger := &hostCopyLedger{
		store: store, cf: cf, ui: ui, path: path, stored: stored,
		record:     hostCopyRecord{Config: map[string][]byte{}, Content: map[string]string{}},
		unfinished: false,
	}
	decoded := decodeHostCopyRecord(stored)
	if decoded == nil {
		// As for a home volume from before the record.
		ledger.stored = nil
		return ledger, nil
	}
	maps.Copy(ledger.record.Config, decoded.Config)
	maps.Copy(ledger.record.Content, decoded.Content)
	// The record is writable in the VM, so it must not name a path outside the home.
	maps.DeleteFunc(ledger.record.Config, func(relative string, _ []byte) bool { return !filepath.IsLocal(relative) })
	maps.DeleteFunc(ledger.record.Content, func(relative, _ string) bool { return !filepath.IsLocal(relative) })
	return ledger, nil
}

// decodeHostCopyRecord returns nil for an absent or damaged record.
func decodeHostCopyRecord(stored []byte) *hostCopyRecord {
	var record hostCopyRecord
	if err := json.Unmarshal(stored, &record); err != nil {
		return nil
	}
	return &record
}

// save stores the record when it changed.
func (l *hostCopyLedger) save() error {
	encoded, _ := json.Marshal(l.record) // maps of strings and bytes always encode
	if bytes.Equal(encoded, l.stored) {
		return nil
	}
	if err := l.store.write(l.path, encoded, baseFileMode); err != nil {
		return fmt.Errorf("record the copied host files: %w", err)
	}
	l.stored = encoded
	return nil
}

// begin runs before anything is copied. With the copy on it records what this
// run copies, so an interrupted run leaves no unrecorded file. With the copy off
// it takes the recorded files back, all but the main config, which
// reconcileMainConfig handles.
func (l *hostCopyLedger) begin() error {
	if l.cf.HostCopy.Enabled {
		l.recordCopy()
		return l.save()
	}
	if l.stored == nil {
		l.removeUnrecordedCopy()
		return nil
	}
	l.takeBackConfig()
	l.takeBackContent()
	return nil
}

func (l *hostCopyLedger) recordCopy() {
	for path, content := range l.cf.Provisioned {
		switch {
		case l.cf.isMounted(path):
			// What is written into a mount lands on the host, not in the home volume.
		case slices.Contains(l.cf.HostCopy.ConfigPaths, path):
			l.record.Config[homeRelative(path)] = content
		default:
			l.record.Content[homeRelative(path)] = contentDigest(content)
		}
	}
}

// removeUnrecordedCopy removes the files the copy would have written to a home
// volume without a record. The record stored afterwards keeps later runs from
// removing what the agent writes there.
func (l *hostCopyLedger) removeUnrecordedCopy() {
	for _, path := range l.cf.unrecordedHostConfig() {
		if err := l.store.remove(path); err != nil {
			l.unfinished = true
			warnRetriedTakeBack(l.ui, err)
			continue
		}
		l.ui.Verbosef("removed %s, which may be a copy of the host's config", path)
	}
}

func warnRetriedTakeBack(ui termio.Logger, err error) {
	ui.Warnf("could not take the host's config back: %v; the next run tries again", err)
}

// takeBackConfig removes every key the copy wrote from its config files and
// keeps the agent's own.
func (l *hostCopyLedger) takeBackConfig() {
	for _, relative := range slices.Sorted(maps.Keys(l.record.Config)) {
		path := filepath.Join(VMHomeDir, relative)
		if path == l.cf.MergedPath {
			continue
		}
		l.takeBack(path, func() { delete(l.record.Config, relative) }, func(live []byte) error {
			outcome, err := config.TakeBack(path, l.record.Config[relative], live, nil)
			if err != nil {
				warnUnreconcilableCopy(l.ui, path)
				return l.store.remove(path)
			}
			return applyReconciliation(l.store, path, outcome, l.cf.Modes[path])
		})
	}
}

// takeBackContent removes the other copied files the agent left unchanged.
func (l *hostCopyLedger) takeBackContent() {
	for _, relative := range slices.Sorted(maps.Keys(l.record.Content)) {
		path := filepath.Join(VMHomeDir, relative)
		l.takeBack(path, func() { delete(l.record.Content, relative) }, func(live []byte) error {
			if contentDigest(live) != l.record.Content[relative] {
				l.ui.Warnf("kept %s: it was copied from the host and changed in the sandbox since; "+
					"delete it there if you no longer want it", path)
				return nil
			}
			return l.store.remove(path)
		})
	}
}

// takeBack applies retract to a recorded file's content and then forgets the
// file. A file that a home: entry or the mirror supplies now, or that is gone, is
// only forgotten. One hidden by a mount, or that fails, stays recorded for the
// next run.
func (l *hostCopyLedger) takeBack(path string, forget func(), retract func(live []byte) error) {
	if l.cf.isMounted(path) {
		return
	}
	if isExplicitTarget(path, []map[string][]byte{l.cf.HomeFiles, l.cf.Mirror}) {
		forget()
		return
	}
	live, readable := l.store.read(path)
	if !readable {
		warnRetriedTakeBack(l.ui, fmt.Errorf("read %s", path))
		return
	}
	if live != nil {
		if err := retract(live); err != nil {
			warnRetriedTakeBack(l.ui, err)
			return
		}
	}
	forget()
}

// formerMainConfig returns what the copy wrote to the main config when it no
// longer supplies it: it was switched off, or snippets supply it now.
func (l *hostCopyLedger) formerMainConfig() []byte {
	if _, copied := l.cf.Provisioned[l.cf.MergedPath]; copied {
		return nil
	}
	return l.record.Config[homeRelative(l.cf.MergedPath)]
}

// finish stores the record after the main config was reconciled, without the
// main config when the copy no longer supplies it.
func (l *hostCopyLedger) finish(mainConfigReconciled bool) error {
	if l.formerMainConfig() != nil {
		if mainConfigReconciled {
			delete(l.record.Config, homeRelative(l.cf.MergedPath))
		} else {
			warnRetriedTakeBack(l.ui, fmt.Errorf("read %s", l.cf.MergedPath))
		}
	}
	if l.unfinished {
		return nil
	}
	return l.save()
}

func warnUnreconcilableCopy(ui termio.Logger, path string) {
	ui.Warnf("removed the content of %s: it was copied from the host and can no longer be read as config, "+
		"so the host's settings and credentials could not be told from the sandbox's own", path)
}

// unrecordedHostConfig returns the config and credential files to remove while
// the copy is off and nothing recorded what it wrote. The main config is
// reconciled instead, and a home: or mirror target belongs to that source.
func (cf *ConfigFiles) unrecordedHostConfig() []string {
	if cf.HostCopy == nil || cf.HostCopy.Enabled {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(cf.HostCopy.ConfigPaths), func(path string) bool {
		return path == cf.MergedPath || cf.isMounted(path) ||
			isExplicitTarget(path, []map[string][]byte{cf.HomeFiles, cf.Mirror})
	})
}

// isMounted reports whether path lies in a bind mount, where the files are the
// host's own.
func (cf *ConfigFiles) isMounted(path string) bool {
	return slices.ContainsFunc(cf.MountTargets, func(target string) bool { return isWithin(path, target) })
}

// homeRelative returns path relative to the VM home; every provisioned path is
// under it.
func homeRelative(path string) string {
	relative, _ := filepath.Rel(VMHomeDir, path)
	return relative
}
