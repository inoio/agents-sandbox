package firstrun

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// managedConfigMode is the mode of a seeded managed config file: it holds
// placeholders, not credentials, so it is ordinary configuration.
const managedConfigMode = 0o644

// The merged unit's names: config.json is parsed and inspected but never
// seeded; opencode.json and opencode.jsonc are the seed set.
const (
	inspectUnitFileName = "config.json"
	seedUnitJSONName    = "opencode.json"
	seedUnitJSONCName   = "opencode.jsonc"
)

// DeclareOffer is the point-of-refusal offer to authorize paths the reviewed
// policy left unreviewed. Paths are display-only: the declarable refusals'
// rendered locations, e.g. ["mcp", "<key 1>"]. Use Pattern for the pattern to
// append.
type DeclareOffer struct {
	Agent    string
	HostPath string
	Paths    [][]string
	// decoded holds the decoded key paths, parallel to Paths. Paths can hold a
	// "<key N>" that cannot match the document, so the appended pattern must
	// come from here.
	decoded [][]string
}

// Pattern returns the dot-joined key pattern the Paths entry at index would
// append. ok is false for an out-of-range index, for an entry whose
// normalization is not the identity for every decoded segment, and for one the
// pattern compiler cannot spell. Each decoded segment must be non-empty, not
// "*" or "**", and NormalizeKeyPath(segment) must return exactly that same
// one-segment slice — no splitting on ".", "_", or "-", no camel-case split, no
// case change. The user tier matches the normalized key path, so "srv.example"
// and "srv-example" share one normalized pattern; an offer built from a lossy
// normalization would authorize a raw spelling the user never named, and it
// cannot know the user meant both. A wildcard segment would do the same to a
// sibling, and a segment holding "@" or "/" cannot be written as a pattern at
// all. The caller must not append such an entry.
func (o DeclareOffer) Pattern(index int) (string, bool) {
	if index < 0 || index >= len(o.decoded) {
		return "", false
	}
	segments := o.decoded[index]
	if len(segments) == 0 {
		return "", false
	}
	for _, segment := range segments {
		if segment == "" || segment == "*" || segment == "**" {
			return "", false
		}
		normalized := keypattern.NormalizeKeyPath(segment)
		if len(normalized) != 1 || normalized[0] != segment {
			return "", false
		}
	}
	pattern := strings.Join(segments, ".")
	if _, err := keypattern.Compile(pattern); err != nil {
		return "", false
	}
	return pattern, true
}

// SeedOptions carries the user-authorized path tier the seed walks with and the
// point-of-refusal offer.
type SeedOptions struct {
	Patterns []keypattern.Pattern
	// Declare runs the point-of-refusal offer. nil means non-interactive: it
	// writes no pattern and does not re-walk. On acceptance, append
	// offer.Pattern(i) for each accepted entry, not offer.Paths, so the
	// re-walk matches the decoded paths.
	Declare func(DeclareOffer) (raw []string, accepted bool)
}

// SeedFromHost writes the host config into the per-slug user scope through the
// strict transfer: the host's merged config is one unit, every member is walked,
// each classified credential becomes a placeholder in the copied file, its value
// goes to env.secret.yaml, and a unit with one refused member installs nothing.
// It reads every value in memory only, threading it straight to the secret
// writer; the raw value never reaches the managed config.
//
// The probe set is the merger's ConfigFileNames(); the unit is its intersection
// with config.json, opencode.json, and opencode.jsonc; the seed set is the unit
// minus config.json. config.json is parsed and inspected but never seeded, a
// fixed group refuses the whole unit, and a benign one is reported through
// InspectedOnly. A probe-set sibling outside the unit is reported
// unsupported-file and does not refuse the unit.
//
// An expected skip is silent: a value store (the dotenv, or a login store), a
// file no config format matches, and a config file the merger's probe set does
// not contain. A refused unit, an unreadable or over-cap file, and an
// unsupported-file sibling are named in the returned error while the rest of the
// run continues. A harness with no reviewed policy runs the same walk tier-only:
// only a path the user declared transfers, and the returned error reports once
// that automatic config transfer is unavailable. Without a declared path an
// unsupported path, file, or format is not repeated per file, because the
// missing policy is the only reason; with one, the refusal reports the location
// the declaration did not admit (or names the unsupported file or format, which
// carries no location), and a shape-rule refusal is always reported.
//
// It then plans the agent's instruction files from the host again and copies
// them verbatim to the same relative path under the managed agent config dir,
// which the config-dir mirror carries into the VM (see seedInstructions). An
// instruction file with a secret-shaped line, a skill with a non-Markdown file,
// a symlink leaving the home, and the files past the seed cap are skipped and
// reported. A nil error therefore means every candidate was seeded, inspected,
// or silently skipped.
func SeedFromHost(
	f Facts, paths configpaths.ConfigPaths, hostHome string, opts SeedOptions,
) (SeedResult, error) {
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

	policy, hasPolicy := readback.PolicyFor(f.Agent)
	candidates := classifyHostFiles(f, profile, hostHome, hasPolicy)
	declaredEnvVars, err := declaredSeedEnvVars(paths, f.Slug)
	if err != nil {
		return SeedResult{}, fmt.Errorf("firstrun: read the declared secret scopes: %w", err)
	}
	run := seedRun{
		agentName:       f.Agent,
		policy:          policy,
		paths:           paths,
		slug:            f.Slug,
		scopeDir:        scopeDir,
		targetDir:       targetDir,
		patterns:        opts.Patterns,
		declare:         opts.Declare,
		declaredEnvVars: declaredEnvVars,
		allCredentials:  hostCredentialSet(candidates.unit()),
		declined:        nil,
		conflicted:      nil,
	}

	var unseedable []string
	prepared, inspectedOnly, refusals, diagnostics, refusedUnit := run.applyUnit(candidates, opts.Declare, &unseedable)
	migrated := 0
	var unbound []string
	if !refusedUnit {
		admitted, admissionRefusals := run.admit(prepared)
		unbound = append(unbound, admissionRefusals...)
		migrated = run.installAdmitted(admitted, &unseedable, &diagnostics)
	}

	instructions := seedInstructions(profile, hostHome, targetDir)
	skips := seedSkips{ //nolint:exhaustruct_v5 // the harness report is set after the walk
		refused:                 refusals,
		unseedable:              append(unseedable, instructions.unseedable...),
		unsupported:             candidates.unsupported,
		unbound:                 unbound,
		unmergeable:             candidates.unmergeable,
		secretShapedInstruction: instructions.secretShaped,
		scriptedSkills:          instructions.scriptedSkills,
		escapingLinks:           instructions.escapingLinks,
		overCapInstructions:     instructions.overCap,
	}
	if !hasPolicy && len(candidates.unit()) > 0 {
		// The report needs a candidate the walk saw; an instruction-only host
		// has nothing whose transfer could be unavailable.
		skips.transferUnsupported = readback.RenderHarnessUnsupported(f.Agent)
	}
	result := SeedResult{
		Secrets:          migrated,
		InstructionFiles: instructions.copied,
		InstructionDir:   targetDir,
		InspectedOnly:    inspectedOnly,
		Diagnostics:      diagnostics,
	}
	return result, skips.err()
}

// applyUnit prepares every unit member, runs the point-of-refusal offer when one
// is declarable, and returns the final refusals, the inspect-only members, the
// offer diagnostics, and whether the unit is refused.
func (run *seedRun) applyUnit(
	candidates seedCandidateSet,
	declare func(DeclareOffer) ([]string, bool),
	unseedable *[]string,
) ([]preparedFile, []string, []string, []string, bool) {
	prepared, readFailed := run.prepareUnit(candidates, unseedable)
	run.conflicted = conflictedSeedEnvVars(prepared)
	inspectedOnly := run.inspectedOnly(candidates, prepared)
	var diagnostics []string

	// The unit's refusal state is known before the offer runs: a read failure,
	// a cross-file spelling conflict, an inspect-only member's blocking refusal,
	// or a seed member with a non-declarable refusal all suppress it. Only the
	// members whose every refusal is an unsupported path and whose admission
	// would hold are offered, one at a time, and each acceptance re-walks that
	// member. The declarable set is recomputed after every acceptance, so a
	// member an appended pattern already covers is not offered again and each
	// re-walk sees the patterns appended so far.
	if declare != nil {
		diagnostics = append(diagnostics, run.runDeclareOffers(candidates, prepared, readFailed)...)
	}

	refusals := run.unitRefusals(candidates, prepared)
	refusedUnit := readFailed || run.unitHoldsRefusal(candidates, prepared)
	return prepared, inspectedOnly, refusals, diagnostics, refusedUnit
}

// unitHoldsRefusal reports whether the unit refuses, independently of which
// refusals are reported: an unsupported-path refusal a no-policy harness's
// report already covers still leaves the member uninstalled.
func (run seedRun) unitHoldsRefusal(candidates seedCandidateSet, prepared []preparedFile) bool {
	if run.splitSpellingRefusal(candidates, prepared) != nil {
		return true
	}
	for _, file := range prepared {
		blocking := file.result.Refusals
		if file.isInspectMember() {
			blocking = blockingRefusals(blocking)
		}
		if len(blocking) > 0 {
			return true
		}
	}
	return false
}

// runDeclareOffers runs the point-of-refusal offer until no member is
// declarable, recomputing the set after every acceptance so a member an earlier
// pattern already covers is not offered again and each re-walk sees the
// patterns appended so far. It returns the offer diagnostics.
func (run *seedRun) runDeclareOffers(
	candidates seedCandidateSet, prepared []preparedFile, readFailed bool,
) []string {
	var diagnostics []string
	for {
		offerIndex, found := run.nextDeclarable(candidates, prepared, readFailed)
		if !found {
			return diagnostics
		}
		offer := run.buildDeclareOffer(prepared[offerIndex])
		rewalked, offerDiagnostics := run.applyDeclareOffer(offer, prepared[offerIndex])
		prepared[offerIndex] = rewalked
		diagnostics = append(diagnostics, offerDiagnostics...)
	}
}

// installAdmitted writes every admitted member and returns the migrated secret
// count, recording a write failure and each approved location.
func (run seedRun) installAdmitted(
	admitted []admittedFile, unseedable *[]string, diagnostics *[]string,
) int {
	migrated := 0
	for _, file := range admitted {
		seeded, err := run.installHostFile(file)
		if err != nil {
			*unseedable = append(*unseedable, file.hostPath)
			continue
		}
		migrated += seeded
		if approved := readback.RenderApproved(file.path, file.result.Approved); approved != "" {
			*diagnostics = append(*diagnostics, approved)
		}
	}
	return migrated
}

// declaredSeedEnvVars reads the secret declarations a reference may name from
// the generic-user and per-slug-user scopes. The project layer is not an
// authority for a reference declaration, matching the user-authorized path tier.
func declaredSeedEnvVars(paths configpaths.ConfigPaths, slug string) (map[string][]string, error) {
	return envsecret.DeclaredEnvVars([]configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: paths.UserConfigDir()},
		{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir(slug)},
	})
}

// acquireSeedLock takes the per-slug lock the learn applier takes too, so the
// seed decides and writes its bindings while no cooperating launcher changes
// them. It is a seam so a test can observe or fail it.
var acquireSeedLock = state.AcquireSlugLock

// seedCandidate is one host config file the seed tries to copy: its host path
// and its home-relative path the transfer reads.
type seedCandidate struct {
	hostPath string
	path     string
}

// seedCandidateSet classifies the host config files the seed found.
type seedCandidateSet struct {
	// seed are the seed-set members: opencode.json and opencode.jsonc.
	seed []seedCandidate
	// inspect are the inspect-only members: config.json.
	inspect []seedCandidate
	// unsupported are probe-set files outside the unit (json5/yaml/yml).
	unsupported []string
	// unmergeable are known-format config files the merger's probe set does not
	// contain, so a managed copy would take no effect.
	unmergeable []string
}

// unit returns every merged-unit member, seed set and inspect-only alike.
func (c seedCandidateSet) unit() []seedCandidate {
	return append(append([]seedCandidate(nil), c.seed...), c.inspect...)
}

// classifyHostFiles splits the host files into the merged unit, its inspect-only
// member, probe-set siblings outside the unit, and files the merger never reads.
// A harness with no reviewed policy has no unit to transfer, so every file its
// merger reads is a tier-only candidate: the walk authorizes it only where the
// user declared a path, and the run reports the harness separately.
func classifyHostFiles(
	f Facts, profile agent.Agent, hostHome string, hasPolicy bool,
) seedCandidateSet {
	merger, hasMerger := agent.AsConfigMerger(profile)
	var classified seedCandidateSet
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
		base := filepath.Base(hostPath)
		if hasMerger && !slices.Contains(merger.ConfigFileNames(), base) {
			classified.unmergeable = append(classified.unmergeable, hostPath)
			continue
		}
		candidate := seedCandidate{hostPath: hostPath, path: path}
		if !hasPolicy {
			classified.seed = append(classified.seed, candidate)
			continue
		}
		switch base {
		case inspectUnitFileName:
			classified.inspect = append(classified.inspect, candidate)
		case seedUnitJSONName, seedUnitJSONCName:
			classified.seed = append(classified.seed, candidate)
		default:
			classified.unsupported = append(classified.unsupported, hostPath)
		}
	}
	return classified
}

// prepareUnit reads and walks every unit member once. A member the seed cannot
// read is left unseedable and refuses the whole unit, because its content cannot
// be shown to be transferable.
func (run seedRun) prepareUnit(
	candidates seedCandidateSet, unseedable *[]string,
) ([]preparedFile, bool) {
	var prepared []preparedFile
	refused := false
	prepare := func(candidate seedCandidate, inspect bool) {
		file, err := run.prepareHostFile(candidate, inspect, run.patterns)
		if err != nil {
			*unseedable = append(*unseedable, candidate.hostPath)
			refused = true
			return
		}
		prepared = append(prepared, file)
	}
	for _, candidate := range candidates.seed {
		prepare(candidate, false)
	}
	for _, candidate := range candidates.inspect {
		prepare(candidate, true)
	}
	return prepared, refused
}

// prepareHostFile reads one host config file under the read-back cap and walks
// it through the strict transfer. It writes nothing.
func (run seedRun) prepareHostFile(
	candidate seedCandidate, inspect bool, patterns []keypattern.Pattern,
) (preparedFile, error) {
	content, ok := readback.ReadCappedFile(candidate.hostPath, readback.MaxHashedBytes)
	if !ok {
		return preparedFile{}, fmt.Errorf("unreadable or over the %d-byte cap", readback.MaxHashedBytes)
	}
	result := readback.Transfer(readback.TransferRequest{
		Path:              candidate.path,
		Content:           content,
		Agent:             run.agentName,
		Direction:         readback.TransferSeed,
		UserPatterns:      patterns,
		DeclaredEnvVars:   run.declaredEnvVars,
		AllCredentials:    run.allCredentials,
		InspectUnitMember: inspect,
	})
	return preparedFile{seedCandidate: candidate, result: result}, nil
}

// inspectedOnly returns the inspect-only members that were parsed without a
// blocking refusal: they are reported as inspected but not seeded.
func (run seedRun) inspectedOnly(
	candidates seedCandidateSet, prepared []preparedFile,
) []string {
	var inspected []string
	for _, candidate := range candidates.inspect {
		for _, file := range prepared {
			if file.hostPath != candidate.hostPath {
				continue
			}
			if len(blockingRefusals(file.result.Refusals)) == 0 {
				inspected = append(inspected, candidate.hostPath)
			}
		}
	}
	return inspected
}

// unitRefusals returns the rendered refusal for every unit member that refuses.
// An inspect-only member's unsupported-path refusals are benign: only a fixed
// group, a syntax failure, or another blocking reason refuses the unit.
func (run seedRun) unitRefusals(
	candidates seedCandidateSet, prepared []preparedFile,
) []string {
	refusals := run.splitSpellingRefusal(candidates, prepared)
	for _, file := range prepared {
		blocking := file.result.Refusals
		if file.isInspectMember() {
			blocking = blockingRefusals(blocking)
		}
		if len(blocking) == 0 {
			continue
		}
		reported := readback.ReportableRefusals(blocking, run.policy, run.patterns)
		if len(reported) == 0 {
			continue
		}
		refusals = append(refusals, readback.Render(
			file.path, readback.TransferSeed, reported, run.revision()))
	}
	return refusals
}

// blockingRefusals drops the unsupported-path refusals an inspect-only member
// may hold without refusing the unit.
func blockingRefusals(refusals []readback.TransferRefusal) []readback.TransferRefusal {
	var blocking []readback.TransferRefusal
	for _, refusal := range refusals {
		if refusal.Reason != readback.ReasonUnsupportedPath {
			blocking = append(blocking, refusal)
		}
	}
	return blocking
}

// splitSpellingRefusal reports the v1 and v2 spellings of one pair split across
// unit members as an ambiguous-document refusal. One spelling of a pair in one
// document is already caught by the walk; this is the cross-file case.
func (run seedRun) splitSpellingRefusal(
	candidates seedCandidateSet, prepared []preparedFile,
) []string {
	if run.policy == nil || len(candidates.unit()) < 2 {
		return nil
	}
	documents := make([]readback.SpellingUnitDocument, 0, len(prepared))
	for _, file := range prepared {
		// A member that already refuses its own both-spelling document is
		// reported there, once; the cross-file check must not repeat it.
		if file.result.Original == nil || hasAmbiguousRefusal(file.result.Refusals) {
			continue
		}
		documents = append(documents, readback.SpellingUnitDocument{
			Path:     file.path,
			Document: file.result.Original,
		})
	}
	if len(documents) < 2 {
		return nil
	}
	file, conflicting := readback.SpellingConflictAcross(run.policy, documents)
	if !conflicting {
		return nil
	}
	return []string{readback.Render(file, readback.TransferSeed,
		[]readback.TransferRefusal{
			{Reason: readback.ReasonAmbiguousDocument, Location: nil, Path: nil},
		}, run.revision())}
}

// hasAmbiguousRefusal reports whether the walk already refused the document's
// own v1/v2 pair.
func hasAmbiguousRefusal(refusals []readback.TransferRefusal) bool {
	return slices.ContainsFunc(refusals, func(refusal readback.TransferRefusal) bool {
		return refusal.Reason == readback.ReasonAmbiguousDocument
	})
}

// nextDeclarable returns the position of the member the offer may run for now.
// It takes the first seed-set member that still holds an unsupported-path
// refusal the patterns accepted so far do not cover and whose admission would
// hold, so the caller recomputes it after every acceptance. It reports no
// member when one could not be read, the unit's documents already conflict
// across files, an inspect-only member holds a blocking refusal, or any seed
// member holds a refusal other than an unsupported path.
func (run seedRun) nextDeclarable(
	candidates seedCandidateSet, prepared []preparedFile, readFailed bool,
) (int, bool) {
	if readFailed || run.splitSpellingRefusal(candidates, prepared) != nil || run.inspectMemberBlocks(prepared) {
		return 0, false
	}
	for position, file := range prepared {
		if file.isInspectMember() {
			continue
		}
		if len(file.result.Refusals) == 0 {
			continue
		}
		if !allUnsupportedPath(file.result.Refusals) {
			return 0, false
		}
		// The member is re-walked with every pattern accepted so far and an
		// admission dry run decides it, so a unit admission would refuse leaves
		// its pattern unwritten: the config it authorizes would never install.
		rewalked, err := run.prepareHostFile(file.seedCandidate, false, run.patterns)
		if err == nil {
			prepared[position] = rewalked
		}
		offer := run.buildDeclareOffer(prepared[position])
		if len(offer.Paths) == 0 {
			continue
		}
		declared := prepared[position]
		declared.result.Refusals = nil
		if _, err := run.admissionOf(declared); err != nil {
			continue
		}
		return position, true
	}
	return 0, false
}

// inspectMemberBlocks reports an inspect-only member whose fixed group or other
// blocking refusal refuses the whole unit: no member may be offered then.
func (run seedRun) inspectMemberBlocks(prepared []preparedFile) bool {
	return slices.ContainsFunc(prepared, func(file preparedFile) bool {
		return file.isInspectMember() && len(blockingRefusals(file.result.Refusals)) > 0
	})
}

func allUnsupportedPath(refusals []readback.TransferRefusal) bool {
	return slices.ContainsFunc(refusals, func(refusal readback.TransferRefusal) bool {
		return refusal.Reason == readback.ReasonUnsupportedPath
	}) && !slices.ContainsFunc(refusals, func(refusal readback.TransferRefusal) bool {
		return refusal.Reason != readback.ReasonUnsupportedPath
	})
}

// buildDeclareOffer turns a declarable member's refusals into the display paths
// and decoded key paths the offer needs. An entry already authorized — by a
// pattern accepted earlier, or by an answer this run already recorded — is left
// out, so the member converges and a path is offered once.
func (run seedRun) buildDeclareOffer(file preparedFile) DeclareOffer {
	offer := DeclareOffer{
		Agent:    run.agentName,
		HostPath: file.hostPath,
		Paths:    make([][]string, 0, len(file.result.Refusals)),
		decoded:  make([][]string, 0, len(file.result.Refusals)),
	}
	for _, refusal := range file.result.Refusals {
		if refusal.Path != nil {
			if pathCoveredByPatterns(run.patterns, refusal.Path) ||
				slices.Contains(run.declined, answerKey(file.hostPath, refusal.Path)) {
				continue
			}
		}
		offer.Paths = append(offer.Paths, append([]string(nil), refusal.Location...))
		offer.decoded = append(offer.decoded, append([]string(nil), refusal.Path...))
	}
	return offer
}

// answerKey names one offered entry: the member it belongs to and its decoded
// path.
func answerKey(hostPath string, path []string) string {
	return hostPath + "\x00" + strings.Join(path, "\x00")
}

// pathCoveredByPatterns reports whether any pattern admits path, matching the
// path the way the user tier does: each element contributes its own normalized
// segments.
func pathCoveredByPatterns(patterns []keypattern.Pattern, path []string) bool {
	return slices.ContainsFunc(patterns, func(pattern keypattern.Pattern) bool {
		return pattern.Match(path)
	})
}

// applyDeclareOffer runs the offer, appends every accepted and representable
// pattern to the per-slug user scope, and re-prepares the member once with the
// appended patterns. It returns the member unchanged, not re-prepared, when
// nothing is accepted or the append is refused, so the path stays refused
// rather than the run installing unreviewed content. Every answered entry is
// recorded, so the offer loop does not raise it again this run.
func (run *seedRun) applyDeclareOffer(
	offer DeclareOffer, file preparedFile,
) (preparedFile, []string) {
	raw, accepted := run.declare(offer)
	if !accepted {
		run.recordAnswers(offer)
		return file, nil
	}
	var appended []string
	var diagnostics []string
	for _, selection := range raw {
		index, err := strconv.Atoi(selection)
		if err != nil || index < 0 || index >= len(offer.Paths) {
			diagnostics = append(diagnostics, fmt.Sprintf(
				"%s: ignored a path selection that is not in the offer", offer.HostPath))
			continue
		}
		run.declined = append(run.declined, answerKey(offer.HostPath, offer.decoded[index]))
		pattern, ok := offer.Pattern(index)
		if !ok {
			diagnostics = append(diagnostics, fmt.Sprintf(
				"%s: cannot authorize %s because its path is not a stable, unambiguous name",
				offer.HostPath, strings.Join(offer.Paths[index], ".")))
			continue
		}
		appended = append(appended, pattern)
	}
	if len(appended) == 0 {
		return file, diagnostics
	}
	if err := learnpatterns.Append(run.paths, run.slug, run.agentName, appended); err != nil {
		diagnostics = append(diagnostics, fmt.Sprintf(
			"%s: could not record the declared path pattern", offer.HostPath))
		return file, diagnostics
	}
	patterns := append([]keypattern.Pattern(nil), run.patterns...)
	for _, raw := range appended {
		compiled, err := keypattern.Compile(raw)
		// Append compiled every raw pattern before writing, so a compile failure
		// here cannot happen; skipping it would only leave the path refused.
		if err == nil {
			patterns = append(patterns, compiled)
		}
	}
	run.patterns = patterns
	reprepared, err := run.prepareHostFile(file.seedCandidate, false, patterns)
	if err != nil {
		return file, diagnostics
	}
	return reprepared, diagnostics
}

// recordAnswers marks every entry of a declined offer as answered, so the offer
// loop does not raise the same entry again this run.
func (run *seedRun) recordAnswers(offer DeclareOffer) {
	for _, path := range offer.decoded {
		run.declined = append(run.declined, answerKey(offer.HostPath, path))
	}
}

// revision returns the reviewed policy revision, or "" without a policy.
func (run seedRun) revision() string {
	if run.policy == nil {
		return ""
	}
	return run.policy.Revision()
}

// hostCredentialSet returns every static credential the host files carry, so a
// member key equal to one classified in another file is refused. Values stay in
// memory and are never written here. The set is unit-only: a probe-set sibling
// outside the unit is never transferred, so its credentials need no comparison.
func hostCredentialSet(candidates []seedCandidate) []readback.Credential {
	var credentials []readback.Credential
	seen := map[string]struct{}{}
	for _, candidate := range candidates {
		content, ok := readback.ReadCappedFile(candidate.hostPath, readback.MaxHashedBytes)
		if !ok {
			continue
		}
		for _, credential := range readback.InlineCredentialsIn(candidate.path, content) {
			if _, duplicate := seen[credential.Value]; duplicate {
				continue
			}
			seen[credential.Value] = struct{}{}
			credentials = append(credentials, credential)
		}
	}
	return credentials
}

// conflictedSeedEnvVars returns the env-var names the unit's credentials cannot
// share a secret. A name is not a credential identity when two different
// providers derive it (`a-b` and `a.b` both derive A_B_API_KEY), even when the
// values and host scopes agree, nor when two claims of one name disagree on
// value or host scope. Whichever file the seed wrote first would win, so every
// file claiming a conflicted name is left unseeded instead, whatever the file
// order.
func conflictedSeedEnvVars(prepared []preparedFile) map[string]bool {
	claims := map[string][]seedEnvClaim{}
	for _, file := range prepared {
		for _, credential := range file.result.Credentials {
			claims[credential.EnvVar] = append(claims[credential.EnvVar], seedEnvClaim{
				provider: credential.Provider,
				spec:     seedSecretSpec(credential),
			})
		}
	}
	conflicted := map[string]bool{}
	for envVar, envClaims := range claims {
		conflicted[envVar] = claimProvidersDiffer(envClaims) || claimSpecsIncompatible(envClaims)
	}
	return conflicted
}

// seedEnvClaim is one file's claim on an env-var name: the provider that
// derives it and the declaration the seed would write.
type seedEnvClaim struct {
	provider string
	spec     envsecret.SecretSpec
}

// claimProvidersDiffer reports whether the claims name more than one provider.
// A claim with no provider carries no provider identity and therefore never
// makes the claims differ by itself.
func claimProvidersDiffer(claims []seedEnvClaim) bool {
	provider := ""
	for _, claim := range claims {
		if claim.provider == "" {
			continue
		}
		if provider == "" {
			provider = claim.provider
			continue
		}
		if claim.provider != provider {
			return true
		}
	}
	return false
}

// claimSpecsIncompatible reports whether any claim's declaration disagrees with
// the first on value or host scope.
func claimSpecsIncompatible(claims []seedEnvClaim) bool {
	return slices.ContainsFunc(claims, func(claim seedEnvClaim) bool {
		return !envsecret.SpecsCompatible(claim.spec, claims[0].spec)
	})
}

// seedRun is what seeding one host file needs from the whole seed: where it
// writes, the tier it walks with, and the bindings the other candidates and the
// user's state impose.
type seedRun struct {
	agentName string
	policy    readback.TransferPolicy
	paths     configpaths.ConfigPaths
	slug      string
	scopeDir  string
	targetDir string
	patterns  []keypattern.Pattern
	// declined holds the answer keys of the entries the user answered this run,
	// so the offer loop does not raise the same entry twice.
	declined        []string
	declare         func(DeclareOffer) ([]string, bool)
	declaredEnvVars map[string][]string
	allCredentials  []readback.Credential
	conflicted      map[string]bool
}

// SeedResult is what SeedFromHost wrote: the number of static secrets it
// migrated to env.secret.yaml, the number of instruction files it copied into
// InstructionDir, the inspect-only unit members it parsed but did not seed, and
// the successful-transfer diagnostics (including the user-approved provenance
// marker). The run's one harness report for a harness with no reviewed policy is
// part of the returned error, so no separate flag repeats it.
type SeedResult struct {
	Secrets          int
	InstructionFiles int
	InstructionDir   string
	InspectedOnly    []string
	Diagnostics      []string
}

// seedSkips are the host files the seed left uncopied, by reason.
type seedSkips struct {
	// transferUnsupported is the one harness report for a harness with no
	// reviewed policy; it is not a per-file skip.
	transferUnsupported     string
	refused                 []string
	unseedable              []string
	unsupported             []string
	unbound                 []string
	unmergeable             []string
	secretShapedInstruction []string
	scriptedSkills          []string
	escapingLinks           []string
	overCapInstructions     int
}

// err names what the seed left uncopied: the harness report for a harness with
// no reviewed policy, the refused unit's rendered refusal, the host files it
// could not read or write, the probe-set siblings outside the unit, the config
// files the agent's merger would never read, the files whose secret could not be
// bound, the instruction files that look like they hold a secret, the skills
// with non-Markdown files, the symlinks leaving the home, and the number of
// instruction files past the seed cap. It is the one reporting point, so the
// caller's warning covers every reason; nil when nothing was skipped.
func (s seedSkips) err() error {
	var clauses []string
	if s.transferUnsupported != "" {
		clauses = append(clauses, s.transferUnsupported)
	}
	clauses = append(clauses, s.refused...)
	addList := func(format string, paths []string) {
		if len(paths) > 0 {
			clauses = append(clauses, fmt.Sprintf(format, len(paths), truncatedList(paths)))
		}
	}
	addList("skipped %d host file(s) that could not be seeded: %s", s.unseedable)
	addList("skipped %d host config file(s) outside the transfer file set: %s", s.unsupported)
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

// preparedFile is a host config file the seed walked: the transfer result holds
// the placeholdered content, the credentials it recorded, its refusals, and the
// user-approved locations.
type preparedFile struct {
	seedCandidate

	result readback.TransferResult
}

// isInspectMember reports whether the file is the merged unit's inspect-only
// member.
func (p preparedFile) isInspectMember() bool {
	return filepath.Base(p.hostPath) == inspectUnitFileName
}

// admittedFile is a prepared file whose bindings all hold, with the secrets the
// seed writes for it (a reused declaration is not rewritten).
type admittedFile struct {
	preparedFile

	newBindings []readback.Credential
}

// admit decides every prepared file's bindings before the seed writes anything,
// and returns the files it may install and the refused ones with their reason.
// It decides every dependency the transfer names, not only the introduced
// credentials, so a pre-existing reference needs its declaration like an
// introduced one.
func (run seedRun) admit(prepared []preparedFile) ([]admittedFile, []string) {
	var admittable []admittedFile
	var refused []string
	for _, file := range prepared {
		if file.isInspectMember() {
			continue
		}
		admitted, err := run.admissionOf(file)
		if err != nil {
			refused = append(refused, file.hostPath+" ("+err.Error()+")")
			continue
		}
		admittable = append(admittable, admitted)
	}
	return admittable, refused
}

// admissionOf decides one seed-set member's bindings without writing anything,
// so the offer can suppress itself when admission would refuse the member.
func (run seedRun) admissionOf(file preparedFile) (admittedFile, error) {
	newBindings, err := run.bindings(file.result)
	if err != nil {
		return admittedFile{}, err
	}
	return admittedFile{preparedFile: file, newBindings: newBindings}, nil
}

// managedCopy is the path of candidate's managed copy.
func (run seedRun) managedCopy(candidate seedCandidate) string {
	return filepath.Join(run.targetDir, filepath.Base(candidate.hostPath))
}

// installHostFile writes an admitted file's new secrets, then its managed copy,
// and returns the number of static secrets it migrated. A secret left by a
// failed copy write activates nothing: admit found no reference to its name.
func (run seedRun) installHostFile(file admittedFile) (int, error) {
	if err := writeSeedSecrets(run.scopeDir, file.newBindings); err != nil {
		return 0, err
	}
	if err := atomicwrite.WriteFileMode(
		run.managedCopy(file.seedCandidate), file.result.Content, managedConfigMode,
	); err != nil {
		return 0, fmt.Errorf("write managed config %s: %w", file.path, err)
	}
	return len(file.result.Credentials), nil
}

// hostRelativePath returns hostPath's path relative to hostHome, or its base
// name when it is not under hostHome. The transfer reads a home-relative path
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
// reused, not rewritten. Every dependency the transfer names must be satisfied
// by a new binding or an existing declaration. Its errors name a binding and a
// path, never a value.
func (run seedRun) bindings(result readback.TransferResult) ([]readback.Credential, error) {
	var newBindings []readback.Credential
	introduced := map[string]bool{}
	for _, credential := range result.Credentials {
		introduced[credential.EnvVar] = true
		if run.conflicted[credential.EnvVar] {
			return nil, fmt.Errorf("%s is claimed differently by another host config",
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
	for _, dependency := range result.Dependencies {
		if introduced[dependency] {
			continue
		}
		if _, declared := run.declaredEnvVars[dependency]; !declared {
			return nil, fmt.Errorf("%s is referenced but not declared in a user config scope", dependency)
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

// writeSeedSecrets writes each static credential to the per-slug secret file
// through the shared secret writer, so the value lands exactly where the VM
// build reads it. The value is never logged; only env.secret.yaml holds it.
func writeSeedSecrets(dir string, credentials []readback.Credential) error {
	for _, credential := range credentials {
		err := envsecret.WriteSecretSpec(dir, credential.EnvVar, seedSecretSpec(credential))
		if err != nil {
			return fmt.Errorf("firstrun: write secret %s: %w", credential.EnvVar, err)
		}
	}
	return nil
}
