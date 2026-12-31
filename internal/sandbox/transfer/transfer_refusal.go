package transfer

import (
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// FileRefusal refuses a whole file for reason: it names no location and no
// offset.
func FileRefusal(reason TransferReason) TransferRefusal {
	return TransferRefusal{Reason: reason, Location: nil, Offset: -1}
}

// refusalRank orders the reasons: a lower rank renders first. Reasons of one
// tier share a rank.
var refusalRank = map[TransferReason]int{
	ReasonHarnessUnsupported:     0,
	ReasonUnsupportedFormat:      0,
	ReasonInvalidSyntax:          1,
	ReasonLimitExceeded:          1,
	ReasonAmbiguousDocument:      1,
	ReasonSplitMCPServer:         1,
	ReasonExcludedPath:           2,
	ReasonCredentialUnclassified: 2,
	ReasonMCPHeaderUnsupported:   2,
	ReasonUnauthorizedReference:  2,
	ReasonCredentialConflict:     2,
	ReasonDependencyMissing:      2,
	ReasonCredentialEndpointPort: 2,
	ReasonWriteBackChanged:       3,
	ReasonBaselineMissing:        3,
	ReasonValueOutsideDomain:     4,
	ReasonOmittedEntryChanged:    4,
	ReasonUnsupportedPath:        5,
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the highest rank orders last at any larger value"
	ReasonUnsupportedFile: 6,
}

// reasonMeanings is the one-line meaning a generic refusal text states.
//
//nolint:gosec // G101: refusal texts, not credentials
var reasonMeanings = map[TransferReason]string{
	ReasonUnsupportedFormat:  "its format has no strict parser",
	ReasonInvalidSyntax:      "it does not parse as strict JSON, YAML or TOML",
	ReasonAmbiguousDocument:  "it is ambiguous (a duplicate key, both spellings of one setting, a YAML anchor, alias, or tag, or a TOML date, inf or nan)",
	ReasonSplitMCPServer:     "more than one config file gives an MCP server a `type` or `url`",
	ReasonUnsupportedFile:    "it is outside the files the transfer copies",
	ReasonValueOutsideDomain: "a value is outside what the transfer policy admits",
	ReasonCredentialConflict: "its credential conflicts with another secret, or with the host scope its " +
		"declared secret allows",
	ReasonDependencyMissing:      "it references a secret that is not declared",
	ReasonWriteBackChanged:       "the session changed a setting the write-back holds fixed",
	ReasonLimitExceeded:          "it exceeds the size, depth, or node bound",
	ReasonUnsupportedPath:        "it holds settings outside the reviewed transfer policy",
	ReasonExcludedPath:           "it holds a credential",
	ReasonUnauthorizedReference:  "it uses a reference the transfer policy does not authorize",
	ReasonHarnessUnsupported:     "automatic config transfer is not available for this agent",
	ReasonCredentialUnclassified: "it holds a credential the transfer cannot turn into a secret reference",
	ReasonMCPHeaderUnsupported:   "it holds an MCP header the transfer cannot take",
	ReasonCredentialEndpointPort: "it holds a credential for an endpoint on a port other than 443, where the sandbox " +
		"inserts no secret",
	ReasonBaselineMissing:     "the launch baseline was not recorded",
	ReasonOmittedEntryChanged: "a setting the import asks about, or a script it calls, changed since",
}

// uncoveredSecretMeaning marks a write-back refusal for a secret reference
// whose declaration does not reach the endpoint, which the session need not
// have changed.
const uncoveredSecretMeaning = "it references a secret whose `host` does not cover the endpoint"

// userDirPlaceholder stands in a fix for the agent's user config directory.
const userDirPlaceholder = "%DIR%"

const (
	fixUserConfig = "set the settings you need in your user config's `" + userDirPlaceholder + "/` directory"
	fixCredential = "remove the credential and declare it as a secret in `env.secret.yaml`"
)

// reasonFixes is what clears each refusal, as an imperative clause.
//
//nolint:gosec // G101: refusal texts, not credentials
var reasonFixes = map[TransferReason]string{
	ReasonHarnessUnsupported:     fixUserConfig,
	ReasonUnsupportedFormat:      fixUserConfig,
	ReasonUnsupportedFile:        fixUserConfig,
	ReasonInvalidSyntax:          "fix its syntax",
	ReasonAmbiguousDocument:      "remove the duplicate or ambiguous construct",
	ReasonLimitExceeded:          "make it smaller or less deeply nested",
	ReasonSplitMCPServer:         "declare each server in one file",
	ReasonExcludedPath:           fixCredential,
	ReasonCredentialUnclassified: fixCredential,
	ReasonMCPHeaderUnsupported:   "remove or correct the header",
	ReasonCredentialEndpointPort: "use an endpoint on port 443, or remove the credential",
	ReasonCredentialConflict: "keep one credential per provider and per secret name, and make that secret's " +
		"`host` and `header_fields` in `env.secret.yaml` cover its use",
	ReasonDependencyMissing:     "declare the secret in `env.secret.yaml`",
	ReasonUnauthorizedReference: "remove the reference, or move the value into a secret (`env.secret.yaml`)",
	ReasonUnsupportedPath: "remove it, or set it in your user config's `" + userDirPlaceholder +
		"/` directory",
	ReasonValueOutsideDomain:  "change or remove the value",
	ReasonOmittedEntryChanged: "leave the config unchanged while the import asks",
	ReasonWriteBackChanged: "undo that change, or make it yourself: set a new value in the project's " +
		"`.agents-sandbox/" + userDirPlaceholder + "/` directory, or delete a removed setting from the " +
		"agents-sandbox config that sets it",
	ReasonBaselineMissing: "resolve the problem shown in the launch or provisioning warning before starting the agent again with learn mode",
}

// userConfigDir is the name of the agent's directory in the user config.
func userConfigDir(agentName string) string {
	if profile, ok := agent.Lookup(agentName); ok {
		return profile.ConfigDirName()
	}
	return agentName
}

func reasonFix(reason TransferReason, agentName string) string {
	return strings.ReplaceAll(reasonFixes[reason], userDirPlaceholder, userConfigDir(agentName))
}

// seedNextStep is reasonFix as the sentence ending a seed refusal. Settings
// made in the user config need no new import.
func seedNextStep(reason TransferReason, agentName string) string {
	fix := reasonFix(reason, agentName)
	sentence := strings.ToUpper(fix[:1]) + fix[1:]
	if strings.Contains(reasonFixes[reason], userDirPlaceholder) {
		return " " + sentence + "."
	}
	return " " + sentence + ", then import again."
}

func headerLimitNextStep(refusal TransferRefusal) string {
	if !strings.Contains(refusal.Meaning, "`header_fields` must") {
		return ""
	}
	if strings.Contains(refusal.Meaning, "must be removed") {
		return "Remove `header_fields` from the existing secret in `env.secret.yaml`"
	}
	return "Update the existing secret's `header_fields` in `env.secret.yaml` to cover the required " +
		"headers, or remove `header_fields`"
}

// Explanation is the one-line meaning of the refusal: its own, else its
// reason's.
func (r TransferRefusal) Explanation() string {
	if r.Meaning != "" {
		return r.Meaning
	}
	return ReasonMeaning(r.Reason)
}

// Highest returns the refusal whose reason ranks highest, the first of its
// rank in document order.
func Highest(refusals []TransferRefusal) (TransferRefusal, bool) {
	if len(refusals) == 0 {
		return TransferRefusal{}, false
	}
	return slices.MinFunc(refusals, func(a, b TransferRefusal) int {
		return refusalRank[a.Reason] - refusalRank[b.Reason]
	}), true
}

// Render states why file was not transferred, leading with its highest
// refusal and showing up to four additional path-specific refusals. It
// receives only rendered locations, never a raw key or value.
func Render(file, agentName string, direction Direction, refusals []TransferRefusal) string {
	refusal, ok := Highest(refusals)
	if !ok {
		return ""
	}
	primary := renderPrimaryRefusal(file, agentName, direction, refusal, refusals)
	seen := map[string]bool{refusalDetail(refusal): true}
	var details []string
	for _, other := range refusals {
		if len(other.Location) == 0 {
			continue
		}
		detail := refusalDetail(other)
		if seen[detail] {
			continue
		}
		if len(details) == 4 {
			details = append(details, "further paths omitted")
			break
		}
		seen[detail] = true
		details = append(details, detail)
	}
	if len(details) == 0 {
		return primary
	}
	return primary + " Other refusals: " + strings.Join(details, "; ") + "."
}

func refusalDetail(refusal TransferRefusal) string {
	if refusal.Collision != nil && refusal.Reason == ReasonExcludedPath {
		return collisionClause(refusal)
	}
	return refusal.Explanation() + locationClause(refusal.Location)
}

// collisionClause names the colliding setting's occurrence and the credential
// it matches, without printing the value.
func collisionClause(refusal TransferRefusal) string {
	collision := refusal.Collision
	occurrence := "value"
	if collision.Member {
		occurrence = "member name"
	}
	return "the " + occurrence + " at `" + strings.Join(refusal.Location, ".") +
		"` has the same value as the credential at `" + strings.Join(collision.SourcePath, ".") +
		"` in `" + termio.EscapeControl(collision.SourceFile) + "`"
}

func renderPrimaryRefusal(
	file, agentName string, direction Direction, refusal TransferRefusal, all []TransferRefusal,
) string {
	if direction == TransferWriteBack {
		return renderWriteBack(file, agentName, refusal)
	}
	at := locationClause(refusal.Location)
	unchanged := " Your host file is unchanged."
	switch refusal.Reason {
	case ReasonHarnessUnsupported:
		return "Did not copy `" + file + "`: automatic config transfer is not available for " + agentName + "." +
			seedNextStep(refusal.Reason, agentName)
	case ReasonUnsupportedPath:
		first := ""
		if len(refusal.Location) > 0 {
			first = " (first: `" + strings.Join(refusal.Location, ".") + "`)"
		}
		return "Did not copy `" + file + "` into this repo's agent config: it holds settings outside the " +
			"reviewed transfer policy" + first + "." + unchanged + " Copy the settings you need into your user " +
			"config's `" + userConfigDir(agentName) + "/` directory, or " + howToAllow(all)
	case ReasonExcludedPath, ReasonCredentialUnclassified:
		next := "Remove it from the config and declare it there, then import again."
		if refusal.Reason == ReasonExcludedPath {
			next = "Remove the setting from the config, then import again; a secret reference in its place is " +
				"not taken either."
		}
		if refusal.Reason == ReasonExcludedPath && refusal.Collision != nil {
			return "Did not copy `" + termio.EscapeControl(file) + "`: " + collisionClause(refusal) +
				". Credentials reach the VM only as secrets (`env.secret.yaml`), and no path pattern can admit it. " +
				next + unchanged
		}
		return "Did not copy `" + file + "`: it holds a credential" + at + ". Credentials reach the VM only as " +
			"secrets (`env.secret.yaml`), and no path pattern can admit it. " + next + unchanged
	case ReasonMCPHeaderUnsupported:
		return "Did not copy `" + file + "`: an MCP header" + at + " cannot be taken. A credential header is " +
			"stored as a secret only for an https remote server with a plain host and a single token, optionally " +
			"after `Bearer`, `Basic`, or `Token`; cookies, `Host`, `Proxy-Authorization`, and a name that is no " +
			"HTTP token are never copied. Remove or correct the header; for a credential header on such a server, " +
			"you can also declare the token in `env.secret.yaml` with its `host` and `header_fields` and " +
			"reference it as `{env:NAME}`." + unchanged
	case ReasonCredentialEndpointPort:
		return "Did not copy `" + file + "`: the credential" + at + " is for an endpoint on a port other than 443. " +
			"The sandbox inserts secrets only into HTTPS requests on port 443, so it would never authenticate " +
			"there. Use an endpoint on port 443, or remove the credential." + unchanged
	case ReasonSplitMCPServer:
		return "Did not copy `" + file + "`: " + reasonMeanings[ReasonSplitMCPServer] +
			"; declare each server in one file." + unchanged
	case ReasonDependencyMissing:
		if lacks := refusal.Lacks; lacks != nil {
			return "Did not copy `" + file + "`: `" + strings.Join(refusal.Location, ".") + "` names the environment " +
				"variable `" + lacks.EnvVar + "`, which the sandbox does not have. Declare it as a secret for the host `" +
				lacks.Host + "` in `env.secret.yaml` and import again." + unchanged
		}
		if nextStep := headerLimitNextStep(refusal); nextStep != "" {
			return "Did not copy `" + file + "`: " + refusalDetail(refusal) + ". " + nextStep + ", then import again." +
				unchanged
		}
	case ReasonUnsupportedFormat, ReasonInvalidSyntax, ReasonAmbiguousDocument, ReasonUnsupportedFile,
		ReasonValueOutsideDomain, ReasonCredentialConflict, ReasonWriteBackChanged,
		ReasonOmittedEntryChanged,
		ReasonBaselineMissing, ReasonLimitExceeded:
	case ReasonUnauthorizedReference:
		return "Did not copy `" + file + "`: it uses a reference (`{env:…}`, `{file:…}`, or `${…}`)" + at +
			" that the transfer policy does not authorize. Remove it, or move the value into a secret " +
			"(`env.secret.yaml`)." + unchanged
	}
	return "Did not copy `" + file + "`: " + refusalDetail(refusal) + "." + seedNextStep(refusal.Reason, agentName) +
		unchanged
}

// questionsNeedNoOtherRefusal explains why a terminal import may not have asked.
const questionsNeedNoOtherRefusal = "They are asked once nothing else refuses the import."

// howToAllow says how to import the unsupported paths among refusals.
func howToAllow(refusals []TransferRefusal) string {
	var perImport, byPattern bool
	for _, refusal := range refusals {
		if refusal.Reason == ReasonUnsupportedPath {
			consented := ConsentedPerImport(refusal.Location)
			perImport, byPattern = perImport || consented, byPattern || !consented
		}
	}
	switch {
	case !perImport:
		return "allow the paths with `learn.safe-key-patterns`."
	case !byPattern:
		return "import in a terminal and answer the questions about them; a saved pattern does not import them. " +
			questionsNeedNoOtherRefusal
	default:
		return "allow the paths with `learn.safe-key-patterns`, except `hooks`, `plugin` and `plugins`: import in a " +
			"terminal and answer the questions about those; a saved pattern does not import them. " + questionsNeedNoOtherRefusal
	}
}

// renderWriteBack states why the managed file was not updated and how to
// unblock it. It never suggests a path pattern: the tier is a seed-time offer.
func renderWriteBack(file, agentName string, refusal TransferRefusal) string {
	if refusal.Reason == ReasonExcludedPath && refusal.Collision != nil {
		return "Did not update the managed `" + termio.EscapeControl(file) + "`: " + collisionClause(refusal) +
			". It stays as it was. To unblock it, " + reasonFix(refusal.Reason, agentName) + "."
	}
	if refusal.Reason == ReasonMCPHeaderUnsupported {
		return "Did not update the managed `" + file + "`: an MCP header" + locationClause(refusal.Location) +
			" no longer holds the declared secret reference, or is a header the transfer cannot take. Restore " +
			"the reference (`${NAME}` or `{env:NAME}` of a scoped secret) or remove the header. It stays as it was."
	}
	if refusal.Reason == ReasonDependencyMissing {
		if nextStep := headerLimitNextStep(refusal); nextStep != "" {
			return "Did not update the managed `" + file + "`: " + refusalDetail(refusal) + ". It stays as it was. " +
				"To unblock it, " + nextStep + "."
		}
	}
	if refusal.Meaning == uncoveredSecretMeaning {
		return "Did not update the managed `" + file + "`: " + refusalDetail(refusal) + ". It stays as it was. " +
			"To unblock it, point the endpoint back to a host the secret covers, or, if you trust the new one, " +
			"add it to that secret's `host` in `env.secret.yaml`."
	}
	return "Did not update the managed `" + file + "`: " + refusalDetail(refusal) + ". It stays as it was. " +
		"To unblock it, " + reasonFix(refusal.Reason, agentName) + "."
}

// RenderBaseline states a baseline condition once per harness. It carries no
// file and no location: the baseline is session-level.
func RenderBaseline(agentName string, reason TransferReason) string {
	switch reason {
	case ReasonBaselineMissing:
		return "Did not update " + agentName + "'s managed config: the launch baseline was not recorded, so no " +
			"new managed version is installed. Resolve the problem shown in the launch or provisioning warning before " +
			"starting " + agentName + " again with learn mode."
	case ReasonHarnessUnsupported, ReasonUnsupportedFormat, ReasonInvalidSyntax, ReasonAmbiguousDocument,
		ReasonSplitMCPServer,
		ReasonUnsupportedFile, ReasonUnsupportedPath, ReasonExcludedPath, ReasonValueOutsideDomain,
		ReasonCredentialUnclassified, ReasonMCPHeaderUnsupported, ReasonCredentialConflict, ReasonDependencyMissing,
		ReasonUnauthorizedReference, ReasonWriteBackChanged, ReasonLimitExceeded,
		ReasonOmittedEntryChanged, ReasonCredentialEndpointPort:
	}
	return ""
}

// RenderUnitRefusal explains a unit overlap using only the policy's static path
// segments. Other refusals keep the file and reason form used for diagnostics.
func RenderUnitRefusal(refusal UnitRefusal) string {
	if refusal.ConflictingFile == "" {
		return refusal.File + ": " + string(refusal.Refusal.Reason)
	}
	setting := "the setting"
	if len(refusal.Refusal.Location) > 0 {
		setting += " under `" + strings.Join(refusal.Refusal.Location, ".") + "`"
	}
	keepOne := "Keep it (under either spelling) in only one of the config files, then start a new learning session to " +
		"record a baseline."
	if refusal.ConflictingFile == refusal.File {
		return setting + " has conflicting spellings in `" + refusal.File + "`. " + keepOne
	}
	return setting + " is set in more than one config file: `" + refusal.ConflictingFile + "` and `" + refusal.File +
		"`. " + keepOne
}

// locationClause renders " (at `a.<key 1>`)", or nothing for no location.
func locationClause(location []string) string {
	if len(location) == 0 {
		return ""
	}
	return " (at `" + strings.Join(location, ".") + "`)"
}
