package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|CompareNone)$ RETURN_ZERO reason="allow() is the zero Decision and CompareNone the zero CompareMode, so RETURN_ZERO compiles to the identical value"

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer/versions"
)

const (
	claudeCodePolicyName = "claude-code"
	// claudeCodeAPIHost is where claude-code sends its credentials unless a
	// base URL says otherwise; the policy admits no other base URL.
	claudeCodeAPIHost  = "api.anthropic.com"
	claudeHTTPSScheme  = "https"
	claudeCodeProvider = "anthropic"

	keyEnv = "env"
	//nolint:gosec // G101: an env-var name, not a credential
	keyAnthropicAPIKey = "ANTHROPIC_API_KEY"
	//nolint:gosec // G101: an env-var name, not a credential
	keyAnthropicAuthToken   = "ANTHROPIC_AUTH_TOKEN"
	keyAnthropicBaseURL     = "ANTHROPIC_BASE_URL"
	keyAnthropicCustomHeads = "ANTHROPIC_CUSTOM_HEADERS"
	keyDefaultMode          = "defaultMode"
	keyStatusLine           = "statusLine"
	keySubagentStatusLine   = "subagentStatusLine"
	keyFileSuggestion       = "fileSuggestion"
	claudePermissionAllow   = "allow"
	claudePermissionAsk     = "ask"
	claudePermissionDeny    = "deny"
	claudeDefaultMode       = "default"
	claudeStrictDefaultMode = "plan"
	claudeDontAskMode       = "dontAsk"
	claudeAutoMode          = "auto"
	claudeBypassMode        = "bypassPermissions"
	claudeSettingsSchema    = "https://json.schemastore.org/claude-code-settings.json"
	keySchema               = "$schema"
	maxPermissionRuneCount  = 200
	maxClaudeCleanupDays    = 3650
	minClaudeCompactWindow  = 100_000
	claudeAutoCompactWindow = "auto"
	keyHeadersHelper        = "headersHelper"
	keyModelSettings        = "modelSettings"
	keyEffortLevel          = "effortLevel"
	keyProcessWrapper       = "processWrapper"
	claudeAPIKeyHeader      = "x-api-key"
	claudeAuthTokenHeader   = "authorization"
	// claudeMCPServersNotReadMeaning is the reason the import leaves the
	// mcpServers table out: claude-code reads its MCP servers from its state
	// file, not from settings.json.
	claudeMCPServersNotReadMeaning = "claude-code does not read servers from settings.json"
	// claudeMCPProjectionUnchosenMeaning is why an import without a terminal
	// leaves the projected state-file servers out: they can be taken over only
	// in the import summary, which needs a terminal.
	claudeMCPProjectionUnchosenMeaning = "needs your decision in the import summary, and without a terminal " +
		"nothing is asked"
	claudeMCPProjectionFile = ".claude.json"
	claudeMCPManagedFile    = "mcp.json"
	keyArgs                 = "args"
	keyURL                  = "url"
)

// claudeMCPAllowedTypes are the MCP server types claude-code documents.
var claudeMCPAllowedTypes = []string{"stdio", schemeHTTP, "streamable-http", "sse", "ws"}

// claudeMCPMembers are the members of an MCP server entry the import admits.
var claudeMCPMembers = []string{hookType, keyCommand, keyArgs, keyEnv, keyURL, keyHeaders}

var (
	// claudeSecretRun is an assignment followed by a long token, which a
	// permission rule has no reason to carry.
	claudeSecretRun = regexp.MustCompile(`=\s*['"]?[A-Za-z0-9/+_-]{20,}`)
	claudeThemeName = regexp.MustCompile(`^[a-z][a-z-]{1,30}$`)
	// claudeDefaultModes are the permission modes a config may carry.
	claudeDefaultModes = []string{
		claudeDefaultMode, "acceptEdits", claudeStrictDefaultMode, claudeDontAskMode,
		claudeAutoMode, claudeBypassMode,
	}
	// claudeOmittableTopLevel are the top-level entries that run a command for a
	// credential; the policy refuses them and the seed may leave them out.
	claudeOmittableTopLevel = []string{
		"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "gcpAuthRefresh",
		"otelHeadersHelper", "customHeadersHelper", "proxyAuthHelper",
	}
	// claudeUnreviewedTopLevel are the top-level entries that run commands or
	// start servers; the user tier may authorize them, and the seed may leave them out.
	claudeUnreviewedTopLevel = []string{keyHooks, keyStatusLine, keySubagentStatusLine, keyFileSuggestion}
	claudeMCPServers         = "mcpServers"
	// claudeMarketplaces are the two spellings of the registered plugin
	// marketplaces.
	claudeMarketplaces = []string{"extraKnownMarketplaces", "additionalMarketplaces"}
	// claudeEffortLevels are the levels `/effort` saves.
	claudeEffortLevels = []string{"low", "medium", "high", "xhigh"}
	// claudeSwitches are the on/off preferences claude-code saves itself.
	claudeSwitches = []string{
		"alwaysThinkingEnabled", "autoCompactEnabled", "autoScrollEnabled", "awaySummaryEnabled",
		"fastMode", "idleCompaction", "precomputeCompactionEnabled", "prefersReducedMotion",
		"promptSuggestionEnabled", "respectGitignore", "showTurnDuration", "spinnerTipsEnabled",
		"terminalProgressBarEnabled",
	}
	// claudeNotificationChannels are the values /config's Local notifications
	// row offers.
	claudeNotificationChannels = []string{
		"auto", "terminal_bell", "iterm2", "iterm2_with_bell", "kitty", "ghostty",
		"notifications_disabled",
	}
)

// claudeCodeConfigUnit is the profile's statement of the file claude-code
// reads; the policy only decides what to do with each entry.
var claudeCodeConfigUnit = sync.OnceValue(func() agent.ConfigUnit { return configUnitOf(claudeCodePolicyName) })

// claudeCodePolicy is the reviewed strict-transfer policy for claude-code's
// ~/.claude/settings.json. It decides the seed only: the rows admit plain
// settings and turn an Anthropic key in the env table into a scoped secret.
type claudeCodePolicy struct{}

func claudeCodeTransferPolicy() TransferPolicy { return claudeCodePolicy{} }

func (claudeCodePolicy) Name() string           { return claudeCodePolicyName }
func (claudeCodePolicy) HarnessVersion() string { return versions.Reviewed["claude-code"] }

// FileSupported admits the files the profile's unit says the transfer copies,
// and the projected state-file document the seed builds for an import.
func (claudeCodePolicy) FileSupported(filePath string) bool {
	return claudeCodeConfigUnit().Reads(path.Base(filePath)) || isClaudeMCPDocument(filePath)
}

// UnitMember admits every file claude-code reads from its config directory,
// and the state file whose projected MCP servers the seed imports.
func (claudeCodePolicy) UnitMember(filePath string) bool {
	return claudeCodeConfigUnit().Reads(path.Base(filePath)) || isClaudeMCPDocument(filePath)
}

// isClaudeMCPDocument reports whether filePath names the projected claude-code
// MCP server document, either the host state file or the launcher mcp.json.
func isClaudeMCPDocument(filePath string) bool {
	switch path.Base(filePath) {
	case claudeMCPProjectionFile, claudeMCPManagedFile:
		return true
	}
	return false
}

// SpellingPairs is empty: settings.json has no second spelling of a setting.
func (claudeCodePolicy) SpellingPairs() [][2]string { return nil }

// Compare is the row's comparison of keyPath.
func (claudeCodePolicy) Compare(keyPath []string) CompareMode {
	return claudeCodeTable.compareMode(keyPath)
}

// Consent is the consent a write-back addition at keyPath needs.
func (claudeCodePolicy) Consent(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	return claudeCodeTable.consentFor(claudeCodeTable.receiver, keyPath, node, ctx)
}

func (claudeCodePolicy) Dependencies([]string) [][]string { return nil }

// UnitFiles lists the files claude-code reads: settings.json.
func (claudeCodePolicy) UnitFiles() []string { return claudeCodeConfigUnit().HomePaths() }

// ManagedFile is the file the launcher merges its config into.
func (claudeCodePolicy) ManagedFile() string { return claudeCodeConfigUnit().ManagedPath() }

// ProviderEntry is nil: claude-code has no provider entries.
func (claudeCodePolicy) ProviderEntry(string) []string { return nil }

// StaticSegment reports whether a row spells the last segment of keyPath.
func (claudeCodePolicy) StaticSegment(keyPath []string) bool {
	return claudeCodeTable.staticSegment(keyPath)
}

// Decides finds the first row that decides keyPath; a path no row matches is
// unreviewed. The projected state-file MCP document has its own decisions, so
// the settings.json mcpServers table stays unread.
func (claudeCodePolicy) Decides(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if ctx != nil && isClaudeMCPDocument(ctx.Path) {
		return claudeMCPProjectionDecision(keyPath, node, ctx)
	}
	return claudeCodeTable.decide(keyPath, node, ctx)
}

// sandboxReference keeps the variables a projected MCP server's env table
// names out of the secret dependencies: they resolve from the sandbox's own
// environment.
func (claudeCodePolicy) sandboxReference(keyPath []string, _ string) bool {
	return len(keyPath) >= 4 && keyPath[0] == claudeMCPServers && keyPath[2] == keyEnv
}

// claudeCodeRows is the reviewed claude-code policy: plain settings, the
// permission lists, and the Anthropic credentials of the env table. The
// commands claude-code runs (hooks, status line, credential helpers) and the
// custom auth headers are refused or left to the user tier.
var claudeCodeRows = []policyRow{
	row(inSetRow([]string{claudeSettingsSchema}), named(keySchema)).saved().having(harmless),
	row(valueRow(modelNameDecision), named("model")).saved().having(harmless),
	row(matchingRow(claudeThemeName), named("theme")).saved().having(harmless),
	row(boolRow, named("includeCoAuthoredBy", "verbose")).saved().having(harmless),
	row(numberRow(0, maxClaudeCleanupDays, true), named("cleanupPeriodDays")).saved().having(harmless),

	// What claude-code saves itself (/config, /effort, /autocompact, /tui). A
	// value outside the reviewed ones is left to the user, so that it never
	// blocks a save.
	row(reviewedSwitchRow, named(claudeSwitches...)).saved().having(harmless),
	row(reviewedScalarRow(configdecode.TransferString, "normal", "vim"), named("editorMode")).saved().having(harmless),
	row(reviewedScalarRow(configdecode.TransferString, "default", "fullscreen"), named("tui")).saved().having(harmless),
	row(
		reviewedScalarRow(configdecode.TransferString, claudeEffortLevels...),
		named(keyEffortLevel),
	).saved().
		having(harmless),
	row(reviewedObjectRow, named(keyModelSettings)).saved().having(harmless),
	row(reviewedObjectRow, named(keyModelSettings), matching(isClaudeModelName)).saved().having(harmless),
	row(
		reviewedScalarRow(configdecode.TransferString, claudeEffortLevels...),
		named(keyModelSettings), matching(isClaudeModelName), named(keyEffortLevel),
	).saved().having(harmless),
	row(
		valueRow(claudeCompactWindowDecision),
		named(keyModelSettings), matching(isClaudeModelName), named("autoCompactWindow"),
	).saved().having(harmless),
	row(
		reviewedScalarRow(configdecode.TransferString, claudeNotificationChannels...),
		named("preferredNotifChannel"),
	).saved().having(harmless),

	row(objectRow, named("permissions")).saved().having(harmless),
	row(wordRow(claudeDefaultModes...), named("permissions"), named(keyDefaultMode)).saved().
		comparing(CompareHeld).consenting(claudeDefaultModeConsent).
		havingWordValues(claudeDefaultModeEffects, undecided),
	// A rule the session adds to allow widens what the agent may do without
	// asking, so it needs consent; a rule added to ask or deny only narrows it,
	// and the baseline's rules there must stay.
	rowAndBelow(pathRow(claudePermissionRuleDecision), named("permissions"), named(claudePermissionAllow)).saved().
		comparing(CompareElements).consenting(claudeAllowRuleConsent).
		having(loosensByChoice("the agent does this without asking")),
	rowAndBelow(
		pathRow(claudePermissionRuleDecision),
		named("permissions"),
		named(claudePermissionAsk, claudePermissionDeny),
	).saved().
		comparing(CompareAppend).having(restricts("restricts the agent")),

	row(valueRow(claudeEnvTableDecision), named(keyEnv)).saved().having(harmless),
	// A key left without its base URL would be scoped to Anthropic's host.
	row(pathRow(claudeAPIKeyDecision), named(keyEnv), named(keyAnthropicAPIKey)).
		comparingExactly().consenting(claudeNewProviderConsent).having(harmless).asJointPart(),
	row(pathRow(claudeAuthTokenDecision), named(keyEnv), named(keyAnthropicAuthToken)).
		comparingExactly().consenting(claudeNewProviderConsent).having(harmless).asJointPart(),
	row(valueRow(claudeBaseURLDecision), named(keyEnv), named(keyAnthropicBaseURL)).
		comparingEndpoint().consenting(claudeNewProviderConsent).
		havingEffect(endpointEffect(claudeProvider, rootBasePath)).asJointPart(),
	row(excluded, named(keyEnv), named(keyAnthropicCustomHeads)).leftOut(),

	rowAndBelow(credentialHelper, named(claudeOmittableTopLevel...)).leftOut(),
	rowAndBelow(credentialHelper, named(keyProcessWrapper)).leftOut().
		having(runsProgram("runs a program")),
	rowAndBelow(credentialHelper, named(claudeMCPServers), anyKey, named(keyHeadersHelper)).leftOut(),
	rowAndBelow(
		credentialHelper,
		named(claudeMarketplaces...),
		anyKey,
		named("source"),
		named(keyHeadersHelper),
	).leftOut(),
	// The plugins an inline marketplace declares are a list, whose members share
	// its path.
	rowAndBelow(
		credentialHelper,
		named(claudeMarketplaces...), anyKey, named("source"), named("plugins"), named(keyHeadersHelper),
	).leftOut(),
	unreviewedRowAndBelow(named(keyStatusLine)).having(runsShellCommand("runs a program").withScript()),
	unreviewedRowAndBelow(named(keySubagentStatusLine, keyFileSuggestion)).having(runsShellCommand("runs a program")),
	unreviewedRowAndBelow(named(claudeUnreviewedTopLevel...)).having(runsProgram("runs a program")),
	row(pathRow(claudeMCPServersNotRead), named(claudeMCPServers)).uncompared(),
	unreviewedRow(named(claudeMCPServers), anyKey).asMCPServer(mcpServerEffect),
	unreviewedRowAndBelow(named(claudeMCPServers), anyKey),
}

// reviewedSwitchRow admits an on/off value and leaves any other to the user
// tier.
var reviewedSwitchRow = reviewedScalarRow(configdecode.TransferBool, jsonTrue, jsonFalse)

// reviewedObjectRow admits a table and leaves any other value to the user tier.
var reviewedObjectRow = valueRow(func(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferObject {
		return allow()
	}
	return unreviewed()
})

// isClaudeModelName reports whether name is a model name claude-code keys its
// per-model settings by.
func isClaudeModelName(name string) bool {
	return modelName.MatchString(name) && !opaqueModelName.MatchString(name)
}

// claudeCompactWindowDecision admits a token count or "auto" as the window of
// one model.
func claudeCompactWindowDecision(node *configdecode.TransferValue) Decision {
	// No other kind of value has this scalar.
	if node.Scalar == claudeAutoCompactWindow ||
		numberIn(node, minClaudeCompactWindow, maxModelLimit, true).Disposition == Allow {
		return allow()
	}
	return unreviewed()
}

// claudeProvider is the provider claude-code's one endpoint belongs to.
func claudeProvider([]string) string { return claudeCodeProvider }

// claudeProviderIsNew reports whether the baseline and the current launch
// config hold neither a key, a token nor a base URL.
func claudeProviderIsNew(baseline EffectFingerprint, current *configdecode.TransferDocument) bool {
	for _, name := range []string{keyAnthropicAPIKey, keyAnthropicAuthToken, keyAnthropicBaseURL} {
		path := []string{keyEnv, name}
		if baseline.Holds(path) || lookupMember(current, path...) != nil {
			return false
		}
	}
	return true
}

// claudeProviderCredentialPresent reports whether document sets a non-empty key
// or token. A base URL alone is no new provider.
func claudeProviderCredentialPresent(document *configdecode.TransferDocument) bool {
	return slices.ContainsFunc(
		[]string{keyAnthropicAPIKey, keyAnthropicAuthToken},
		func(name string) bool {
			value := lookupMember(document, keyEnv, name)
			return value != nil && value.Kind == configdecode.TransferString && value.Scalar != ""
		},
	)
}

func claudeConsentContext(ctx *PolicyContext) bool {
	return ctx != nil && claudeProviderIsNew(ctx.Baseline, ctx.Current) &&
		claudeProviderCredentialPresent(ctx.Document)
}

// claudeNewProviderConsent is the consent a new provider's setting needs: a
// provider consent for its endpoint, an API-key consent for its key or token.
func claudeNewProviderConsent(
	_ opencode2Policy, keyPath []string, _ *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if !claudeConsentContext(ctx) {
		return Consent{}, false
	}
	host, ok := claudeKeyHost(ctx.Document)
	if !ok {
		return Consent{}, false
	}
	kind := ConsentAPIKey
	if keyPath[1] == keyAnthropicBaseURL {
		kind = ConsentProvider
	}
	return Consent{
		Kind: kind, Provider: claudeCodeProvider, Host: host, EnvVar: "", Integration: "",
	}, true
}

// writeBackRefusal refuses a claude-code save holding both an API key and an
// auth token.
func (claudeCodePolicy) writeBackRefusal(document *configdecode.TransferDocument) *TransferRefusal {
	key := lookupMember(document, keyEnv, keyAnthropicAPIKey)
	token := lookupMember(document, keyEnv, keyAnthropicAuthToken)
	if key == nil || token == nil || key.Kind != configdecode.TransferString ||
		token.Kind != configdecode.TransferString ||
		key.Scalar == "" ||
		token.Scalar == "" {
		return nil
	}
	refusal := FileRefusal(ReasonCredentialConflict)
	refusal.Meaning = "claude-code takes one credential, not both an API key and an auth token"
	return &refusal
}

// claudeDefaultModeEffects judges a mode against claude-code's own default,
// which is auto in a terminal (since v2.1.283) and Manual where auto is not
// available.
var claudeDefaultModeEffects = func() map[string]settingEffect {
	const without = "auto mode, or asking where auto mode is not available"
	return map[string]settingEffect{
		claudeDefaultMode:       restricts("the agent asks before it edits files or runs commands").otherwise(without),
		claudeStrictDefaultMode: restricts("the agent plans before it changes anything").otherwise(without),
		claudeDontAskMode:       restricts("whatever would ask is denied").otherwise(without),
		"acceptEdits":           loosensByChoice("the agent edits files without asking").otherwise(without),
		claudeAutoMode:          loosens("the agent hardly ever asks").otherwise(without),
		claudeBypassMode:        loosens("the agent hardly ever asks").otherwise(without),
	}
}()

// importOnlySettings names the permission modes that only the choice of an
// import brings in.
func (claudeCodePolicy) importOnlySettings(document *configdecode.TransferDocument) [][]string {
	keyPath := []string{keyPermissions, keyDefaultMode}
	mode := lookupMember(document, keyPath...)
	if mode == nil || mode.Scalar != claudeAutoMode && mode.Scalar != claudeBypassMode {
		return nil
	}
	return [][]string{keyPath}
}

func rootBasePath(urlPath string) bool { return urlPath == "" }

// claudeAllowRuleConsent is the consent a rule added to the allow list needs.
func claudeAllowRuleConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if node.Kind != configdecode.TransferString {
		return Consent{}, false
	}
	return Consent{Kind: ConsentPermission, Provider: "", Host: "", EnvVar: "", Integration: node.Scalar}, true
}

// claudeDefaultModeConsent is the consent any default mode that asks less than
// plan needs.
func claudeDefaultModeConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if node.Kind != configdecode.TransferString || node.Scalar == claudeStrictDefaultMode {
		return Consent{}, false
	}
	return Consent{Kind: ConsentPermissionMode, Provider: "", Host: "", EnvVar: "", Integration: node.Scalar}, true
}

// claudeEnvTableDecision admits the env table as a container whose entries the
// rows below decide one by one, so the table-wide shape rule that refuses a
// table holding a key does not apply.
func claudeEnvTableDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferObject {
		return refuse(ReasonValueOutsideDomain)
	}
	return Decision{Disposition: Allow, Reason: "", Binding: nil, ChildrenDecided: true}
}

// NotRead reports a refusal of an entry an import may leave out without asking:
// one the harness does not read from the file, or one only the import summary's
// choice can take over when no terminal can ask.
func (r TransferRefusal) NotRead() bool {
	return r.Meaning == claudeMCPServersNotReadMeaning || r.Meaning == claudeMCPProjectionUnchosenMeaning
}

// claudeMCPServersNotRead decides the mcpServers table itself. The seed
// refuses it: claude-code does not read servers from settings.json, so the
// import lists the table's servers as not imported instead of offering them.
// The write-back leaves it to the user tier like any other unreviewed setting,
// with the same pattern and baseline checks.
func claudeMCPServersNotRead(_ []string, _ *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if ctx.Direction == TransferWriteBack {
		return unreviewed()
	}
	decision := refuse(ReasonValueOutsideDomain)
	decision.Meaning = claudeMCPServersNotReadMeaning
	return decision
}

// claudeMCPProjectionDecision decides the projected state-file document:
// only an mcpServers table whose members are admitted MCP server entries.
func claudeMCPProjectionDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(keyPath) == 0 {
		return allow()
	}
	if keyPath[0] != claudeMCPServers {
		return refuse(ReasonUnsupportedPath)
	}
	switch len(keyPath) {
	case 1:
		if node.Kind != configdecode.TransferObject {
			return refuse(ReasonValueOutsideDomain)
		}
		decision := allow()
		decision.ChildrenDecided = true
		return decision
	case 2:
		if ctx.Unattended {
			return claudeMCPRefuse(ReasonValueOutsideDomain, claudeMCPProjectionUnchosenMeaning)
		}
		return claudeMCPServerEntryDecision(node)
	default:
		return claudeMCPServerMemberDecision(keyPath, node, ctx)
	}
}

// claudeMCPServerEntryDecision decides one projected MCP server's entry: only
// the admitted members, as a table with a command or a url.
func claudeMCPServerEntryDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferObject {
		return claudeMCPRefuse(ReasonValueOutsideDomain, "is not a server table")
	}
	for _, member := range node.Members {
		if slices.Contains(claudeMCPMembers, member.Key) {
			continue
		}
		meaning := "has a member agents-sandbox does not import"
		if PrintableName(member.Key) {
			meaning = fmt.Sprintf("has a member agents-sandbox does not import: `%s`", member.Key)
		}
		return claudeMCPRefuse(ReasonValueOutsideDomain, meaning)
	}
	if lookupChild(node, keyCommand) == nil && lookupChild(node, keyURL) == nil {
		return claudeMCPRefuse(ReasonValueOutsideDomain, "has neither a `command` nor a `url`")
	}
	decision := allow()
	decision.ChildrenDecided = true
	return decision
}

// claudeMCPServerMemberDecision decides one member of a projected MCP server.
func claudeMCPServerMemberDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	switch keyPath[2] {
	case hookType:
		return claudeMCPTypeDecision(node)
	case keyCommand:
		return claudeMCPCommandDecision(node)
	case keyArgs:
		return claudeMCPArgsDecision(keyPath, node, ctx)
	case keyEnv:
		return claudeMCPEnvDecision(keyPath, node)
	case keyHeaders:
		return claudeMCPHeadersDecision(keyPath, node, ctx)
	case keyURL:
		return claudeMCPURLDecision(node)
	default:
		return refuse(ReasonUnsupportedPath)
	}
}

func claudeMCPTypeDecision(node *configdecode.TransferValue) Decision {
	if !slices.Contains(claudeMCPAllowedTypes, node.Scalar) {
		return claudeMCPRefuse(ReasonValueOutsideDomain, "has a type agents-sandbox does not import")
	}
	return claudeMCPAllow()
}

func claudeMCPCommandDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferString || node.Scalar == "" {
		return refuse(ReasonValueOutsideDomain)
	}
	if meaning, isReference := claudeMCPReferenceMeaning(keyCommand, node.Scalar); isReference {
		return claudeMCPRefuse(ReasonUnauthorizedReference, meaning)
	}
	if claudeMCPTextCredential(node.Scalar) {
		return claudeMCPCredentialRefusal(keyCommand)
	}
	return claudeMCPAllow()
}

func claudeMCPURLDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferString {
		return refuse(ReasonValueOutsideDomain)
	}
	if meaning, isReference := claudeMCPReferenceMeaning(keyURL, node.Scalar); isReference {
		return claudeMCPRefuse(ReasonUnauthorizedReference, meaning)
	}
	if strings.Contains(node.Scalar, "$") {
		return claudeMCPRefuse(ReasonUnauthorizedReference,
			"uses `$` expansion in `url`, which is not imported")
	}
	if claudeMCPTextCredential(node.Scalar) {
		return claudeMCPCredentialRefusal(keyURL)
	}
	if _, ok := remoteMCPHost(node); !ok {
		return claudeMCPRefuse(ReasonValueOutsideDomain,
			"has a `url` that is not an https URL with a literal DNS host and no userinfo, query or fragment")
	}
	return claudeMCPAllow()
}

// claudeMCPArgsDecision decides a projected server's args list and each of its
// string elements.
func claudeMCPArgsDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if node.Kind == configdecode.TransferString {
		if lookupMember(ctx.Document, keyPath...) == node {
			return refuse(ReasonValueOutsideDomain)
		}
		return claudeMCPArgDecision(node.Scalar)
	}
	if node.Kind != configdecode.TransferArray {
		return refuse(ReasonValueOutsideDomain)
	}
	var arguments []any
	for _, element := range node.Elements {
		if element.Kind != configdecode.TransferString {
			return refuse(ReasonValueOutsideDomain)
		}
		if decision := claudeMCPArgDecision(element.Scalar); decision.Disposition != Allow {
			return decision
		}
		arguments = append(arguments, element.Scalar)
	}
	if secretshape.ArgumentsLeakValue(arguments) {
		return claudeMCPCredentialRefusal(keyArgs)
	}
	return claudeMCPAllow()
}

func claudeMCPArgDecision(value string) Decision {
	if meaning, isReference := claudeMCPReferenceMeaning(keyArgs, value); isReference {
		return claudeMCPRefuse(ReasonUnauthorizedReference, meaning)
	}
	if claudeMCPTextCredential(value) {
		return claudeMCPCredentialRefusal(keyArgs)
	}
	return claudeMCPAllow()
}

// claudeMCPEnvDecision decides a projected server's env table and each entry:
// a ${NAME} reference stays when its literal remainder holds no credential,
// resolving from the sandbox environment; a literal credential or another
// reference leaves the server out.
func claudeMCPEnvDecision(keyPath []string, node *configdecode.TransferValue) Decision {
	if len(keyPath) == 3 {
		if node.Kind != configdecode.TransferObject {
			return refuse(ReasonValueOutsideDomain)
		}
		for _, member := range node.Members {
			if member.Value.Kind != configdecode.TransferString {
				return refuse(ReasonValueOutsideDomain)
			}
		}
		return claudeMCPAllow()
	}
	if len(keyPath) != 4 || node.Kind != configdecode.TransferString {
		return refuse(ReasonValueOutsideDomain)
	}
	value := node.Scalar
	if holdsReference(value) {
		if !claudeMCPDollarReferencesOnly(value) {
			meaning, _ := claudeMCPReferenceMeaning(keyEnv, value)
			return claudeMCPRefuse(ReasonUnauthorizedReference, meaning)
		}
		if claudeMCPLiteralRemainderLeaks(keyPath[3], value) {
			return claudeMCPCredentialRefusal(keyEnv)
		}
		return claudeMCPAllow()
	}
	if secretshape.TableLeaksValue(keyEnv, map[string]any{keyPath[3]: value}) {
		return claudeMCPCredentialRefusal(keyEnv)
	}
	return claudeMCPAllow()
}

// claudeMCPLiteralRemainderLeaks reports whether the literal text outside the
// value's ${NAME} references leaks a credential under key, judging every piece
// and the joined remainder by the env-table rule. A value holding only
// references leaves no literal text. claudeMCPDollarReferencesOnly has already
// admitted the references.
func claudeMCPLiteralRemainderLeaks(key, value string) bool {
	leaks := func(literal string) bool {
		return secretshape.TableLeaksValue(keyEnv, map[string]any{key: literal})
	}
	var joined strings.Builder
	rest := value
	for {
		before, after, found := strings.Cut(rest, referenceOpenDollar)
		if !found {
			joined.WriteString(rest)
			return leaks(rest) || leaks(joined.String())
		}
		joined.WriteString(before)
		if leaks(before) {
			return true
		}
		_, tail, _ := strings.Cut(after, "}")
		rest = tail
	}
}

// claudeMCPDollarReferencesOnly reports whether value holds only closed
// ${NAME} references with plain variable names: those resolve from the sandbox
// environment. A default operand, another reference form, or an unterminated
// opening is not admitted.
func claudeMCPDollarReferencesOnly(value string) bool {
	for _, opening := range []string{referenceOpenEnv, referenceOpenFile, referenceOpenIdentity} {
		if strings.Contains(value, opening) {
			return false
		}
	}
	rest := value
	for {
		_, after, found := strings.Cut(rest, referenceOpenDollar)
		if !found {
			return true
		}
		name, tail, closed := strings.Cut(after, "}")
		if !closed || !isEnvVarName(name) {
			return false
		}
		rest = tail
	}
}

// claudeMCPHeadersDecision decides a projected server's headers table and each
// entry. A reviewed plain header travels as written unless it holds a
// credential or reference; any other header holds a credential, which is a
// secret of the server's host and of that header.
func claudeMCPHeadersDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(keyPath) == 3 {
		if node.Kind != configdecode.TransferObject {
			return refuse(ReasonValueOutsideDomain)
		}
		for _, member := range node.Members {
			if member.Value.Kind != configdecode.TransferString {
				return refuse(ReasonValueOutsideDomain)
			}
		}
		return claudeMCPAllow()
	}
	if len(keyPath) != 4 || node.Kind != configdecode.TransferString {
		return refuse(ReasonValueOutsideDomain)
	}
	header := keyPath[3]
	if !httpHeaderName.MatchString(header) || slices.Contains(mcpNeverCopiedHeaders, strings.ToLower(header)) {
		return claudeMCPRefuse(ReasonMCPHeaderUnsupported, "has a header agents-sandbox does not import")
	}
	if !readback.IsPlainPiHeaderName(header) {
		return claudeMCPHeaderSecretDecision(keyPath, node, ctx)
	}
	value := node.Scalar
	if claudeMCPTextCredential(value) || holdsReference(value) {
		return claudeMCPCredentialHeaderRefusal()
	}
	return claudeMCPAllow()
}

// claudeMCPHeaderSecretDecision applies the MCP header token rules: a literal
// token is stored as a secret and a whole ${NAME} needs a declaration or the
// secret offer. claude-code expands ${NAME} from its environment, so any
// declared placeholder works.
func claudeMCPHeaderSecretDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if meaning, isReference := claudeMCPReferenceMeaning(
		keyHeaders,
		node.Scalar,
	); isReference &&
		!claudeMCPDollarReferencesOnly(node.Scalar) {
		return claudeMCPRefuse(ReasonUnauthorizedReference, meaning)
	}
	server, header := keyPath[:2], keyPath[3]
	address := append(slices.Clone(server), keyURL)
	host, reachable := remoteMCPHost(lookupMember(ctx.Document, address...))
	prefix, token := mcpSplitScheme(node.Scalar)
	form, envVar, isReference := authorizableReference(token)
	isReference = isReference && form == ReferenceDollar
	if !reachable || token == "" || strings.ContainsFunc(token, unicode.IsSpace) ||
		!isReference && holdsReference(token) {
		return claudeMCPRefuse(ReasonMCPHeaderUnsupported,
			"has a header that needs an https `url` with a literal DNS host and one token or `${NAME}`, "+
				"optionally after `Bearer`, `Basic` or `Token`")
	}
	binding := CredentialBinding{
		Provider: "mcp-" + server[1], EnvVar: "", Hosts: []string{host}, Host: host,
		Prefix: prefix, HeaderField: strings.ToLower(header), Form: ReferenceEnv,
	}
	neverSubstituted := uninterceptedPortEndpoint(ctx.Document, address...)
	if isReference {
		binding.EnvVar = envVar
		_, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, envVar, binding.HeaderFields())
		if !declared && neverSubstituted {
			return refuse(ReasonCredentialEndpointPort)
		}
		return declaredReference(ctx, binding)
	}
	if neverSubstituted {
		return refuse(ReasonCredentialEndpointPort)
	}
	binding.EnvVar = mcpHeaderEnvVar(server[1], header)
	return Decision{Disposition: StaticCredential, Reason: "", Binding: &binding}
}

func claudeMCPCredentialHeaderRefusal() Decision {
	return claudeMCPRefuse(ReasonExcludedPath,
		"holds a header credential, which needs a secret; declare it in `env.secret.yaml` and "+
			"reference it as `${NAME}`")
}

func claudeMCPAllow() Decision {
	decision := allow()
	decision.ChildrenDecided = true
	return decision
}

func claudeMCPRefuse(reason TransferReason, meaning string) Decision {
	decision := refuse(reason)
	decision.Meaning = meaning
	return decision
}

func claudeMCPCredentialRefusal(location string) Decision {
	return claudeMCPRefuse(ReasonExcludedPath, fmt.Sprintf(
		"holds a literal credential in `%s`, which has no host to scope it to; declare it in "+
			"`env.secret.yaml` and reference it as `${NAME}`", location))
}

func claudeMCPTextCredential(value string) bool {
	return secretshape.LooksLikeSecretValue(value) || secretshape.AssignmentLeaksValue(value)
}

// claudeMCPReferenceMeaning names the reference an unsupported value holds.
func claudeMCPReferenceMeaning(location, value string) (string, bool) {
	switch {
	case strings.Contains(value, ":-"):
		return fmt.Sprintf("uses `${VAR:-default}` in `%s`, which is not imported", location), true
	case strings.Contains(value, referenceOpenEnv):
		return fmt.Sprintf("uses `{env:NAME}` in `%s`, which is not imported", location), true
	case strings.Contains(value, referenceOpenFile):
		return fmt.Sprintf("uses `{file:...}` in `%s`, which is not imported", location), true
	case strings.Contains(value, referenceOpenIdentity):
		return fmt.Sprintf("uses `{identity:...}` in `%s`, which is not imported", location), true
	case holdsReference(value):
		return fmt.Sprintf("uses `${NAME}` in `%s`, which is not imported", location), true
	}
	return "", false
}

// claudePermissionRuleDecision admits the rule lists and their printable rule
// strings; a rule's content is shape-checked like any value.
func claudePermissionRuleDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	// A rule list is a flat array of strings: a string or a nested array in its
	// place is no rule list claude-code reads, and the write-back could not
	// name what it grants.
	list := lookupMember(ctx.Document, keyPath...)
	if list == nil || list.Kind != configdecode.TransferArray {
		return refuse(ReasonValueOutsideDomain)
	}
	if node.Kind == configdecode.TransferArray {
		if node != list || slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
			return element.Kind != configdecode.TransferString
		}) {
			return refuse(ReasonValueOutsideDomain)
		}
		return allow()
	}
	if node.Kind != configdecode.TransferString || utf8.RuneCountInString(node.Scalar) > maxPermissionRuneCount ||
		strings.ContainsFunc(node.Scalar, func(r rune) bool { return !unicode.IsPrint(r) }) ||
		claudeSecretRun.MatchString(node.Scalar) {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
}

// claudeBaseURLDecision admits a base URL claude-code can send a scoped key to
// (see claudeEndpointHostOf); any other URL is the user tier's.
func claudeBaseURLDecision(node *configdecode.TransferValue) Decision {
	if _, ok := claudeEndpointHostOf(node); ok {
		return allow()
	}
	return unreviewed()
}

// claudeEndpointHostOf returns the host of a base URL a key may be scoped to:
// an https URL with no userinfo, port, query or fragment, no path beyond a
// slash, and a public-looking lowercase DNS name. The runtime substitutes a
// secret only for a host it is scoped to, and its HTTPS route to a local
// gateway delivers the placeholder unsubstituted, so a local name or an
// address would never authenticate.
func claudeEndpointHostOf(node *configdecode.TransferValue) (string, bool) {
	endpoint, err := url.Parse(node.Scalar)
	if err != nil || !plainDNSName.MatchString(endpoint.Hostname()) {
		return "", false
	}
	// A non-string node has no scalar and parses to no host. Rebuilding the URL
	// from its host rejects any other scheme, userinfo, port (also an empty one),
	// query, fragment (also a bare "?" or "#"), and path beyond a slash.
	rebuilt := claudeHTTPSScheme + "://" + endpoint.Hostname()
	if trimmed := strings.TrimSuffix(node.Scalar, "/"); !strings.EqualFold(trimmed, rebuilt) {
		return "", false
	}
	return endpoint.Hostname(), true
}

// claudeBaseURLScopeMeaning is the meaning of the refusal a base URL causes by
// leaving no host to scope a key to: the transfer stores a key only where a
// scope names the endpoint host, and this base URL names none.
const claudeBaseURLScopeMeaning = "`ANTHROPIC_BASE_URL` is not a plain https URL whose host a key can be scoped to"

// claudeBaseURLScopeRefusal refuses a credential whose base URL names no host
// a key can be scoped to.
func claudeBaseURLScopeRefusal() Decision {
	decision := refuse(ReasonCredentialUnclassified)
	decision.Meaning = claudeBaseURLScopeMeaning
	return decision
}

func claudeAPIKeyDecision(_ []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return claudeCredentialDecision(node, ctx, keyAnthropicAPIKey, claudeAPIKeyHeader)
}

func claudeAuthTokenDecision(_ []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return claudeCredentialDecision(node, ctx, keyAnthropicAuthToken, claudeAuthTokenHeader)
}

// claudeCredentialDecision turns the literal credential of an env-table entry
// into a secret scoped to Anthropic's API host and the one header claude-code
// sends it in. claude-code has no reference form, so a host file that holds one
// is refused as unauthorized; the write-back accepts the placeholder the seed
// wrote for the entry's own declared secret.
func claudeCredentialDecision(
	node *configdecode.TransferValue, ctx *PolicyContext, envVar, header string,
) Decision {
	// gomutants:disable-next-line BRANCH_IF reason="replaceTransferNode refuses a non-string value with the same reason"
	if node.Kind != configdecode.TransferString {
		return refuse(ReasonCredentialUnclassified)
	}
	switch {
	case node.Scalar == "":
		return allow()
	case holdsReference(node.Scalar):
		return claudePlaceholderDecision(node, ctx, envVar, header)
	}
	host, ok := claudeKeyHost(ctx.Document)
	if !ok {
		return claudeBaseURLScopeRefusal()
	}
	return Decision{Disposition: StaticCredential, Reason: "", Binding: &CredentialBinding{
		Provider: claudeCodeProvider, EnvVar: envVar, Hosts: []string{host}, Host: host,
		Prefix: "", HeaderField: header,
	}}
}

// claudePlaceholderDecision authorizes the `${NAME}` placeholder of the entry's
// own declared secret in a write-back, when the declaration covers the host and
// the header the key is sent to; any other reference is unauthorized.
func claudePlaceholderDecision(
	node *configdecode.TransferValue, ctx *PolicyContext, envVar, header string,
) Decision {
	// A value that is no authorizable reference yields no name, which no entry owns.
	form, name, _ := authorizableReference(node.Scalar)
	_, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, name, []string{header})
	if ctx.Direction != TransferWriteBack || form != ReferenceDollar || name != envVar ||
		!declared || !ctx.LiteralPlaceholders[name] {
		return refuse(ReasonUnauthorizedReference)
	}
	host, ok := claudeKeyHost(ctx.Document)
	if !ok {
		return claudeBaseURLScopeRefusal()
	}
	return declaredReference(ctx, CredentialBinding{
		Provider: claudeCodeProvider, EnvVar: name, Hosts: nil, Host: host, Prefix: "", HeaderField: header, Form: form,
	})
}

// claudeKeyHost is the host a key of the document is scoped to: its base URL's,
// or Anthropic's when the env table sets none. ok is false for a base URL no
// scope can name.
func claudeKeyHost(document *configdecode.TransferDocument) (string, bool) {
	baseURL := lookupMember(document, keyEnv, keyAnthropicBaseURL)
	if baseURL == nil {
		return claudeCodeAPIHost, true
	}
	// A path does not move the key to another host; the walk leaves the URL
	// itself to the user.
	bare := *baseURL
	bare.Scalar = withoutPath(baseURL.Scalar, mayHoldToken)
	return claudeEndpointHostOf(&bare)
}

// OmittableEntries names the entries a seed may leave out so the rest of the
// file imports: the ones the policy refuses outright (credential helpers,
// custom auth headers, each MCP server) and the ones it leaves to the user
// tier (hooks, the status line).
func (claudeCodePolicy) OmittableEntries(document *configdecode.TransferDocument) [][]string {
	var entries [][]string
	for _, name := range slices.Concat(
		claudeOmittableTopLevel, []string{keyProcessWrapper}, claudeUnreviewedTopLevel,
	) {
		if lookupMember(document, name) != nil {
			entries = append(entries, []string{name})
		}
	}
	if servers := lookupMember(document, claudeMCPServers); servers != nil {
		for _, server := range servers.Members {
			entries = appendEntry(entries, server, claudeMCPServers)
		}
	}
	if lookupMember(document, keyEnv, keyAnthropicCustomHeads) != nil {
		entries = append(entries, []string{keyEnv, keyAnthropicCustomHeads})
	}
	return entries
}

// claudeCodeTable is the claude-code rows; they read nothing from the opencode2
// policy value a decision is called with.
var claudeCodeTable = rowTable{rows: claudeCodeRows, receiver: opencode2Policy{catalogue: nil, providers: nil}}
