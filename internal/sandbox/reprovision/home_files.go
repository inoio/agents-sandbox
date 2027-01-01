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

// bootSetupDonePath marks that the current VM start's boot setup finished. It
// lives on the /tmp tmpfs next to writtenHomeFilesPath, so every VM start
// empties it and the next run owes the boot setup again.
const bootSetupDonePath = "/tmp/agents-sandbox-boot-setup-done"

// BootSetupDone reports whether the current VM start's boot setup finished. A
// missing marker reports false; a read error is returned so setup fails closed.
func BootSetupDone(ctx context.Context, sb msb.SandboxExecutor) (bool, error) {
	fs := sb.FS()
	exists, err := fs.Exists(ctx, bootSetupDonePath)
	if err != nil {
		return false, fmt.Errorf("read boot setup marker: %w", err)
	}
	if !exists {
		return false, nil
	}
	if _, err := fs.Read(ctx, bootSetupDonePath); err != nil {
		return false, fmt.Errorf("read boot setup marker: %w", err)
	}
	return true, nil
}

// MarkBootSetupDone writes the boot-setup marker after a boot-scoped run
// provisioned and its ready hooks ran.
func MarkBootSetupDone(ctx context.Context, sb msb.SandboxExecutor) error {
	if err := sb.FS().Write(ctx, bootSetupDonePath, []byte("done\n")); err != nil {
		return fmt.Errorf("write boot setup marker: %w", err)
	}
	return nil
}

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

// plannedHomeFiles is the home-file work a provisioning run plans: the files
// it writes and the record it stores once they are written. While the record
// of the VM start exists the run plans none — the start has written these
// files once — and carries the record's digests, which the changed-since
// comparison judges the host's changes with after the run's removals.
type plannedHomeFiles struct {
	toWrite map[string][]byte
	record  []byte
	written map[string]string
}

// planHomeFiles selects the home-file work of a run from read-only checks: the
// record of the VM start and, for a keep-login target, its current content. A
// record that cannot be read is one there is none of, and plans every home
// file. Provision runs this selection before the path resolution and
// validation, so only the writes the run makes are judged against the mounts,
// and an attach keeps what the VM since made of a file the start wrote — a
// symlink into a mount included.
func planHomeFiles(
	read func(string) ([]byte, bool), cf *ConfigFiles,
) plannedHomeFiles {
	written, recorded := readWrittenHomeFiles(read)
	if recorded {
		return plannedHomeFiles{toWrite: nil, record: nil, written: written}
	}
	record, _ := json.Marshal(homeFileDigests(cf)) // a map of strings always encodes
	return plannedHomeFiles{
		toWrite: homeFilesToWrite(read, cf.HomeFiles, cf.KeepLogin),
		record:  record,
		written: nil,
	}
}

// unapplied names, after a run's removals, the home files whose host content,
// mode or keep-login flag the running VM does not hold as the record written,
// and reports them, so a host change or removal reaches the user instead of
// staying silent. Without a record every home file gets written by this run,
// which is then what the VM holds.
func (p plannedHomeFiles) unapplied(cf *ConfigFiles, removed []string, ui termio.Logger) []string {
	if p.written == nil {
		return nil
	}
	unapplied := homeFilesChangedSince(cf, removed, p.written)
	if len(unapplied) > 0 {
		ui.Infof("%s", unappliedHomeFilesNotice(unapplied))
	}
	return unapplied
}
