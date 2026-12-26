package analyser

import (
	"fmt"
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
		f.warnf("Did not save %s: agents-sandbox has not reviewed what it does. To keep it, add it to your "+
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

// refusesWholeEffect reports, after saying why, that the write-back must not
// write whole: without a snippet the config written here replaces the drop-in,
// which would lose what is left out of it.
func (f ManagedConfigFacts) refusesWholeEffect(
	result transfer.WriteBackResult, layers *snippetLayers, others []memberDocument,
) bool {
	unreviewed := outsideMembers(result.Unreviewed, func(path []string) []string { return path }, others)
	if layers.snippets || len(unreviewed) == 0 && len(result.Dependent) == 0 {
		return false
	}
	f.warnf("Did not update the managed config: without a launcher config snippet the whole config is saved, and it "+
		"holds settings agents-sandbox has not reviewed. Create `%s` with the settings you want to keep, then start a "+
		"new learning session.", layers.perSlugFile)
	return true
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
