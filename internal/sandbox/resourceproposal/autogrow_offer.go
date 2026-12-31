package resourceproposal

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"math"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// autogrowEnabledKey is the launcher config key for the memory auto-grow switch.
const autogrowEnabledKey = "memory-autogrow.enabled"

// autogrowMaxKey is the launcher config key for an explicit auto-grow ceiling.
const autogrowMaxKey = "memory-autogrow.max"

// OfferEnableAutogrow offers to turn on mid-session memory auto-grow after a
// detected memory hit, explaining the ceiling the switch would get. appliedMiB
// is the memory the run applied, which the derived ceiling grows from, and
// bootMaxMiB is the live VM's maximum, which clamps it: no live growth can
// exceed it. It returns whether the switch was persisted. A non-interactive run
// never prompts or writes; it reports at verbose level instead.
func OfferEnableAutogrow(
	k state.Key,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	appliedMiB, bootMaxMiB uint32,
	ui UI,
) bool {
	if !ui.IsInteractive() {
		ui.Verbosef("memory auto-grow is off; a later interactive run can offer to enable it")
		return false
	}
	ceilingMiB, source := autogrow.ResolveCeiling(bootMaxMiB, appliedMiB, explicitAutogrowMaxMiB(opts))
	if ceilingMiB == 0 {
		ui.Verbosef("memory auto-grow is off and has no known ceiling; not offering to enable it")
		return false
	}
	if shadow, shadowed := ShadowSource(autogrowEnabledKey, false); shadowed {
		ui.Warnf("Automatic memory growth is off, but %s sets it; enable it there.", shadow)
		return false
	}
	// The offer follows the agent's session, so keys typed for it must not
	// answer the prompt.
	ui.DiscardTypeAhead()
	accepted, err := ui.Confirm(enableAutogrowPrompt(appliedMiB, ceilingMiB, bootMaxMiB, source), false)
	if err != nil {
		ui.Verbosef("memory auto-grow offer failed: %v", err)
		return false
	}
	if !accepted {
		return false
	}
	dir, persistErr := PersistSetting(
		paths, configSlug(opts, k), k.Slug, autogrowEnabledKey, true, false,
	)
	if persistErr != nil {
		ui.Warnf("could not enable automatic memory growth: %v", persistErr)
		return false
	}
	ui.Infof("Enabled automatic memory growth, up to %s, in the config in %s.", formatMiB(ceilingMiB), dir)
	return true
}

// explicitAutogrowMaxMiB returns the configured explicit ceiling, or zero when
// the option is unset: unlike a memory size, an empty ceiling means "derive one"
// rather than the default memory.
func explicitAutogrowMaxMiB(opts options.RunOptions) uint32 {
	ceilingMiB, _ := options.ParseMemoryOK(opts.MemoryAutogrowMax)
	return ceilingMiB
}

// offerCeilingRaise offers to raise a configured memory-autogrow.max after a hit
// at that ceiling, validating a new value above both the current ceiling and the
// live memory limit (liveCurrentMiB: a ceiling below the live limit cannot help),
// and at or below the VM's boot maximum (bootMaxMiB), which is what caps the
// ceiling, and persists it. It returns the effective ceiling setting, whether
// this call wrote it, and whether the offer reached a decision, so the caller
// can advance the recorded hit, distinguish a value another client saved from
// one this prompt persisted, and skip the make-permanent offer this session's
// ceiling question already closed. That third result is true for an accept, a
// decline, a boot-maximum or shadowing explanation, and a value another client
// already saved; a prompt or persist failure and a non-interactive run leave it
// false. When even the boot maximum cannot exceed the live limit, it explains
// that raising the ceiling cannot help instead of writing a useless value.
// Raising memory instead could not help here: it lifts only the derived
// ceiling, and an explicit one is pinned. A value the config already holds, a
// shadowing environment variable, a non-interactive run, and a prompt or
// persist failure all write nothing.
func offerCeilingRaise(
	k state.Key,
	currentCeilingMiB, bootMaxMiB, liveCurrentMiB uint32,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	ui UI,
) (string, bool, bool) {
	if !ui.IsInteractive() {
		ui.Verbosef("not offering an auto-grow ceiling raise non-interactively")
		return "", false, false
	}
	slug := configSlug(opts, k)
	raiseFromMiB := max(currentCeilingMiB, liveCurrentMiB)
	if ceilingRaiseBlocked(currentCeilingMiB, bootMaxMiB, liveCurrentMiB) {
		warnBlockedCeiling(currentCeilingMiB, bootMaxMiB, liveCurrentMiB, ui)
		return "", false, true
	}
	suggestion := Suggestion{
		CurrentMiB:  raiseFromMiB,
		ProposedMiB: SuggestRaise(raiseFromMiB, bootMaxMiB),
		BootMaxMiB:  bootMaxMiB,
	}
	// A shadowing environment variable decides the ceiling for this run, so a
	// higher value in the config file is not this run's effective ceiling.
	if shadow, shadowed := ShadowSource(autogrowMaxKey, false); shadowed {
		ui.Warnf(
			"The sandbox hit its auto-grow ceiling. %s is set by %s, so raise it there (for example to %s).",
			autogrowMaxKey, shadow, formatMiB(suggestion.ProposedMiB),
		)
		return "", false, true
	}
	if configuredMiB, configured := configuredAutogrowMaxMiB(paths, slug); configured {
		if configuredMiB >= suggestion.ProposedMiB {
			ui.Verbosef(
				"The config already holds an auto-grow ceiling of %s; not offering a raise.",
				formatMiB(configuredMiB),
			)
			return memorySetting(configuredMiB), false, true
		}
	}
	newMiB, accepted, err := askRaise(ui, raiseOffer{
		question:   "The sandbox hit the memory auto-grow ceiling. Raise the auto-grow ceiling?",
		limitName:  "auto-grow ceiling",
		maximumFor: "the VM's boot maximum",
		suggestion: suggestion,
	})
	if err != nil {
		ui.Verbosef("auto-grow ceiling raise prompt failed: %v", err)
		return "", false, false
	}
	if !accepted {
		return "", false, true
	}
	dir, effectiveMiB, wrote, persistErr := persistRaiseUnlessHigher(
		paths, slug, k.Slug, autogrowMaxKey, memorySetting(newMiB), newMiB, false,
		configuredAutogrowMaxMiB, ui,
	)
	if persistErr != nil {
		ui.Warnf("could not persist the raised auto-grow ceiling: %v", persistErr)
		return "", false, true
	}
	if !wrote {
		// Another client already saved an equal or higher ceiling while the
		// prompt was open; this run supervises against the effective value but
		// must not report a write it did not make.
		return memorySetting(effectiveMiB), false, true
	}
	ui.Infof("Set the auto-grow ceiling to %s in the config in %s.", formatMiB(effectiveMiB), dir)
	return memorySetting(effectiveMiB), true, true
}

// ceilingRaiseBlocked reports whether the boot maximum leaves no room to raise
// the ceiling above both the current ceiling and the live memory limit. An
// unknown boot maximum (zero) never blocks: the host caps the write instead.
func ceilingRaiseBlocked(currentCeilingMiB, bootMaxMiB, liveCurrentMiB uint32) bool {
	return bootMaxMiB > 0 && max(currentCeilingMiB, liveCurrentMiB) >= bootMaxMiB
}

// warnBlockedCeiling explains that the ceiling cannot move above the live limit
// because the VM's boot maximum holds it there, so the way forward is a memory
// raise that recreates the VM or more free host memory.
func warnBlockedCeiling(currentCeilingMiB, bootMaxMiB, liveCurrentMiB uint32, ui termio.Logger) {
	ui.Warnf(
		"The sandbox hit its memory limit at %s, but %s is %s and the auto-grow ceiling "+
			"cannot exceed the VM's boot maximum %s; raising %s alone will not help, "+
			"so raise memory or free host memory.",
		formatMiB(liveCurrentMiB), autogrowMaxKey, formatMiB(currentCeilingMiB),
		formatMiB(bootMaxMiB), autogrowMaxKey,
	)
}

// configuredAutogrowMaxMiB returns the auto-grow ceiling the highest-precedence
// config file layer holds, and whether that value parses as a size.
func configuredAutogrowMaxMiB(paths configpaths.ConfigPaths, slug string) (uint32, bool) {
	value, ok := viperconfig.SettingValue(paths, slug, autogrowMaxKey)
	if !ok {
		return 0, false
	}
	return configSizeMiB(value)
}

// enableAutogrowPrompt explains the switch, the ceiling it would get, and the
// host-memory implication before asking. A resolved ceiling at or below the
// memory basis leaves no room to grow, so the prompt says so and names the
// setting to change instead of promising a raise.
func enableAutogrowPrompt(
	appliedMiB, ceilingMiB, bootMaxMiB uint32,
	source autogrow.CeilingSource,
) string {
	if ceilingMiB <= appliedMiB {
		if source == autogrow.CeilingBootMax {
			return fmt.Sprintf(
				"Enable automatic memory growth? The memory limit is already at the VM's boot maximum %s, "+
					"so auto-grow could not raise it further during a session. A larger memory target "+
					"does not by itself use host memory, but the host must have room when the VM uses it.",
				formatMiB(bootMaxMiB),
			)
		}
		if source == autogrow.CeilingExplicit {
			return fmt.Sprintf(
				"Enable automatic memory growth? The configured %s is %s, at or below the %s memory limit, "+
					"so auto-grow could not raise it further during a session; raise %s to lift the ceiling. "+
					"A larger memory target does not by itself use host memory, but the host must have room when the VM uses it.",
				autogrowMaxKey, formatMiB(ceilingMiB), formatMiB(appliedMiB), autogrowMaxKey,
			)
		}
	}
	return fmt.Sprintf(
		"Enable automatic memory growth so the sandbox can raise its own limit during a session? "+
			"It would grow up to %s (%s). A larger memory target does not by itself use host memory, "+
			"but the host must have room when the VM uses it.",
		formatMiB(ceilingMiB), ceilingExplanation(appliedMiB, bootMaxMiB, source),
	)
}

// ceilingExplanation says where the ceiling came from, so the user can tell a
// derived ceiling that tracks the memory the run applied from a pinned explicit
// one.
func ceilingExplanation(appliedMiB, bootMaxMiB uint32, source autogrow.CeilingSource) string {
	switch source {
	case autogrow.CeilingBootMax:
		return "the VM's boot maximum " + formatMiB(bootMaxMiB)
	case autogrow.CeilingExplicit:
		return "your configured memory-autogrow.max"
	case autogrow.CeilingDerived:
		explanation := "50% above the applied " + formatMiB(appliedMiB)
		if bootMaxMiB > 0 {
			explanation += ", capped at the VM's boot maximum " + formatMiB(bootMaxMiB)
		}
		return explanation
	default:
		// An unknown origin has no better explanation than the boot maximum it
		// could not exceed.
		return "the VM's boot maximum " + formatMiB(bootMaxMiB)
	}
}

// OfferPermanentRaise offers to keep a memory growth the supervisor confirmed by
// writing the grown value as the memory setting, so the next launch's reconcile
// keeps it. It returns the persisted memory setting, or "". It skips when
// nothing grew, when the run already applied at least grownMiB, or when the
// config file already holds an equal or larger value, so a slower client cannot
// overwrite a higher one. A shadowing flag or environment variable is explained
// rather than written; a non-interactive run never prompts or writes.
func OfferPermanentRaise(
	k state.Key,
	grownMiB uint32,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	ui UI,
) string {
	if grownMiB <= options.ParseMemory(opts.Memory) {
		return ""
	}
	slug := configSlug(opts, k)
	if configuredMiB, configured := configuredMemoryMiB(paths, slug); configured {
		if configuredMiB >= grownMiB {
			return ""
		}
	}
	if !ui.IsInteractive() {
		ui.Verbosef("memory grew to %s without being made permanent; the config is unchanged", formatMiB(grownMiB))
		return ""
	}
	if shadow, shadowed := ShadowSource(memoryKey, opts.SetByFlag(memoryKey)); shadowed {
		ui.Warnf(
			"The sandbox grew its memory to %s, but memory is set by %s; make the change there.",
			formatMiB(grownMiB), shadow,
		)
		return ""
	}
	ui.DiscardTypeAhead()
	accepted, err := ui.Confirm(
		fmt.Sprintf("Make the memory increase to %s permanent?", formatMiB(grownMiB)), false,
	)
	if err != nil {
		ui.Verbosef("make-permanent memory offer failed: %v", err)
		return ""
	}
	if !accepted {
		return ""
	}
	dir, _, wrote, persistErr := persistRaiseUnlessHigher(
		paths, slug, k.Slug, memoryKey, memorySetting(grownMiB), grownMiB, opts.SetByFlag(memoryKey),
		configuredMemoryMiB, ui,
	)
	if persistErr != nil {
		ui.Warnf("could not persist the grown memory limit: %v", persistErr)
		return ""
	}
	if !wrote {
		return ""
	}
	ui.Infof("Set memory to %s in the config in %s.", formatMiB(grownMiB), dir)
	return memorySetting(grownMiB)
}

// settingLockDirName names the user-state subdirectory that holds the config
// write locks. The lock lives outside the config directory because that can be
// the project layer, which must not collect launcher lock files.
const settingLockDirName = "config-locks"

// persistRaiseUnlessHigher writes a size setting when the config holds no equal
// or higher value. It resolves the owner layer once, then holds that directory's
// exclusive host lock across the anti-downgrade read and the write, so two
// launcher processes cannot both pass the comparison and let the lower value land
// last. It returns the written directory, the effective value under the lock
// (the configured higher value when it skipped), and whether this call wrote.
func persistRaiseUnlessHigher(
	paths configpaths.ConfigPaths,
	slug, checkoutSlug, key, setting string,
	valueMiB uint32,
	setByFlag bool,
	configured func(configpaths.ConfigPaths, string) (uint32, bool),
	ui termio.Logger,
) (string, uint32, bool, error) {
	dir, literalOverride, err := resolveSettingOwnerDir(paths, slug, key)
	if err != nil {
		return "", 0, false, err
	}
	release, err := acquireSettingLock(paths, dir)
	if err != nil {
		return "", 0, false, err
	}
	defer release()
	if configuredMiB, ok := configured(paths, slug); ok {
		if configuredMiB >= valueMiB {
			ui.Verbosef(
				"The config already holds %s; leaving it unchanged.",
				formatMiB(configuredMiB),
			)
			return "", configuredMiB, false, nil
		}
	}
	writtenDir, err := persistSettingInDir(dir, paths, checkoutSlug, key, setting, setByFlag, literalOverride)
	if err != nil {
		return "", 0, false, err
	}
	return writtenDir, valueMiB, true, nil
}

// acquireSettingLock takes the exclusive host lock for writes to configDir. The
// lock file lives under the user state directory, named after the config
// directory's absolute path, so the project layer never collects launcher files
// and two processes agree on the lock however each spelled the path.
func acquireSettingLock(paths configpaths.ConfigPaths, configDir string) (func(), error) {
	lockDir := paths.UserStateDir()
	if lockDir == "" {
		return nil, fmt.Errorf("user state dir is empty; cannot lock the config write")
	}
	return hostlock.AcquireExclusive(filepath.Join(lockDir, settingLockDirName), lockNameFor(configDir))
}

// lockNameFor names the lock file after the document the write replaces or
// creates: the resolved config file target when one exists, else the absolute
// path of the config.yaml WriteSetting will create there. Naming the file in
// both cases keeps the lock stable across the first write and makes two
// directories whose config.yaml paths resolve alike agree on the lock.
func lockNameFor(configDir string) string {
	namePath := missingSettingTarget(configDir)
	if target, resolved := resolvedSettingTarget(configDir); resolved {
		namePath = target
	}
	return fmt.Sprintf("%x.lock", sha256.Sum256([]byte(namePath)))
}

// missingSettingTarget returns the absolute path WriteSetting creates in
// configDir, with the directory's links resolved so two spellings agree. It
// falls back to the cleaned path when the directory cannot be made absolute.
func missingSettingTarget(configDir string) string {
	return filepath.Join(canonicalSettingPath(configDir), "config.yaml")
}

// canonicalSettingPath returns path with links resolved for its deepest
// existing ancestor and the missing trailing components appended verbatim. A
// per-slug config directory usually does not exist before its first write, so
// resolving the whole path would fail and hash the alias spelling; another
// client spelling the real path would then take a different lock for the same
// config.yaml. It falls back to the cleaned path when no ancestor can be made
// absolute.
func canonicalSettingPath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	missing := []string{}
	for {
		if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
			return filepath.Join(append([]string{resolved}, missing...)...)
		}
		parent := filepath.Dir(absolute)
		if parent == absolute {
			// The filesystem root itself could not be resolved.
			return filepath.Join(append([]string{absolute}, missing...)...)
		}
		missing = append([]string{filepath.Base(absolute)}, missing...)
		absolute = parent
	}
}

// resolvedSettingTarget returns the file the writer would replace in configDir,
// with links resolved, and whether it exists.
func resolvedSettingTarget(configDir string) (string, bool) {
	path, _, found, err := configdecode.FindFile(configDir)
	if err != nil || !found {
		return "", false
	}
	resolved, _ := filepath.EvalSymlinks(path)
	absolute, _ := filepath.Abs(cmp.Or(resolved, path))
	return cmp.Or(absolute, filepath.Clean(path)), true
}

// configuredMemoryMiB returns the memory size the highest-precedence config file
// layer holds, and whether that value parses as a size.
func configuredMemoryMiB(paths configpaths.ConfigPaths, slug string) (uint32, bool) {
	value, ok := viperconfig.SettingValue(paths, slug, memoryKey)
	if !ok {
		return 0, false
	}
	return configSizeMiB(value)
}

// configSizeMiB parses a config value a size setting can decode to: a size spec
// string, an integer MiB count from YAML or JSON (int/int64/uint64), or a float
// from a JSON decimal/exponent literal. A non-integral or out-of-range number
// reports not-configured, so the anti-downgrade guard never reads it as an
// absent value.
func configSizeMiB(value any) (uint32, bool) {
	switch sized := value.(type) {
	case string:
		return options.ParseMemoryOK(sized)
	case int:
		return integerMiB(int64(sized))
	case int64:
		return integerMiB(sized)
	case uint64:
		if sized > uint64(^uint32(0)) {
			return 0, false
		}
		return uint32(sized), true
	case float64:
		return floatMiB(sized)
	default:
		return 0, false
	}
}

// integerMiB converts a non-negative integer MiB count that fits uint32.
func integerMiB(count int64) (uint32, bool) {
	if count < 0 || count > int64(^uint32(0)) {
		return 0, false
	}
	return uint32(count), true
}

// floatMiB converts an integral, non-negative float that fits uint32 MiB.
func floatMiB(count float64) (uint32, bool) {
	if count != math.Trunc(count) || count < 0 || count > float64(^uint32(0)) {
		return 0, false
	}
	return uint32(count), true
}
