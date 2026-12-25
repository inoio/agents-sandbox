package transfer

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// PluginKind says whether a plugin entry can be imported, and why not.
type PluginKind int

const (
	// PluginImportable is a registry name or name@x.y.z, copied unchanged.
	PluginImportable PluginKind = iota
	// PluginLocalPath names a file or directory the import does not copy.
	PluginLocalPath
	// PluginWithOptions is an entry with options.
	PluginWithOptions
	// PluginOtherSource is any other selector, such as a floating version.
	PluginOtherSource
)

// notifierPackage is a plugin whose desktop alerts the launcher's own session
// alerts replace.
const notifierPackage = "@mohak34/opencode-notifier"

const maxShownPluginRunes = 100

// The plugin names a prompt shows. Neither spelling has room for a URL's
// credential or query.
var (
	shownPackageSelector = regexp.MustCompile(
		`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*(@[~^]?[A-Za-z0-9][A-Za-z0-9._+-]*)?$`)
	shownLocalPath = regexp.MustCompile(`^(\.\.?|~)?/[\p{L}\p{N} ./_@+~-]*$`)
)

// Plugin is one entry of a plugin list the policy does not admit. Shown is safe
// to print; Notifier marks a desktop notification plugin.
type Plugin struct {
	List     string
	Index    int
	Shown    string
	Kind     PluginKind
	Notifier bool
}

// PluginReview is a config's unadmitted plugin entries. Fingerprint identifies
// the config's lists, also when they hold no such entry.
type PluginReview struct {
	Plugins     []Plugin
	Fingerprint string
}

// PluginSelection names the entries to leave out of the lists a review saw.
type PluginSelection struct {
	Fingerprint string
	Left        []Plugin
}

// pluginReviewer is the optional policy role of a harness with plugin lists.
type pluginReviewer interface {
	reviewPlugins(document *configdecode.TransferDocument) (PluginReview, bool)
}

// ConsentedPerImport reports whether the setting at path needs an answer in
// every import: consent to hooks or plugins covers what that import showed, so a
// saved pattern, which covers whatever the setting holds, never imports it.
func ConsentedPerImport(path []string) bool {
	return len(path) > 0 && slices.Contains([]string{keyHooks, keyPlugin, keyPlugins}, path[0])
}

// ReviewPlugins reviews the plugin entries of document the user may import or
// leave out one by one. The reviewed plugin is not among them. ok is false when
// there is none; the review then holds only the fingerprint.
func ReviewPlugins(policy TransferPolicy, document *configdecode.TransferDocument) (PluginReview, bool) {
	reviewer, ok := policy.(pluginReviewer)
	if !ok {
		//exhaustruct:ignore // a zero review
		return PluginReview{}, false
	}
	return reviewer.reviewPlugins(document)
}

// reviewPlugins offers no choice for a config that switches a plugin off with a
// "-name" item, or that might after a reference expands: leaving an entry out
// could then change which plugins are off.
func (opencode2Policy) reviewPlugins(document *configdecode.TransferDocument) (PluginReview, bool) {
	review := PluginReview{Plugins: nil, Fingerprint: pluginFingerprint(document)}
	for _, list := range []string{keyPlugin, keyPlugins} {
		node := lookupMember(document, list)
		if node == nil {
			continue
		}
		if node.Kind != configdecode.TransferArray || slices.ContainsFunc(node.Elements, mayDisablePlugins) {
			return PluginReview{Plugins: nil, Fingerprint: review.Fingerprint}, false
		}
		for index, item := range node.Elements {
			if !reviewedPlugin(item) {
				review.Plugins = append(review.Plugins, describePlugin(list, index, item))
			}
		}
	}
	return review, len(review.Plugins) > 0
}

func pluginFingerprint(document *configdecode.TransferDocument) string {
	return EntryFingerprint(document, []string{keyPlugin}) + "/" + EntryFingerprint(document, []string{keyPlugins})
}

// pluginSelector returns the string that names the plugin of item: the item
// itself, the package of an entry with options, or nil.
func pluginSelector(item *configdecode.TransferValue) *configdecode.TransferValue {
	switch {
	case item.Kind == configdecode.TransferString:
		return item
	case item.Kind == configdecode.TransferObject:
		return lookupChildValue(item, "package")
	case len(item.Elements) > 0: // only an array has elements
		return item.Elements[0]
	default:
		return nil
	}
}

func mayDisablePlugins(item *configdecode.TransferValue) bool {
	selector := pluginSelector(item)
	return selector != nil && (strings.HasPrefix(selector.Scalar, "-") || strings.Contains(selector.Scalar, "{"))
}

func describePlugin(list string, index int, item *configdecode.TransferValue) Plugin {
	plugin := Plugin{
		List: list, Index: index, Shown: fmt.Sprintf("entry %d of %s", index+1, list),
		Kind: PluginOtherSource, Notifier: false,
	}
	selector := pluginSelector(item)
	if selector == nil || selector.Kind != configdecode.TransferString {
		return plugin
	}
	name := selector.Scalar
	shown := showsPluginName(name)
	if shown {
		plugin.Shown = name
	}
	plugin.Notifier = name == notifierPackage || strings.HasPrefix(name, notifierPackage+"@")
	switch {
	case isLocalPluginPath(name):
		plugin.Kind = PluginLocalPath
	case item.Kind != configdecode.TransferString:
		plugin.Kind = PluginWithOptions
	case shown && npmRegistrySelector(name):
		plugin.Kind = PluginImportable
	}
	return plugin
}

func isLocalPluginPath(name string) bool {
	return slices.ContainsFunc([]string{"./", "../", "/", "~", "file:"}, func(prefix string) bool {
		return strings.HasPrefix(name, prefix)
	})
}

// showsPluginName reports whether a prompt may show name: a short package
// selector or local path that does not look like a secret. "//" could start a
// URL's authority.
func showsPluginName(name string) bool {
	return len([]rune(name)) <= maxShownPluginRunes && !strings.Contains(name, "//") &&
		(shownPackageSelector.MatchString(name) || shownLocalPath.MatchString(name)) &&
		!secretshape.LooksLikeSecretValue(name)
}

// prunePlugins removes the left-out entries and every list they empty.
func prunePlugins(document *configdecode.TransferDocument, left []Plugin) {
	for _, list := range []string{keyPlugin, keyPlugins} {
		node := lookupMember(document, list)
		if node == nil {
			continue
		}
		var kept []*configdecode.TransferValue
		for index, item := range node.Elements {
			if !slices.ContainsFunc(left, func(plugin Plugin) bool {
				return plugin.List == list && plugin.Index == index
			}) {
				kept = append(kept, item)
			}
		}
		if len(kept) == len(node.Elements) {
			continue
		}
		node.Elements = kept
		if len(kept) == 0 {
			document.Root.Members = slices.DeleteFunc(
				document.Root.Members,
				func(member configdecode.TransferMember) bool {
					return member.Key == list
				},
			)
		}
	}
}
