// Package resourceproposal offers to raise a resource limit after a detected
// hit and persists an accepted raise to the config layer that owns the setting.
package resourceproposal

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

const (
	mibPerGiB = 1024
	// memoryKey is the launcher config key for the VM memory limit.
	memoryKey = "memory"
)

// UI is the role set resource proposals need: level logging and interactive
// prompts.
type UI interface {
	termio.Logger
	termio.Prompter
}

// AskUI is the role set Ask and askRaise need: interactivity, stale-input
// discard, the raise choice, and the new-size input.
type AskUI interface {
	IsInteractive() bool
	DiscardTypeAhead()
	Select(prompt string, choices []termio.Choice, defaultKey string) (string, error)
	Input(prompt, defaultValue string) (string, error)
}

// Suggestion is the prefilled raise offered for a hit. BootMaxMiB is the
// maximum a raise may reach (for memory the VM's boot maximum, host RAM at
// creation); zero means none.
type Suggestion struct {
	CurrentMiB  uint32
	ProposedMiB uint32
	BootMaxMiB  uint32
}

// SuggestRaise returns the prefilled memory raise: a 25% increment over
// currentMiB, rounded up to the next whole GiB and at least currentMiB+1GiB. A
// non-zero bootMaxMiB clamps the result, and the result never falls below
// currentMiB.
func SuggestRaise(currentMiB, bootMaxMiB uint32) uint32 {
	return suggestIncrease(currentMiB, bootMaxMiB, currentMiB/4)
}

// SuggestDiskRaise returns the prefilled disk raise: a 50% increment, with the
// same rounding, floor and clamp as SuggestRaise.
func SuggestDiskRaise(currentMiB, maxMiB uint32) uint32 {
	return suggestIncrease(currentMiB, maxMiB, currentMiB/2)
}

// suggestIncrease adds incrementMiB to currentMiB, rounds up to a whole GiB,
// raises by at least 1 GiB, clamps to a non-zero maxMiB, and never falls below
// currentMiB.
func suggestIncrease(currentMiB, maxMiB, incrementMiB uint32) uint32 {
	proposedMiB := roundUpGiB(currentMiB + incrementMiB)
	if floorMiB := currentMiB + mibPerGiB; proposedMiB < floorMiB {
		proposedMiB = floorMiB
	}
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="clamping a proposal equal to maxMiB to maxMiB leaves it unchanged"
	if maxMiB > 0 && proposedMiB > maxMiB {
		proposedMiB = maxMiB
	}
	if proposedMiB < currentMiB {
		proposedMiB = currentMiB
	}
	return proposedMiB
}

// roundUpGiB rounds a MiB count up to the next whole GiB.
func roundUpGiB(mib uint32) uint32 {
	return (mib + mibPerGiB - 1) / mibPerGiB * mibPerGiB
}

// Ask offers to raise memory for a detected hit and returns the chosen MiB. It
// returns ok=false when the UI is non-interactive (never blocking) or the user
// declines. It never writes anything.
func Ask(ui AskUI, hit pressure.Signal, s Suggestion) (uint32, bool, error) {
	return askRaise(ui, raiseOffer{
		question:   selectPrompt(hit),
		limitName:  "memory limit",
		maximumFor: "the host maximum",
		suggestion: s,
	})
}

// raiseOffer is one limit raise put to the user: the question, the limit's
// name, what its maximum is (for a rejected answer), and the suggestion.
type raiseOffer struct {
	question   string
	limitName  string
	maximumFor string
	suggestion Suggestion
}

// askRaise asks whether to raise the limit, then for the new size, re-prompting
// with the reason until the answer is valid. It returns ok=false when the UI is
// non-interactive or the user declines.
func askRaise(ui AskUI, o raiseOffer) (uint32, bool, error) {
	if !ui.IsInteractive() {
		return 0, false, nil
	}
	s := o.suggestion
	// The offer follows the agent's session, often a frozen one the user tried
	// to quit; keys typed for it must not answer the offer.
	ui.DiscardTypeAhead()
	decision, err := ui.Select(o.question, []termio.Choice{
		{Key: "raise", Label: "Raise", Description: "Set the " + o.limitName + " to " + formatMiB(s.ProposedMiB)},
		{Key: "keep", Label: "Keep", Description: "Leave the " + o.limitName + " unchanged"},
	}, "raise")
	if err != nil {
		return 0, false, err
	}
	if decision != "raise" {
		return 0, false, nil
	}
	inputPrompt := "New " + o.limitName + " (for example 6G or 6144M)"
	prompt := inputPrompt
	for {
		answer, err := ui.Input(prompt, formatMiB(s.ProposedMiB))
		if err != nil {
			return 0, false, err
		}
		newMiB, parsed := options.ParseMemoryOK(answer)
		problem := raiseProblem(answer, newMiB, parsed, s, o.maximumFor)
		if problem == "" {
			return newMiB, true, nil
		}
		prompt = problem + ". " + inputPrompt
	}
}

// raiseProblem checks that a parsed answer raises the current limit without
// exceeding the maximum, which maximumFor names. It returns the reason for a
// rejected answer, or "" when the answer is valid.
func raiseProblem(answer string, newMiB uint32, parsed bool, s Suggestion, maximumFor string) string {
	switch {
	case !parsed:
		return fmt.Sprintf("%q is not a size", answer)
	case newMiB <= s.CurrentMiB:
		return "The new limit must be above the current " + formatMiB(s.CurrentMiB)
	case s.BootMaxMiB > 0 && newMiB > s.BootMaxMiB:
		return "The new limit must not exceed " + maximumFor + " " + formatMiB(s.BootMaxMiB)
	}
	return ""
}

// selectPrompt frames the offer from the detected hit, naming the OOM victim
// when the evidence is the kernel log.
func selectPrompt(hit pressure.Signal) string {
	if hit.Evidence == pressure.EvidenceOOMLog && hit.Victim != "" {
		return fmt.Sprintf("The sandbox ran out of memory and killed %s. Raise the VM memory limit?", hit.Victim)
	}
	return "The sandbox is running low on memory. Raise the VM memory limit?"
}

// formatMiB renders a MiB count as GiB when it is a whole number of GiB, else as
// MiB.
func formatMiB(mib uint32) string {
	if mib%mibPerGiB == 0 {
		return fmt.Sprintf("%dG", mib/mibPerGiB)
	}
	return fmt.Sprintf("%dM", mib)
}

// PersistSetting writes key=value to the config directory that owns key, or to
// the per-slug user config directory when no file layer sets it or a group
// config layer owns it. A group config is shared and read-only to automation, so
// a group owner is treated as non-writable and the write goes to the per-slug
// override, which outranks the group, not to the directory that owns the key.
// It resolves the owner and takes the config write lock before reading anything
// it compares, so two launcher processes cannot both act on the same stale
// copy. The lock names the document the write replaces or creates: the resolved
// config file target when one exists, else the canonical config.yaml the write
// will create, so two processes that select the same target take one lock
// before the file exists. It returns the config directory it wrote, and an
// error rather than writing a shadowed value when a flag (setByFlag) or an
// environment variable supplies the key. A write to the project config also
// extends the checkout's project config approval by the key, so the next run
// does not ask about the launcher's own change; when the approval cannot be
// recorded, nothing is written.
func PersistSetting(
	paths configpaths.ConfigPaths,
	slug, checkoutSlug, key string,
	value any,
	setByFlag bool,
) (string, error) {
	dir, literalOverride, err := resolveSettingOwnerDir(paths, slug, key)
	if err != nil {
		return "", err
	}
	release, err := acquireSettingLock(paths, dir)
	if err != nil {
		return "", err
	}
	defer release()
	return persistSettingInDir(dir, paths, checkoutSlug, key, value, setByFlag, literalOverride)
}

// resolveSettingOwnerDir returns the config directory an automatic write for
// key targets: the file layer that owns key, or the per-slug user config
// directory when no file layer sets it or a group config layer owns it. A group
// owner is treated as non-writable, so the write targets the per-slug override
// rather than the group directory that owns the key. It rejects a directory that
// is not a usable write target. A caller that must compare and write under one
// lock resolves once, locks the result, and passes it to persistSettingInDir so
// the write cannot land in a layer that another process selected after the lock
// was taken.
func resolveSettingOwnerDir(paths configpaths.ConfigPaths, slug, key string) (string, bool, error) {
	owner, literal, ok := viperconfig.LayerSettingOwnerInfo(paths, slug, key)
	// A group config is shared and read-only to automation, so an automatic
	// write lands in the per-slug override, which outranks the group layer.
	groupOverride := ok && isGroupLayerOwner(paths, slug, owner)
	dir := owner
	if !ok || groupOverride {
		dir = paths.UserSlugConfigDir(slug)
	}
	if err := requireWritableConfigDir(paths, dir); err != nil {
		return "", false, err
	}
	return dir, groupOverride && literal, nil
}

// isGroupLayerOwner reports whether dir is a group config layer in the layer
// chain for slug.
func isGroupLayerOwner(paths configpaths.ConfigPaths, slug, dir string) bool {
	for _, layer := range viperconfig.ConfigLayers(paths, slug) {
		if layer.Name == viperconfig.LayerNameGroupConfig && layer.Path == dir {
			return true
		}
	}
	return false
}

// persistSettingInDir writes value for key to the already-resolved config
// directory dir, honouring PersistSetting's shadow and project-approval
// contract.
func persistSettingInDir(
	dir string,
	paths configpaths.ConfigPaths,
	checkoutSlug, key string,
	value any,
	setByFlag bool,
	literalOverride bool,
) (string, error) {
	if source, shadowed := ShadowSource(key, setByFlag); shadowed {
		return "", fmt.Errorf("%s is set by %s; not writing a config value it would override", key, source)
	}
	if dir == paths.ProjectConfigDir() {
		return dir, writeApprovedProjectSetting(dir, checkoutSlug, key, value)
	}
	// A literal dotted group key needs a literal dotted override because viper
	// resolves a literal dotted key ahead of a nested mapping at any layer. A
	// nested group key uses a nested write so a higher-precedence project nested
	// mapping still overrides it.
	var err error
	if literalOverride {
		err = viperconfig.WriteLiteralSetting(dir, key, value)
	} else {
		err = viperconfig.WriteSetting(dir, key, value)
	}
	if err != nil {
		return "", err
	}
	return dir, nil
}

// writeApprovedProjectSetting extends the checkout's project config approval by
// key and then writes it to the project config in dir, restoring the previous
// approval when the write fails.
func writeApprovedProjectSetting(dir, checkoutSlug, key string, value any) error {
	restoreApproval, err := projecttrust.ApproveSettingWrite(checkoutSlug, key, value)
	if err != nil {
		return err
	}
	if err := viperconfig.WriteSetting(dir, key, value); err != nil {
		restoreApproval()
		return err
	}
	return nil
}

// requireWritableConfigDir rejects a resolved config directory that is not a
// usable location: empty, or relative and not the project config base. A user or
// per-slug config directory is absolute; only the project layer is relative (the
// `.agents-sandbox` base), so any other relative directory would write the
// config into the process working directory instead of a config location.
func requireWritableConfigDir(paths configpaths.ConfigPaths, dir string) error {
	if dir == "" {
		return fmt.Errorf("config dir is empty; the config path did not resolve")
	}
	if filepath.IsAbs(dir) || dir == paths.ProjectConfigDir() {
		return nil
	}
	return fmt.Errorf("config dir %q is neither absolute nor the project config dir", dir)
}

// ShadowSource names the higher-precedence source that supplies the limit
// setting key (its --<key> flag or an environment variable), so a config value
// would not take effect. It reports false when config decides the value.
func ShadowSource(key string, setByFlag bool) (string, bool) {
	if setByFlag {
		return "the --" + key + " flag", true
	}
	for _, name := range viperconfig.EnvVarNames(key) {
		if os.Getenv(name) != "" {
			return "the " + name + " environment variable", true
		}
	}
	return "", false
}

// memorySetting renders a MiB count as the memory setting written to config.
func memorySetting(memoryMiB uint32) string {
	return fmt.Sprintf("%dM", memoryMiB)
}
