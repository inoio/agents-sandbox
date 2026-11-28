package journeys

import (
	"strconv"
	"time"
)

// The agent-config merge journey's fixtures. The host drop-in and the launcher
// snippet set the same `model` key to different values, and the drop-in sets a
// second key no snippet touches. The merged config in the VM must show the
// snippet's model and neither drop-in value: the launcher writes its merged
// config at the agent's config path, so the host drop-in copied there does not
// survive. A second host file, and a `home:`-provisioned file, show that the
// drop-in copy and home provisioning each reach the VM on their own.
//
// Every provisioned value carries mergeRunToken, unique to this suite run: the
// suite reuses its home volume across runs, so a previous run's files could
// otherwise satisfy an assertion for a run whose provisioning did nothing.
var mergeRunToken = strconv.FormatInt(time.Now().UnixNano(), 36)

const (
	mergeSnippetFile    = "opencode-merge.json"
	mergeDropInPath     = ".config/opencode/opencode.jsonc"
	mergeDropInNotePath = ".config/opencode/dropin-note.txt"
	mergeHomeNotePath   = ".journeys/home-note.txt"
	mergeDropInModel    = "dropin/model"
	mergeDropInKeptKey  = "dropin-kept-setting"
)

var (
	mergeDropInNoteText  = "copied-from-the-host-drop-in-" + mergeRunToken
	mergeHomeNoteText    = "provisioned-by-the-home-manifest-" + mergeRunToken
	mergeSnippetModel    = "snippet/model-" + mergeRunToken
	mergeDropInDocument  = `{"model":"` + mergeDropInModel + `","username":"` + mergeDropInKeptKey + `"}`
	mergeSnippetDocument = `{"model":"` + mergeSnippetModel + `"}`
)

const (
	mergeGuestDropInNote = guestHome + "/" + mergeDropInNotePath
	mergeGuestHomeNote   = guestHome + "/" + mergeHomeNotePath
)

// agentConfigMergeJourney drives the launcher's config merge (#791's
// agent-config area, #794's promotion check G): a host drop-in copied into the
// VM, a `home:`-provisioned file, and a launcher snippet merged into the
// agent's main config. It reads each file back through a shell client, so the
// assertions are on what the VM holds. It runs on opencode2 as the suite's
// harness driver; the merge contract is harness-independent. It needs its own
// project because the VM must boot under this journey's provisioning.
var agentConfigMergeJourney = Journey{
	Name:      "agent-config-merge",
	Harnesses: []string{opencode2AgentName},
	Steps: []Step{
		Given(StepOwnProject("merge")),
		And(StepFreshHome()),
		And(StepSeedHomeManifest(map[string]string{mergeHomeNotePath: mergeHomeNoteText})),
		And(StepSeedHostConfig(func(*Context) (map[string]string, error) {
			return map[string]string{
				mergeDropInPath:     mergeDropInDocument,
				mergeDropInNotePath: mergeDropInNoteText,
			}, nil
		})),
		And(StepSeedAgentSnippets(map[string]string{mergeSnippetFile: mergeSnippetDocument})),
		And(StepConfigureLauncher()),
		And(StepAssertGuestFileContents(mergeGuestHomeNote, []string{mergeHomeNoteText}, nil)),
		And(StepAssertGuestFileContents(mergeGuestDropInNote, []string{mergeDropInNoteText}, nil)),
		And(StepAssertGuestAgentConfig(
			[]string{mergeSnippetModel},
			[]string{mergeDropInModel, mergeDropInKeptKey},
		)),
	},
}
