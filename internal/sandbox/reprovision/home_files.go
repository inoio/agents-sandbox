package reprovision

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// writtenHomeFilesPath records the home files written since the VM started. It
// lives on the /tmp tmpfs, which every start empties, so a home file is written
// once per start and what the agent writes to it survives every attach.
const writtenHomeFilesPath = "/tmp/agents-sandbox-home-files.json"

// ForgetWrittenHomeFiles removes the record of this VM start, so the next
// Provision writes every home file.
func ForgetWrittenHomeFiles(ctx context.Context, sb msb.SandboxExecutor) error {
	store := &sandboxConfigStore{ctx: ctx, sb: sb, fs: sb.FS(), written: nil}
	if err := store.remove(writtenHomeFilesPath); err != nil {
		return fmt.Errorf("forget the written home files: %w", err)
	}
	return nil
}

// homeFileDigests maps each home file to a digest of its host content, mode and
// keep-login flag.
func homeFileDigests(cf *ConfigFiles) map[string]string {
	digests := make(map[string]string, len(cf.HomeFiles))
	for path, content := range cf.HomeFiles {
		header := fmt.Sprintf("%o %t\n", cf.Modes[path], cf.KeepLogin[path])
		digests[path] = fmt.Sprintf("%x", sha256.Sum256(append([]byte(header), content...)))
	}
	return digests
}

// readWrittenHomeFiles returns the record of this VM start, and false while
// there is none it can read.
func readWrittenHomeFiles(read func(string) ([]byte, bool)) (map[string]string, bool) {
	content, _ := read(writtenHomeFilesPath)
	var digests map[string]string
	// An absent or undecodable record leaves digests nil.
	_ = json.Unmarshal(content, &digests)
	return digests, digests != nil
}

// homeFilesChangedSince returns the home files whose host content, mode or
// keep-login flag is not what written records, plus the home files the host
// removed since whose removal provisioning did not apply, sorted. A removal
// provisioning applied — it deleted the path or another source now writes it —
// leaves the VM holding what the host wants (provisioningApplied).
func homeFilesChangedSince(cf *ConfigFiles, removed []string, written map[string]string) []string {
	digests := homeFileDigests(cf)
	var changed []string
	for path, digest := range digests {
		if written[path] != digest {
			changed = append(changed, path)
		}
	}
	for path := range written {
		if _, held := digests[path]; !held && !provisioningApplied(cf, removed, path) {
			changed = append(changed, path)
		}
	}
	slices.Sort(changed)
	return changed
}

// provisioningApplied reports whether this run's provisioning applied the
// host's removal of a home file: it deleted the path from the VM (removed), or
// another source now writes it (drop-in copy, mirror), so the VM no longer
// holds the content written recorded for it. A path merely marked for removal
// but left in the VM — a bind-mount skip or a failed removal — is not applied.
func provisioningApplied(cf *ConfigFiles, removed []string, path string) bool {
	if slices.Contains(removed, path) {
		return true
	}
	_, fromDropIn := cf.Provisioned[path]
	_, fromMirror := cf.Mirror[path]
	return fromDropIn || fromMirror
}

// unappliedHomeFilesNotice names, relative to the VM home, the changed home
// files a running VM does not get.
func unappliedHomeFilesNotice(changed []string) string {
	targets := make([]string, len(changed))
	for i, path := range changed {
		targets[i] = strings.TrimPrefix(path, VMHomeDir+string(filepath.Separator))
	}
	return "home files changed on the host since the VM started; they apply at its next start " +
		"(run 'agents-sandbox stop' first): " + strings.Join(targets, ", ")
}

// UnappliedHomeFiles returns the home files Provision found changed or removed
// on the host since the VM started, which the VM does not get before its next
// start.
func (cf *ConfigFiles) UnappliedHomeFiles() []string {
	if cf == nil {
		return nil
	}
	return cf.unappliedHomeFiles
}

// homeFilesForThisRun returns the home files to write and the record to store
// once they are written. While there is a record of this VM start it returns
// neither, and marks and names the files changed or removed on the host since
// that provisioning did not apply.
func homeFilesForThisRun(
	read func(string) ([]byte, bool), cf *ConfigFiles, removed []string, ui termio.Logger,
) (map[string][]byte, []byte) {
	if written, recorded := readWrittenHomeFiles(read); recorded {
		cf.unappliedHomeFiles = homeFilesChangedSince(cf, removed, written)
		if len(cf.unappliedHomeFiles) > 0 {
			ui.Infof("%s", unappliedHomeFilesNotice(cf.unappliedHomeFiles))
		}
		return nil, nil
	}
	record, _ := json.Marshal(homeFileDigests(cf)) // a map of strings always encodes
	return homeFilesToWrite(read, cf.HomeFiles, cf.KeepLogin), record
}
