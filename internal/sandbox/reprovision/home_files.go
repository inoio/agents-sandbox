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
// keep-login flag is not what written records, sorted.
func homeFilesChangedSince(cf *ConfigFiles, written map[string]string) []string {
	var changed []string
	for path, digest := range homeFileDigests(cf) {
		if written[path] != digest {
			changed = append(changed, path)
		}
	}
	slices.Sort(changed)
	return changed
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

// UnappliedHomeFiles returns the home files Provision found changed on the host
// since the VM started, which the VM does not get before its next start.
func (cf *ConfigFiles) UnappliedHomeFiles() []string {
	if cf == nil {
		return nil
	}
	return cf.unappliedHomeFiles
}

// homeFilesForThisRun returns the home files to write and the record to store
// once they are written. While there is a record of this VM start it returns
// neither, and marks and names the files changed on the host since.
func homeFilesForThisRun(
	read func(string) ([]byte, bool), cf *ConfigFiles, ui termio.Logger,
) (map[string][]byte, []byte) {
	if written, recorded := readWrittenHomeFiles(read); recorded {
		cf.unappliedHomeFiles = homeFilesChangedSince(cf, written)
		if len(cf.unappliedHomeFiles) > 0 {
			ui.Infof("%s", unappliedHomeFilesNotice(cf.unappliedHomeFiles))
		}
		return nil, nil
	}
	record, _ := json.Marshal(homeFileDigests(cf)) // a map of strings always encodes
	return homeFilesToWrite(read, cf.HomeFiles, cf.KeepLogin), record
}
