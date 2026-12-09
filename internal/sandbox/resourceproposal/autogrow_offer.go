package resourceproposal

import (
	"fmt"
	"math"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// autogrowEnabledKey is the launcher config key for the memory auto-grow switch.
const autogrowEnabledKey = "memory-autogrow.enabled"

// OfferEnableAutogrow offers to turn on mid-session memory auto-grow after a
// detected memory hit, explaining the ceiling the switch would get. appliedMiB
// is the memory the derived ceiling grows from — the raised value when a raise
// was accepted, else the current limit — and bootMaxMiB clamps it. It returns
// whether the switch was persisted. A non-interactive run never prompts or
// writes; it reports at verbose level instead.
func OfferEnableAutogrow(
	k state.Key,
	opts options.RunOptions,
	paths configpaths.ConfigPaths,
	appliedMiB, bootMaxMiB uint32,
	ui termio.UI,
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

// enableAutogrowPrompt explains the switch, the ceiling it would get, and the
// host-memory implication before asking. A limit already at the boot maximum
// has no room to grow, so the prompt says so instead of promising a raise.
func enableAutogrowPrompt(
	appliedMiB, ceilingMiB, bootMaxMiB uint32,
	source autogrow.CeilingSource,
) string {
	if source == autogrow.CeilingBootMax && ceilingMiB <= appliedMiB {
		return fmt.Sprintf(
			"Enable automatic memory growth? The memory limit is already at the host maximum %s, "+
				"so auto-grow could not raise it further during a session. A larger memory target "+
				"does not by itself use host memory, but the host must have room when the VM uses it.",
			formatMiB(bootMaxMiB),
		)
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
		return "the host maximum " + formatMiB(bootMaxMiB)
	case autogrow.CeilingExplicit:
		return "your configured memory-autogrow.max"
	case autogrow.CeilingDerived:
		explanation := "50% above the applied " + formatMiB(appliedMiB)
		if bootMaxMiB > 0 {
			explanation += ", capped at the host maximum " + formatMiB(bootMaxMiB)
		}
		return explanation
	}
	return "the host maximum " + formatMiB(bootMaxMiB)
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
	ui termio.UI,
) string {
	if grownMiB == 0 || grownMiB <= options.ParseMemory(opts.Memory) {
		return ""
	}
	slug := configSlug(opts, k)
	if configuredMiB, configured := configuredMemoryMiB(paths, slug); configured && configuredMiB >= grownMiB {
		return ""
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
	dir, persistErr := PersistSetting(
		paths, slug, k.Slug, memoryKey, memorySetting(grownMiB), opts.SetByFlag(memoryKey),
	)
	if persistErr != nil {
		ui.Warnf("could not persist the grown memory limit: %v", persistErr)
		return ""
	}
	ui.Infof("Set memory to %s in the config in %s.", formatMiB(grownMiB), dir)
	return memorySetting(grownMiB)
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
// string, or an integer MiB count from YAML (int/int64/uint64) or the JSON
// family (float64). A non-integral or out-of-range number reports
// not-configured, so the anti-downgrade guard never reads it as an absent
// value.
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

// floatMiB converts an integral, non-negative JSON-family number that fits
// uint32 MiB.
func floatMiB(count float64) (uint32, bool) {
	if count != math.Trunc(count) || count < 0 || count > float64(^uint32(0)) {
		return 0, false
	}
	return uint32(count), true
}
