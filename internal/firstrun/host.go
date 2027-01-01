package firstrun

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"io/fs"
	"path/filepath"
	"sort"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// HostFiles resolves the host config files the seed would read for a: it
// enumerates the agent's provision rules against hostHome, keeps every selected
// file the seed would copy, and returns the host-side path of each one, sorted,
// together with a stable hash of their home-relative paths and contents. An
// agent that declares no host setup (or no Provisioner capability), or a host
// whose selected files are all unseedable, yields no files and an empty hash, so
// the caller omits "learn from my host setup".
//
// The set matches SeedFromHost's own exclusions, so the offer names only files
// the seed would actually read: a value store (the dotenv, or a login credential
// store such as opencode's auth.json, so an OAuth refresh does not re-arm the
// decision), a file no config format's extension matches, and a name the agent's
// merge never reads are all left out. Each included file is read through
// readback.ReadCappedFile, so an over-cap file is skipped rather than loaded.
// A member of a reviewed transfer unit is kept even when the merge never reads
// it or it is over the cap, since the seed refuses the unit for it.
//
// The nested content trees (skills, commands, agents, prompts, extensions,
// themes, workflows) are not walked: a config-shaped file inside one (a codex
// skill bundling config.toml, a claude-code skill shipping settings.json) is not
// the agent's own config, and the seed, which writes under the config dir by
// base name, would let it overwrite the real one. Selecting only the single
// launcher-managed files keeps that collision out of the seed. A broad-glob rule
// (opencode's "**") is likewise narrowed to its dir's top level, where the
// launcher's config and credential files live.
//
// codex's hooks.json counts too while the seed reviews hooks apart from the
// config (transfer.SeparatesHooks). No provision rule names it: that would copy it
// unreviewed elsewhere.
//
// The hash covers the home-relative path, not the absolute host path, so it is
// stable across a moved home and is what a recorded decision compares against. A
// walk error yields no files and an empty hash: a host config the probe cannot
// read offers no seed rather than a partial one.
// hostFile is one host file the probe enumerates: its home-relative path, its
// host path, and the content the hash covers.
type hostFile struct {
	rel  string
	path string
	data []byte
}

func HostFiles(a agent.Agent, hostHome string, strictTransfer bool) ([]string, string) {
	return hostFilesWithPaths(a, hostHome, strictTransfer, configpaths.Get())
}

func hostFilesWithPaths(
	a agent.Agent, hostHome string, strictTransfer bool, paths configpaths.ConfigPaths,
) ([]string, string) {
	provisioner, ok := agent.AsProvisioner(a)
	if !ok {
		return nil, ""
	}
	agentName := a.Name()

	selected, ruleSelected := hostFilesForRules(agentName, hostHome, strictTransfer, provisioner)
	selected = append(selected, strictUnitMembers(agentName, hostHome, strictTransfer, ruleSelected)...)
	if agentName == claudeCodeName && strictTransfer {
		if file, ok := claudeMCPHostFile(hostHome, paths); ok {
			selected = append(selected, file)
		}
	}
	if content, ok := codexHooksFile(agentName, hostHome, strictTransfer); ok {
		selected = append(selected, hostFile{
			rel: codexHooksPath, path: filepath.Join(hostHome, codexHooksPath), data: content,
		})
	}
	if len(selected) == 0 {
		return nil, ""
	}

	// The relative paths are unique (each comes from a distinct host file), so a
	// non-strict comparator orders identically to this one.
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="rel paths are unique, so <= and < order identically"
	sort.Slice(selected, func(i, j int) bool { return selected[i].rel < selected[j].rel })
	files := make([]string, len(selected))
	digest := sha256.New()
	for i, file := range selected {
		files[i] = file.path
		writeHashField(digest, []byte(file.rel))
		writeHashField(digest, file.data)
	}
	return files, hex.EncodeToString(digest.Sum(nil))
}

// hostFilesForRules walks the agent's provision rules and returns the selected
// host files and the relative paths the rules selected.
func hostFilesForRules(
	agentName, hostHome string, strictTransfer bool, provisioner agent.Provisioner,
) ([]hostFile, map[string]bool) {
	var selected []hostFile
	ruleSelected := map[string]bool{}
	for _, rule := range agent.ProvisionRulesWithoutContentTrees(provisioner.ProvisionRules()) {
		if rule.Dir == "" {
			continue
		}
		for _, hostPath := range selectHostPaths(rule, hostHome) {
			rel := hostRelativePath(hostHome, hostPath)
			unitMember := transferUnitMember(agentName, rel, strictTransfer)
			if !unitMember && !seedableHostFile(agentName, hostHome, hostPath) {
				continue
			}
			content, ok := readback.ReadCappedFile(hostPath, readback.MaxHashedBytes)
			if !ok && !unitMember {
				continue
			}
			if !ok {
				// The seed refuses a unit with an unreadable member, so the
				// member stays; its content is unknown, so it hashes as a marker.
				content = []byte(unreadableMemberMarker)
			}
			ruleSelected[rel] = true
			selected = append(selected, hostFile{rel: rel, path: hostPath, data: content})
		}
	}
	return selected, ruleSelected
}

// claudeMCPHostFile is the host file the menu offer and source hash include
// when the host state file projects at least one MCP server: its data is the
// canonical projection, never the rest of the state file.
func claudeMCPHostFile(hostHome string, paths configpaths.ConfigPaths) (hostFile, bool) {
	statePath := claudeStateHostPath(hostHome, claudeConfigDirFromHost(nil))
	projection := readClaudeMCPProjection(statePath, paths.WorkspaceRoot())
	if projection.serverCount == 0 || projection.unreadable || projection.missing {
		return hostFile{}, false
	}
	return hostFile{rel: claudeStateFile, path: statePath, data: projection.content}, true
}

// selectHostPaths returns the host paths under hostHome the provision rule
// selects as managed single files, in lexical order and without reading file
// contents. It mirrors filewalk's rule walk (prune an unselected directory, skip
// an unselected file).
func selectHostPaths(rule agent.ProvisionRule, hostHome string) []string {
	srcRoot := filepath.Join(hostHome, rule.Dir)
	var paths []string
	_ = filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best-effort: skip entries the walk cannot read
		}
		// WalkDir hands back every path built from srcRoot, so the two share
		// absoluteness and Rel cannot fail.
		rel, _ := filepath.Rel(srcRoot, path)
		if rel == "." {
			return nil
		}
		if !agent.SelectManagedProvisionFile(rule, rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	return paths
}

// strictUnitMembers enumerates the transfer-unit members the agent's drop-in
// rules do not select, under the strict switch: the seed reviews them whole
// even where the raw copy keeps them on the host, so a host that holds only
// such a member still gets the offer. A member that does not exist is not one
// the host holds; an unreadable or over-cap one is a unit member still, so it
// is enumerated with the marker the seed refuses on.
func strictUnitMembers(agentName, hostHome string, strictTransfer bool, selected map[string]bool) []hostFile {
	if _, strict := strictTransferPolicy(agentName, strictTransfer); !strict {
		return nil
	}
	profile, _ := agent.Lookup(agentName)
	unit, _ := agent.ConfigUnitOf(profile)
	var members []hostFile
	for _, rel := range unit.HomePaths() {
		if selected[rel] {
			continue
		}
		hostPath := filepath.Join(hostHome, rel)
		if info, err := readback.StatInHome(hostHome, rel); err != nil || !info.Mode().IsRegular() {
			continue
		}
		content, ok := readback.ReadCappedFile(hostPath, readback.MaxHashedBytes)
		if !ok {
			content = []byte(unreadableMemberMarker)
		}
		members = append(members, hostFile{rel: rel, path: hostPath, data: content})
	}
	return members
}

// unreadableMemberMarker is the content an unreadable transfer-unit member
// hashes as. A NUL byte keeps it from equalling any config file's text.
const unreadableMemberMarker = "\x00unreadable transfer-unit member"

// strictTransferPolicy returns the reviewed transfer policy an agent seeds
// through, or false when the agent seeds through the heuristic: the switch is
// off or the agent has no policy.
func strictTransferPolicy(agentName string, strictTransfer bool) (transfer.TransferPolicy, bool) {
	if !strictTransfer {
		return nil, false
	}
	return transfer.PolicyFor(agentName)
}

// transferUnitMember reports whether a host file belongs to the transfer unit
// of an agent seeding through the strict transfer. The unit installs whole or
// not at all, so every member reaches the seed, including one over the read cap.
func transferUnitMember(agentName, relativePath string, strictTransfer bool) bool {
	policy, strict := strictTransferPolicy(agentName, strictTransfer)
	return strict && policy.UnitMember(relativePath)
}

// seedableHostFile reports whether the seed (SeedFromHost) would read hostPath:
// it is not a value store, its extension is a config format, and the agent's
// merge reads its snippet name. SeedFromHost performs each of these skips, so
// HostFiles must exclude the same files or the offer would name a no-op seed.
func seedableHostFile(agentName, hostHome, hostPath string) bool {
	if readback.SkipsInlineCredentials(hostPath) {
		return false
	}
	if _, known := configdecode.FormatFor(hostRelativePath(hostHome, hostPath)); !known {
		return false
	}
	return agent.MergesSnippetName(agentName, filepath.Base(hostPath))
}

// writeHashField feeds a length-prefixed field into h, so two different file
// sets cannot hash to the same digest by concatenation (e.g. paths ["ab", "c"]
// and ["a", "bc"]).
func writeHashField(h hash.Hash, field []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(field)))
	_, _ = h.Write(length[:])
	_, _ = h.Write(field)
}
