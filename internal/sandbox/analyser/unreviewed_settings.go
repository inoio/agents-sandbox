package analyser

import (
	"fmt"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// maxNamedSettings bounds how many settings one message names: the agent can
// write any number of them.
const maxNamedSettings = 5

// warnLeftOut names what a write-back leaves out because agents-sandbox has not
// reviewed it, and the changes that depend on such a setting.
func (f ManagedConfigFacts) warnLeftOut(result transfer.WriteBackResult) {
	if len(result.LeftOut) > 0 {
		f.warnf("Did not save %s: agents-sandbox does not save this setting automatically. To keep it, add it to your "+
			"agents-sandbox config yourself.", namedSettings(result.LeftOut))
	}
	if len(result.Dependent) > 0 {
		f.warnf("Did not save %s: it depends on a setting agents-sandbox has not reviewed.",
			namedSettings(result.Dependent))
	}
}

// namedSettings lists the settings' display names, bounded by maxNamedSettings.
func namedSettings(names []string) string {
	shown := names[:min(len(names), maxNamedSettings)]
	listed := "the changed setting(s) `" + strings.Join(shown, "`, `") + "`"
	if more := len(names) - len(shown); more > 0 {
		listed += fmt.Sprintf(" and %d more", more)
	}
	return listed
}

// savedConfigHolds reports whether the config the next start would read with
// content in the per-slug file passes the strict boundary as a whole, and says
// why when it does not.
func (f ManagedConfigFacts) savedConfigHolds(
	layers *snippetLayers, content string, result transfer.WriteBackResult, changes [][]string,
) bool {
	provisioned := f.provisionedWith(layers, content)
	if provisioned == nil {
		return false
	}
	// A document the merge parsed always encodes.
	encoded, _ := configdecode.Encode(provisioned)
	refusals := result.CheckSaved(encoded, changes)
	f.warnUnitRefusals(refusals)
	return len(refusals) == 0
}

// refusesRestoredProvider reports, after saying why, that the write-back must
// not write a change to a provider: the session edited or deleted another file
// the launcher provisions, whose own copy the next start writes again. That copy
// can configure the provider differently, and the baseline does not hold it.
func (f ManagedConfigFacts) refusesRestoredProvider(
	policy transfer.WriteBackPolicy, result transfer.WriteBackResult, missing []string, changes [][]string,
) bool {
	restored := slices.IndexFunc(f.BaselineMembers, func(member string) bool {
		return member != policy.ManagedFile() && (f.changed(member) || slices.Contains(missing, member))
	})
	if restored < 0 || !slices.ContainsFunc(changes, result.SetsOrTargetsProvider) {
		return false
	}
	f.warnf("Did not update the managed config: the session changed a provider or model, and also `%s`, which the "+
		"launcher writes again at the next start. Make the change in your agents-sandbox config.",
		f.BaselineMembers[restored])
	return true
}

// withoutDroppedUnreviewedSettings removes the selectable unreviewed lines the
// write would drop, with the same warnings as reviewed changes, so the
// selection does not offer a line that cannot be saved.
func (f ManagedConfigFacts) withoutDroppedUnreviewedSettings(
	policy transfer.WriteBackPolicy, layers *snippetLayers, existing *configdecode.TransferDocument,
	managedName string, others []memberDocument, missing []string, result transfer.WriteBackResult,
	spellingPairs [][2]string,
) transfer.WriteBackResult {
	var paths [][]string
	for _, setting := range result.Settings {
		if !setting.Unreviewed || !setting.Selectable {
			continue
		}
		for _, path := range setting.Paths {
			paths = append(paths, slices.Clone(path))
		}
	}
	paths = withoutLayerOwned(f, layers.project, paths)
	paths = withoutOtherMembers(f, managedName, others, paths)
	paths = withoutMissingMemberSettings(f, missing, paths)
	paths = f.withoutReplacedSettings(layers, existing, result.SettingValue, paths)
	paths = f.withoutEmptiedObjects(layers, existing, result.SettingValue, paths)
	if len(paths) > 0 {
		paths = f.withoutSettingsChangedSinceBaseline(policy, layers, existing, paths, spellingPairs)
	}
	result.Settings = slices.DeleteFunc(slices.Clone(result.Settings), func(setting transfer.ImportSetting) bool {
		if !setting.Unreviewed || !setting.Selectable {
			return false
		}
		return slices.ContainsFunc(setting.Paths, func(settingPath []string) bool {
			return !slices.ContainsFunc(paths, func(path []string) bool { return slices.Equal(path, settingPath) })
		})
	})
	return result
}

// withoutReplacedSettings drops, after reporting it, each change that would
// replace an object a config snippet holds, existing being the per-slug one, with
// a plain value: the object can hold unreviewed settings, which the write must
// not remove.
func (f ManagedConfigFacts) withoutReplacedSettings(
	layers *snippetLayers, existing *configdecode.TransferDocument,
	valueAt func([]string) *configdecode.TransferValue, changes [][]string,
) [][]string {
	var kept, replacing [][]string
	for _, change := range changes {
		value := valueAt(change)
		if value != nil && value.Kind != configdecode.TransferObject &&
			(holdsMembers(existing, change) || layers.others != nil && holdsMembers(layers.others, change)) {
			replacing = append(replacing, change)
		} else {
			kept = append(kept, change)
		}
	}
	if len(replacing) > 0 {
		f.warnf("Did not save %d changed setting(s) that would replace settings in your agents-sandbox config: %s.",
			len(replacing), joinedPaths(replacing))
	}
	return kept
}

// withoutEmptiedObjects drops, after reporting it, each setting an empty object
// would clear although a config holds a non-empty one there: the patch writer
// skips an emptied object, so offering it would offer a line it cannot save.
func (f ManagedConfigFacts) withoutEmptiedObjects(
	layers *snippetLayers, existing *configdecode.TransferDocument,
	valueAt func([]string) *configdecode.TransferValue, changes [][]string,
) [][]string {
	var kept, emptied [][]string
	for _, change := range changes {
		value := valueAt(change)
		if value != nil && value.Kind == configdecode.TransferObject && len(value.Members) == 0 &&
			(holdsMembers(existing, change) || layers.others != nil && holdsMembers(layers.others, change)) {
			emptied = append(emptied, change)
		} else {
			kept = append(kept, change)
		}
	}
	if len(emptied) > 0 {
		f.warnf("Did not save %d changed setting(s) that would replace settings in your agents-sandbox config: %s.",
			len(emptied), joinedPaths(emptied))
	}
	return kept
}

func holdsMembers(document *configdecode.TransferDocument, keyPath []string) bool {
	node := transfer.LookupTransferPath(document, keyPath)
	return node != nil && len(node.Members) > 0
}
