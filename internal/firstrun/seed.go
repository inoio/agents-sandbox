package firstrun

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// managedConfigMode is the mode of a seeded managed config file: it holds
// placeholders, not credentials, so it is ordinary configuration.
const managedConfigMode = 0o644

// SeedFromHost writes the host config into the per-slug user scope: each static
// credential value becomes a placeholder in the copied config and its value goes
// to env.secret.yaml; each login entry is dropped. It reads every value in
// memory only, threading it straight to the secret writer; the raw value never
// reaches the managed config. It returns the number of static secrets migrated.
//
// Reporting is split by kind. An expected skip is silent: a file that is not a
// config format (provision rules select broadly, so a README or a script in the
// tree is not a failure), a value store (the dotenv, or a login store), or a
// config file holding no credential and no secret-shaped value — the last is
// copied whole. A file that is credential-bearing but cannot be sanitized —
// unreadable or over the read-back cap, a known format that does not decode, a
// credential with no env-var name or no host, a value that survives
// substitution, or a non-reference string under a secret-shaped key the
// credential walk did not name — is left unseeded, never copied raw or truncated,
// and named in the returned error while the readable files are still seeded. A
// config file the agent's merge never reads — its name is not matched by the
// agent's snippet pattern, so a managed copy would take no effect — is likewise
// skipped and named.
//
// It then plans the agent's instruction files from the host again and copies
// them verbatim to the same relative path under the managed agent config dir,
// which the config-dir mirror carries into the VM (see seedInstructions). An
// instruction file with a secret-shaped line, a skill with a non-Markdown file,
// a symlink leaving the home, and the files past the seed cap are skipped and
// reported. A nil error therefore means every candidate was seeded or silently
// skipped.
func SeedFromHost(f Facts, paths configpaths.ConfigPaths, hostHome string) (SeedResult, error) {
	if f.Slug == "" {
		return SeedResult{}, errors.New("firstrun: seed needs a repo slug for the per-slug scope")
	}
	profile, ok := agent.Lookup(f.Agent)
	if !ok {
		return SeedResult{}, fmt.Errorf("firstrun: unknown agent %q", f.Agent)
	}
	dirNames, err := agent.ConfigDirNames(profile)
	if err != nil {
		return SeedResult{}, fmt.Errorf("firstrun: agent %s config dir names: %w", f.Agent, err)
	}
	scopeDir := paths.UserSlugConfigDir(f.Slug)
	targetDir := configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser,
		Dir:  scopeDir,
	}.AgentConfigDir(dirNames[0])
	release, err := acquireSeedLock(f.Slug, secretbinding.LockName)
	if err != nil {
		return SeedResult{}, fmt.Errorf("firstrun: %w", err)
	}
	defer release()

	candidates, unmergeable := seedCandidates(f, hostHome)
	run := seedRun{
		agentName: f.Agent,
		paths:     paths,
		slug:      f.Slug,
		scopeDir:  scopeDir,
		targetDir: targetDir,
		// The conflicts are computed from the prepared files below.
		conflicted: nil,
	}
	var unseedable []string
	var prepared []preparedFile
	for _, candidate := range candidates {
		file, err := run.prepareHostFile(candidate)
		if err != nil {
			unseedable = append(unseedable, candidate.hostPath)
			continue
		}
		prepared = append(prepared, file)
	}
	run.conflicted = conflictedSeedEnvVars(prepared)
	admitted, unbound := run.admit(prepared)
	outcome, failed := run.installAdmitted(admitted)
	unseedable = append(unseedable, failed...)
	instructions := seedInstructions(profile, hostHome, targetDir)
	//exhaustruct:ignore // the rest stays empty on this path or comes from addInstall/addInstructions
	skips := seedSkips{
		unseedable:              append(unseedable, instructions.unseedable...),
		unbound:                 unbound,
		unmergeable:             unmergeable,
		secretShapedInstruction: instructions.secretShaped,
		scriptedSkills:          instructions.scriptedSkills,
		escapingLinks:           instructions.escapingLinks,
		overCapInstructions:     instructions.overCap,
	}
	skips.addInstall(outcome)
	result := SeedResult{Secrets: outcome.migrated, InstructionFiles: instructions.copied, InstructionDir: targetDir}
	return result, skips.err()
}

// acquireSeedLock takes the per-slug lock the learn applier takes too, so the
// seed decides and writes its bindings while no cooperating launcher changes
// them. It is a seam so a test can observe or fail it.
var acquireSeedLock = state.AcquireSlugLock

// seedCandidate is one host config file the seed tries to copy: its host path
// and its home-relative path the classifier reads.
type seedCandidate struct {
	hostPath string
	path     string
}

// seedCandidates returns the host config files the seed tries to copy, and the
// config files it skips because the agent's merge never reads their name.
func seedCandidates(f Facts, hostHome string) ([]seedCandidate, []string) {
	var candidates []seedCandidate
	var unmergeable []string
	for _, hostPath := range f.HostFiles {
		if readback.SkipsInlineCredentials(hostPath) {
			// The dotenv and the login stores are value stores: they are never
			// copied, so their raw values cannot reach the managed scope.
			continue
		}
		path := hostRelativePath(hostHome, hostPath)
		if _, known := configdecode.FormatFor(path); !known {
			// Not a config format: an expected skip, not a failure.
			continue
		}
		if !agent.MergesSnippetName(f.Agent, filepath.Base(hostPath)) {
			// The agent's merge never reads this snippet name, so a managed copy
			// of it would take no effect; skip and report it.
			unmergeable = append(unmergeable, hostPath)
			continue
		}
		candidates = append(candidates, seedCandidate{hostPath: hostPath, path: path})
	}
	return candidates, unmergeable
}

// conflictedSeedEnvVars returns the env-var names two prepared files'
// credentials claim with a different value or host scope. Such a name is not a
// credential identity: whichever file the seed wrote first would win, so every
// file claiming it is left unseeded instead, whatever the file order.
func conflictedSeedEnvVars(prepared []preparedFile) map[string]bool {
	claims := map[string][]envsecret.SecretSpec{}
	for _, file := range prepared {
		for _, credential := range file.credentials {
			claims[credential.EnvVar] = append(claims[credential.EnvVar], seedSecretSpec(credential))
		}
	}
	conflicted := map[string]bool{}
	for envVar, specs := range claims {
		conflicted[envVar] = slices.ContainsFunc(specs, func(spec envsecret.SecretSpec) bool {
			return !envsecret.SpecsCompatible(spec, specs[0])
		})
	}
	return conflicted
}

// seedRun is what seeding one host file needs from the whole seed: where it
// writes, and the bindings the other candidates and the user's state impose.
type seedRun struct {
	agentName  string
	paths      configpaths.ConfigPaths
	slug       string
	scopeDir   string
	targetDir  string
	conflicted map[string]bool
}

// SeedResult is what SeedFromHost wrote: the number of static secrets it
// migrated to env.secret.yaml, and the number of instruction files it copied
// into InstructionDir, the per-slug managed agent config dir.
type SeedResult struct {
	Secrets          int
	InstructionFiles int
	InstructionDir   string
}

// seedSkips are the host files the seed left uncopied, by reason.
type seedSkips struct {
	// changedSecretFile is the secret file a failed install left as it is,
	// because someone else changed it.
	changedSecretFile string
	// secretWriteConflict is true when changedSecretFile was left because a
	// secret write conflicted with a competing edit.
	secretWriteConflict bool
	// removedSecretFile is the secret file that was removed during a failed
	// install and left removed.
	removedSecretFile string
	// writtenSecrets names the secrets the failed install wrote and did not
	// undo.
	writtenSecrets          []string
	unseedable              []string
	unbound                 []string
	unmergeable             []string
	secretShapedInstruction []string
	scriptedSkills          []string
	escapingLinks           []string
	overCapInstructions     int
}

// addInstall records what an install left behind.
func (s *seedSkips) addInstall(outcome installOutcome) {
	s.changedSecretFile = outcome.changedSecretFile
	s.secretWriteConflict = outcome.secretWriteConflict
	s.removedSecretFile = outcome.removedSecretFile
	s.writtenSecrets = outcome.writtenSecrets
}

// err names what the seed left uncopied: the host files it could not sanitize,
// read, or write, the config files the agent's merge would never read, the
// instruction files that look like they hold a secret, the skills with
// non-Markdown files, the symlinks leaving the home, and the number of
// instruction files past the seed cap. It is the one reporting point, so the
// caller's warning covers every reason; nil when nothing was skipped.
func (s seedSkips) err() error {
	var clauses []string
	addList := func(format string, paths []string) {
		if len(paths) > 0 {
			clauses = append(clauses, fmt.Sprintf(format, len(paths), truncatedList(paths)))
		}
	}
	declared := fmt.Sprintf("the install wrote %s there, and each of these it still holds stays declared and is "+
		"bound to sessions, including this run, until you delete its entry", strings.Join(s.writtenSecrets, ", "))
	if s.changedSecretFile != "" {
		reason := "because it changed during a failed install"
		if s.secretWriteConflict {
			reason += ": a secret write conflicted with another writer's edit"
		}
		clause := fmt.Sprintf("left %s as it is, %s", s.changedSecretFile, reason)
		if len(s.writtenSecrets) > 0 {
			clause += fmt.Sprintf(". Note that %s, so reconcile it before you retry", declared)
		} else {
			clause += "; reconcile it before you retry"
		}
		clauses = append(clauses, clause)
	}
	if s.removedSecretFile != "" {
		clauses = append(clauses, fmt.Sprintf("%s was removed during a failed install and was not restored, so "+
			"restore any declarations you still need before you retry", s.removedSecretFile))
	}
	addList("skipped %d host file(s) that could not be seeded: %s", s.unseedable)
	addList("skipped %d host config file(s) whose secret could not be bound: %s", s.unbound)
	addList("skipped %d host config file(s) the agent merges no snippet for: %s", s.unmergeable)
	addList("skipped %d instruction file(s) that look like they hold a secret: %s", s.secretShapedInstruction)
	addList("skipped %d skill(s) with non-Markdown files; use the drop-in or copy them yourself: %s",
		s.scriptedSkills)
	addList("skipped %d symlink(s) that resolve outside your home: %s", s.escapingLinks)
	if s.overCapInstructions > 0 {
		clauses = append(clauses, fmt.Sprintf(
			"skipped %d instruction file(s) over the seed cap of %d files and %d bytes",
			s.overCapInstructions,
			maxSeedInstructionFiles,
			maxSeedInstructionBytes,
		))
	}
	if len(clauses) == 0 {
		return nil
	}
	return fmt.Errorf("firstrun: %s", strings.Join(clauses, "; "))
}

// maxListedSkips is how many paths one skip clause names before it only counts
// the rest, so a large refused tree does not flood the warning.
const maxListedSkips = 10

// truncatedList joins paths, naming at most maxListedSkips and counting the
// rest ("and N more").
func truncatedList(paths []string) string {
	if len(paths) <= maxListedSkips {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s, and %d more",
		strings.Join(paths[:maxListedSkips], ", "), len(paths)-maxListedSkips)
}

// preparedFile is a host config file the seed can sanitize: its credentials,
// held in memory only, and the placeholdered content of its managed copy.
type preparedFile struct {
	seedCandidate

	credentials   []readback.Credential
	placeholdered string
}

// admittedFile is a prepared file whose bindings all hold, with the secrets the
// seed writes for it (a reused declaration is not rewritten).
type admittedFile struct {
	preparedFile

	newBindings []readback.Credential
}

// prepareHostFile reads one host config file under the read-back cap,
// classifies it, and substitutes every classified value, refusing — with an
// error — a file it cannot sanitize, so a raw value never reaches the managed
// scope. It writes nothing.
func (run seedRun) prepareHostFile(candidate seedCandidate) (preparedFile, error) {
	content, ok := readback.ReadCappedFile(candidate.hostPath, readback.MaxHashedBytes)
	if !ok {
		return preparedFile{}, fmt.Errorf("unreadable or over the %d-byte cap", readback.MaxHashedBytes)
	}
	// gomutants:disable-next-line BRANCH_IF reason="a known-format decode failure is refused identically downstream: SanitizeConfig retains the value and leaves the file unseeded either way"
	if _, _, err := readback.ClassifyConfigContent(candidate.path, content, run.agentName); err != nil {
		return preparedFile{}, err
	}
	// The classification carries no value, so re-read the credentials to
	// substitute them in memory.
	credentials := readback.InlineCredentialsIn(candidate.path, content)
	placeholdered, ok := placeholderStaticValues(
		candidate.path, content, credentials, nativeEnvIndirectionKey(run.agentName))
	if !ok {
		return preparedFile{}, errors.New("a credential could not be replaced by a placeholder")
	}
	return preparedFile{seedCandidate: candidate, credentials: credentials, placeholdered: placeholdered}, nil
}

// admit decides every prepared file's bindings before the seed writes
// anything, and returns the files it may install and the refused ones with
// their reason.
func (run seedRun) admit(prepared []preparedFile) ([]admittedFile, []string) {
	var admitted []admittedFile
	var refused []string
	for _, file := range prepared {
		newBindings, err := run.bindings(file.credentials)
		if err != nil {
			refused = append(refused, file.hostPath+" ("+err.Error()+")")
			continue
		}
		admitted = append(admitted, admittedFile{preparedFile: file, newBindings: newBindings})
	}
	return admitted, refused
}

// managedCopy is the path of candidate's managed copy.
func (run seedRun) managedCopy(candidate seedCandidate) string {
	return filepath.Join(run.targetDir, filepath.Base(candidate.hostPath))
}

// installOutcome is what installing the admitted files did: the secrets it
// migrated and what a failure left behind.
type installOutcome struct {
	migrated int
	// changedSecretFile is the secret file a failed install left as it is,
	// because someone else changed it.
	changedSecretFile string
	// secretWriteConflict is true when changedSecretFile was left because a
	// secret write conflicted with another writer's edit.
	secretWriteConflict bool
	// removedSecretFile is the secret file someone else removed, which a
	// rollback did not restore.
	removedSecretFile string
	// writtenSecrets names the secrets the install wrote and did not undo.
	writtenSecrets []string
}

// secretFile is the per-slug env.secret.yaml the seed writes.
func (run seedRun) secretFile() string {
	return filepath.Join(run.scopeDir, configpaths.EnvSecretFileName+".yaml")
}

// installAdmitted installs each admitted file and returns what the installs
// left and the host files they could not install. A secret-file conflict stops
// the installs and leaves the competing edit untouched, reporting the remaining
// host files as unseedable too.
func (run seedRun) installAdmitted(admitted []admittedFile) (installOutcome, []string) {
	var outcome installOutcome
	var failed []string
	for index, file := range admitted {
		installed, err := run.installHostFile(file)
		outcome.migrated += installed.migrated
		outcome.writtenSecrets = append(outcome.writtenSecrets, installed.writtenSecrets...)
		if installed.changedSecretFile != "" {
			outcome.changedSecretFile = installed.changedSecretFile
			outcome.secretWriteConflict = installed.secretWriteConflict
		}
		if err == nil {
			continue
		}
		failed = append(failed, file.hostPath)
		if errors.Is(err, envsecret.ErrSecretFileChanged) {
			for _, remaining := range admitted[index+1:] {
				failed = append(failed, remaining.hostPath)
			}
			break
		}
	}
	return outcome, failed
}

// installHostFile writes an admitted file's new secrets, then its managed copy,
// and returns what the install left. A secret left by a failed copy write
// activates nothing: admit found no reference to its name. On a conflict no
// managed copy is written and the competing edit stays as it is.
func (run seedRun) installHostFile(file admittedFile) (installOutcome, error) {
	var outcome installOutcome
	written, err := writeSeedSecrets(run.scopeDir, file.newBindings)
	outcome.writtenSecrets = written
	if err != nil {
		if errors.Is(err, envsecret.ErrSecretFileChanged) {
			outcome.changedSecretFile = run.secretFile()
			outcome.secretWriteConflict = true
		}
		return outcome, err
	}
	if err := atomicwrite.WriteFileMode(
		run.managedCopy(file.seedCandidate), []byte(file.placeholdered), managedConfigMode,
	); err != nil {
		return outcome, fmt.Errorf("write managed config %s: %w", file.path, err)
	}
	outcome.migrated = len(file.credentials)
	return outcome, nil
}

// nativeEnvIndirectionKey returns the config key the agent's harness reads an
// environment variable's name from, for a harness that does not expand ${VAR} in
// its config (kimi's api_key_env, codex's env_key), or "" for one that passes a
// config value through verbatim. The seed writes the same reference form the
// after-run write-back does.
func nativeEnvIndirectionKey(agentName string) string {
	// An unknown agent looks up as nil, which declares no indirection either.
	profile, _ := agent.Lookup(agentName)
	describer, ok := agent.AsEnvIndirectionDescriber(profile)
	if !ok {
		return ""
	}
	return describer.EnvIndirectionKey()
}

// hostRelativePath returns hostPath's path relative to hostHome, or its base
// name when it is not under hostHome. The classifier reads a home-relative path
// so a login store is recognized by its trailing elements.
func hostRelativePath(hostHome, hostPath string) string {
	rel, err := filepath.Rel(hostHome, hostPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Base(hostPath)
	}
	return filepath.ToSlash(rel)
}

// bindings returns the credentials whose secret the seed writes: a credential
// another host file claims differently, one a user scope declares differently,
// or one whose new secret would activate an older agent config's reference
// refuses the file; one a user scope already declares as the same binding is
// reused, not rewritten. Its errors name a binding and a path, never a value.
func (run seedRun) bindings(credentials []readback.Credential) ([]readback.Credential, error) {
	var newBindings []readback.Credential
	for _, credential := range credentials {
		if run.conflicted[credential.EnvVar] {
			return nil, fmt.Errorf("%s is claimed with a different value or host scope by another host config",
				credential.EnvVar)
		}
		decision, err := secretbinding.Decide(secretbinding.Request{
			Paths:            run.paths,
			Slug:             run.slug,
			EnvVar:           credential.EnvVar,
			Spec:             seedSecretSpec(credential),
			MovedHomeTargets: nil,
		})
		if err != nil {
			return nil, err
		}
		switch decision.Outcome {
		case secretbinding.Conflict:
			return nil, errors.New(decision.Reason)
		case secretbinding.Write:
			newBindings = append(newBindings, credential)
		case secretbinding.Reuse:
		}
	}
	return newBindings, nil
}

// seedSecretSpec is the declaration the seed writes for credential.
func seedSecretSpec(credential readback.Credential) envsecret.SecretSpec {
	return envsecret.SecretSpec{
		Value:       credential.Value,
		Hosts:       credential.Hosts,
		Placeholder: envsecret.PlaceholderFor(credential.EnvVar),
	}
}

// writeTransferSecret writes one new seed secret to the per-slug secret file.
// It is a seam so a test can fail it or make a competing edit land after the
// file was admitted.
var writeTransferSecret = writeSeedSecret

// writeSeedSecrets writes each static credential to the per-slug secret file,
// returning the names it installed before any failure.
func writeSeedSecrets(dir string, credentials []readback.Credential) ([]string, error) {
	var written []string
	for _, credential := range credentials {
		_, err := writeTransferSecret(dir, credential)
		if err == nil || errors.Is(err, atomicwrite.ErrInstalled) {
			written = append(written, credential.EnvVar)
		}
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// writeSeedSecret writes a static credential to the per-slug secret file
// through the shared secret writer, so the value lands exactly where the VM
// build reads it. The value is never logged; only env.secret.yaml holds it.
func writeSeedSecret(dir string, credential readback.Credential) (envsecret.SecretEdit, error) {
	edit, err := envsecret.EditSecretSpec(dir, credential.EnvVar, seedSecretSpec(credential))
	if err != nil {
		err = fmt.Errorf("firstrun: write secret %s: %w", credential.EnvVar, err)
	}
	return edit, err
}

// placeholderStaticValues replaces every static credential value in content with
// its ${ENVVAR} placeholder through the shared readback sanitizer, with the
// host-seed guard on: a non-reference string under a secret-shaped key the walk
// did not name (e.g. an MCP Authorization header, or an options.accessToken)
// refuses the file rather than let a raw value through. ok is false when a
// credential cannot be migrated — it has no value, or no host to scope it; an
// absent env-var name is refused identically by the sanitizer downstream — or
// when the sanitizer refuses the content, so the caller leaves the file unseeded
// rather than copy a raw value or an orphan placeholder.
func placeholderStaticValues(
	path string,
	content []byte,
	credentials []readback.Credential,
	indirectionKey string,
) (string, bool) {
	for _, credential := range credentials {
		if credential.Value == "" || len(credential.Hosts) == 0 {
			return "", false
		}
	}
	return readback.SanitizeConfig(content, readback.SanitizeParams{
		Path:                       path,
		Credentials:                credentials,
		AllCredentials:             credentials,
		AllowedEnvVars:             nil,
		IndirectionKey:             indirectionKey,
		RefuseUndeclaredSecretKeys: true,
	})
}
