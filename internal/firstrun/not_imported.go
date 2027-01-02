package firstrun

import (
	"fmt"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

const (
	// notSelectedReason is why something the user did not choose stays on the host.
	notSelectedReason = "you left it out"
	// notSelectedReasonPlural is notSelectedReason for a line that counts
	// several hooks.
	notSelectedReasonPlural = "you left them out"
	// notInstalledReason is why a chosen hook of a refused install stays.
	notInstalledReason = "not installed, see the warning above"
	// pluginDir is where a local plugin's file belongs, below the managed
	// directory.
	pluginDir = "plugins"
)

// NotImported is one part of the host config the import left out, and the
// managed file it can be added to by hand, or the directory to copy it into.
type NotImported struct {
	Item, Reason, File string
}

// PluginKindReason says why a plugin of this kind cannot be imported.
func PluginKindReason(kind transfer.PluginKind) string {
	switch kind {
	case transfer.PluginLocalPath:
		return "it is a local path, and only the config is imported, not the plugin's file"
	case transfer.PluginWithOptions:
		return "it carries options, which are not imported"
	case transfer.PluginImportable, transfer.PluginOtherSource:
		fallthrough
	default:
		return "only a package name or an exact version such as `name@1.2.3` is imported, " +
			"and none that is very long or looks like a secret"
	}
}

func notImportedPlugin(plugin transfer.Plugin, hostPath string) NotImported {
	reason := notSelectedReason
	if plugin.Kind != transfer.PluginImportable {
		reason = PluginKindReason(plugin.Kind)
	}
	if plugin.Kind == transfer.PluginLocalPath {
		// Adding the entry to the config would not bring the plugin's file.
		reason += "; copy the plugin file into this directory"
		hostPath = pluginDir
	}
	return NotImported{Item: "plugin `" + plugin.Shown + "`", Reason: reason, File: hostPath}
}

// notImportedHooks are the leftovers of one file's hooks, named per event and
// reason without their commands: hooks one reason kept out of one event share
// a line that counts them.
func notImportedHooks(hooks []transfer.Hook, hostPath string) []NotImported {
	type hookLine struct {
		event, reason string
	}
	var lines []hookLine
	seen := map[hookLine]bool{}
	counts := map[hookLine]int{}
	for _, hook := range hooks {
		onLine := hookLine{event: hook.Event, reason: hook.Reason}
		if !seen[onLine] {
			seen[onLine] = true
			lines = append(lines, onLine)
		}
		counts[onLine]++
	}
	parts := make([]NotImported, 0, len(lines))
	for _, onLine := range lines {
		parts = append(parts, NotImported{
			Item:   hookItem(onLine.event, counts[onLine]),
			Reason: hookReason(onLine.reason, counts[onLine]),
			File:   hostPath,
		})
	}
	return parts
}

// hookItem names the hooks of one event: "<Event> hook", or with their count
// when several of them stay on the host.
func hookItem(event string, count int) string {
	if count > 1 {
		return fmt.Sprintf("%s hooks (%d)", event, count)
	}
	return event + " hook"
}

// hookReason states why the hooks of a line stay, in the line's number: the
// choice to leave hooks out reads "you left them out" for several.
func hookReason(reason string, count int) string {
	if count > 1 && reason == notSelectedReason {
		return notSelectedReasonPlural
	}
	return reason
}

// inManagedDir names each part's file in the managed directory, which holds the
// copies under the names of the host files.
func inManagedDir(dir string, parts ...[]NotImported) []NotImported {
	var managed []NotImported
	for _, group := range parts {
		for _, part := range group {
			part.File = filepath.Join(dir, claudeManagedCopyName(part.File))
			managed = append(managed, part)
		}
	}
	return managed
}
