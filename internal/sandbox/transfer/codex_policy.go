package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|CompareNone|undecided)$ RETURN_ZERO reason="allow() is the zero Decision, CompareNone the zero CompareMode and undecided the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer/versions"
)

const (
	codexPolicyName = "codex"

	maxCodexProviderNumber = 10_000_000

	keyCodexTUI            = "tui"
	keyCodexMCP            = "mcp_servers"
	keyCodexBaseURL        = "base_url"
	keyCodexModelProvider  = "model_provider"
	keyCodexProfile        = "profile"
	keyCodexProfiles       = "profiles"
	keyCodexEnvKey         = "env_key"
	keyCodexBearerEnvVar   = "bearer_token_env_var" //nolint:gosec // a config key, not a credential
	keyCodexEnvHTTPHeaders = "env_http_headers"
	keyCodexBearerToken    = "experimental_bearer_token"
	keyCodexSandboxMode    = "sandbox_mode"
	keyCodexApprovalPolicy = "approval_policy"
	keyCodexWebSearch      = "web_search"
	keyCodexQueryParams    = "query_params"
	keyCodexAPIVersion     = "api-version"
	codexReadOnly          = "read-only"
	codexWorkspaceWrite    = "workspace-write"
	codexFullAccess        = "danger-full-access"
	codexShellTool         = "shell_tool"
	codexSearchOff         = "disabled"
	codexApprovalNever     = "never"
	// codexApprovalOnRequest is the policy codex starts with for the workspace
	// the launcher trusts.
	codexApprovalOnRequest = "on-request"
	// codexAuthHeader is the header codex sends a provider's key in.
	codexAuthHeader = "authorization"
)

var (
	codexEffort = regexp.MustCompile(`^[a-z]{1,16}$`)
	codexTheme  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	// codexVariableName is a variable name a refusal may show: a pasted key is
	// no upper-case words joined by underscores.
	codexVariableName = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)+$`)

	// codexAPIVersion is the shape of the api-version query parameter: a
	// calendar date, its -preview variant, or the word preview, as Azure pins.
	codexAPIVersion = regexp.MustCompile(`^(preview|[0-9]{4}-[0-9]{2}-[0-9]{2}(-preview)?)$`)

	// codexBuiltInProviders are the provider ids codex defines itself; it
	// refuses a config that redefines one.
	codexBuiltInProviders = []string{
		"openai", "amazon-bedrock", "amazon-bedrock-runtime", "gcp", "ollama", "lmstudio",
	}
	// codexBuiltInAuthNames are the display names by which codex selects its own
	// login for a provider of any id.
	codexBuiltInAuthNames = []string{"OpenAI", "Amazon Bedrock", "Amazon Bedrock Runtime", "Google Cloud Vertex AI"}
	codexBasePaths        = []string{"", "/v1", "/openai/v1", "/api/v1"}

	// codexFeaturesLeftOut are the reviewed switches the write-back does not save.
	codexFeaturesLeftOut = []string{
		"view_image", "sleep_tool", "unified_exec", "shell_snapshot", "multi_agent", "goals",
		"fast_mode", "ultrafast_mode", "image_generation", "mentions_v2", "prevent_idle_sleep",
		"enable_request_compression", "unbounded_connection_retries", "default_mode_request_user_input",
	}

	codexSizes = []string{
		"model_context_window", "tool_output_token_limit", "model_auto_compact_token_limit", "project_doc_max_bytes",
	}
	codexProviderNumbers = []string{
		"request_max_retries", "stream_max_retries", "stream_idle_timeout_ms", "websocket_connect_timeout_ms",
	}
	// codexSearchModes are the web_search values the rows review.
	codexSearchModes = []string{codexSearchOff, "cached", "indexed", "live"}
	// codexSandboxModes are the sandbox_mode values the rows review.
	codexSandboxModes = []string{codexReadOnly, codexWorkspaceWrite, codexFullAccess}

	// codexState is what codex records in its config about its own use.
	codexState = [][]string{
		{"projects"},
		{"notice"},
		{keyCodexTUI, "model_availability_nux"},
		{keyCodexTUI, "screen_reader_detection_done"},
	}
	// codexOmittableTopLevel are the top-level entries that run a command, load
	// code or send telemetry; the user tier may authorize them, and the seed may
	// leave them out.
	codexOmittableTopLevel = []string{"notify", keyPlugins, "marketplaces", "otel"}
)

// codexConfigUnit is the profile's statement of the file codex reads; the
// policy only decides what to do with each entry.
var codexConfigUnit = sync.OnceValue(func() agent.ConfigUnit { return configUnitOf(codexPolicyName) })

// codexPolicy is the reviewed strict-transfer policy for codex's
// ~/.codex/config.toml: the rows admit the host seed, and save selected plain
// settings while holding every other reviewed setting at the baseline.
type codexPolicy struct{}

func codexTransferPolicy() TransferPolicy { return codexPolicy{} }

func (codexPolicy) Name() string           { return codexPolicyName }
func (codexPolicy) HarnessVersion() string { return versions.Reviewed["codex"] }

// FileSupported admits the file the profile's unit says the transfer copies.
func (codexPolicy) FileSupported(filePath string) bool {
	return codexConfigUnit().Reads(path.Base(filePath))
}

// UnitMember admits the same file: codex merges no other into it.
func (codexPolicy) UnitMember(filePath string) bool {
	return codexConfigUnit().Reads(path.Base(filePath))
}

// SpellingPairs is empty: codex has no second spelling of a reviewed setting.
func (codexPolicy) SpellingPairs() [][2]string { return nil }

// Compare is the comparison of the row that spells keyPath or a prefix of it.
func (codexPolicy) Compare(keyPath []string) CompareMode { return codexTable.compareMode(keyPath) }

// Consent is the consent a write-back addition at keyPath needs.
func (codexPolicy) Consent(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	return codexTable.consentFor(codexTable.receiver, keyPath, node, ctx)
}

func (codexPolicy) Dependencies(keyPath []string) [][]string { return codexTable.dependencies(keyPath) }

// UnitFiles lists the file codex reads: config.toml.
func (codexPolicy) UnitFiles() []string { return codexConfigUnit().HomePaths() }

// ManagedFile is the file the launcher merges its config into.
func (codexPolicy) ManagedFile() string { return codexConfigUnit().ManagedPath() }

// ProviderEntry is a configured provider's model_providers.<id> table. Built-in
// providers have no user-config entry.
func (codexPolicy) ProviderEntry(provider string) []string {
	if slices.Contains(codexBuiltInProviders, provider) {
		return nil
	}
	return []string{codexConfigUnit().ProviderKey, provider}
}

// StaticSegment reports whether a row spells the last segment of keyPath.
func (codexPolicy) StaticSegment(keyPath []string) bool { return codexTable.staticSegment(keyPath) }

// ShownSegment reports whether a refusal may print the last segment of keyPath:
// a provider or MCP server id, or an unreviewed setting, that is a plain name.
func (codexPolicy) ShownSegment(keyPath []string) bool { return codexTable.shownSegment(keyPath) }

// Decides finds the first row that decides keyPath; a path no row matches is
// unreviewed.
func (codexPolicy) Decides(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	decision := codexTable.decide(keyPath, node, ctx)
	if ctx != nil && ctx.Direction == TransferWriteBack && decision.Disposition == Unreviewed &&
		codexTable.compareMode(keyPath) != CompareNone {
		// A deciding row that does not admit a seed value still holds that
		// value at the write-back baseline; the comparison decides its change.
		allowed := allow()
		allowed.ChildrenDecided = decision.ChildrenDecided
		return allowed
	}
	return decision
}

// unreviewedForSave marks a value the walk keeps for comparison but the save
// leaves out: codex's unreviewed approval policy values other than never.
func (codexPolicy) unreviewedForSave(keyPath []string, node *configdecode.TransferValue) bool {
	return len(keyPath) == 1 && keyPath[0] == keyCodexApprovalPolicy &&
		node.Scalar != codexApprovalNever && codexApprovalDecision(node).Disposition == Unreviewed
}

// DropState removes codex's own state and its hooks, which are imported on
// their own, and returns the removed state.
func (codexPolicy) DropState(document *configdecode.TransferDocument) [][]string {
	removeMember(document, []string{keyHooks})
	var dropped [][]string
	for _, path := range codexState {
		if removeMember(document, path) {
			dropped = append(dropped, path)
		}
	}
	if tui := lookupMember(document, keyCodexTUI); tui != nil && len(tui.Members) == 0 &&
		tui.Kind == configdecode.TransferObject {
		removeMember(document, []string{keyCodexTUI})
	}
	return dropped
}

// OmittableEntries names the entries a seed may leave out so the rest of the
// file imports: each MCP server, and the settings that run a command, load code
// or send telemetry.
func (codexPolicy) OmittableEntries(document *configdecode.TransferDocument) [][]string {
	var entries [][]string
	for _, name := range codexOmittableTopLevel {
		if lookupMember(document, name) != nil {
			entries = append(entries, []string{name})
		}
	}
	if servers := lookupMember(document, keyCodexMCP); servers != nil {
		for _, server := range servers.Members {
			entries = appendEntry(entries, server, keyCodexMCP)
		}
	}
	return entries
}

// codexPreviousTarget is the value of keyPath the launch config holds while it
// matches the baseline, or absenceTarget when both hold none, so a switch can
// name its old target. ok is false when the launch config no longer holds what
// the baseline records, so the old target cannot be named.
func codexPreviousTarget(ctx *PolicyContext, keyPath []string, absenceTarget string) (string, bool) {
	if ctx == nil || ctx.Baseline == nil || ctx.Current == nil {
		return "", false
	}
	held := lookupMember(ctx.Current, keyPath...)
	if held != nil {
		if held.Kind != configdecode.TransferString {
			return "", false
		}
		if comparison, _ := ctx.Baseline.Compare(keyPath, held); comparison != NodeEqual {
			return "", false
		}
		return held.Scalar, true
	}
	if ctx.Baseline.Holds(keyPath) {
		return "", false
	}
	return absenceTarget, true
}

// codexSecurityConsent is the consent a changed reviewed security setting needs,
// and one for approval_policy never, which runs commands without asking. An
// unreviewed value other than never is not asked: it is left out instead.
func codexSecurityConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if len(keyPath) != 1 || node.Kind != configdecode.TransferString {
		return Consent{}, false
	}
	approvalNever := keyPath[0] == keyCodexApprovalPolicy && node.Scalar == codexApprovalNever
	if keyPath[0] == keyCodexApprovalPolicy && !approvalNever &&
		codexApprovalDecision(node).Disposition != Allow {
		return Consent{}, false
	}
	consent := Consent{
		Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: keyPath[0], Effect: "",
	}
	if approvalNever {
		consent.Effect = "codex then runs commands without asking"
	}
	return consent, true
}

func codexModelProviderConsent(
	_ opencode2Policy, keyPath []string, _ *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if ctx == nil || ctx.Document == nil {
		return Consent{}, false
	}
	provider := "openai"
	if configured := lookupMember(ctx.Document, keyCodexModelProvider); configured != nil {
		if configured.Kind != configdecode.TransferString {
			return Consent{}, false
		}
		provider = configured.Scalar
	}
	if !slices.Contains(codexBuiltInProviders, provider) &&
		lookupMember(ctx.Document, codexConfigUnit().ProviderKey, provider) == nil {
		return Consent{}, false
	}
	if !slices.Contains(codexBuiltInProviders, provider) && !codexProviderInCurrent(ctx, provider) {
		if codexProviderIsNew(ctx.Baseline, ctx.Current, provider) {
			return Consent{
				Kind: ConsentProvider, Provider: provider, Host: "", EnvVar: "", Integration: "",
			}, true
		}
		// A target whose entry the launch config dropped since the session
		// started cannot be named: the saved config loses the entry, so the
		// change refuses as any other one does.
		return Consent{}, false
	}
	if len(keyPath) != 1 || keyPath[0] != keyCodexModelProvider {
		return Consent{}, false
	}
	if !slices.Contains(codexBuiltInProviders, provider) {
		entry := append([]string{codexConfigUnit().ProviderKey}, provider)
		if comparison, _ := ctx.Baseline.Compare(entry, lookupMember(ctx.Document, entry...)); comparison != NodeEqual {
			return Consent{}, false
		}
	}
	previous, ok := codexPreviousTarget(ctx, []string{keyCodexModelProvider}, "openai")
	if !ok || previous == provider {
		return Consent{}, false
	}
	return Consent{
		Kind: ConsentModelMove, Provider: provider, Host: "", EnvVar: "", Integration: previous,
	}, true
}

// codexProfileSwitchConsent is the consent a changed active profile needs: it
// names the old and the new profile. No profile was active when the launch
// config and the baseline hold none. ok is false when the new profile should
// not print or the old one cannot be named, in which case the change refuses as
// any other one does.
func codexProfileSwitchConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if len(keyPath) != 1 || keyPath[0] != keyCodexProfile || node == nil ||
		node.Kind != configdecode.TransferString || !PrintableName(node.Scalar) {
		return Consent{}, false
	}
	previous, ok := codexPreviousTarget(ctx, []string{keyCodexProfile}, "")
	if !ok || previous == node.Scalar {
		return Consent{}, false
	}
	return Consent{
		Kind: ConsentProfileMove, Provider: node.Scalar, Host: "", EnvVar: "", Integration: previous,
	}, true
}

// codexProfilesTableConsent is the consent a changed or added profiles table
// needs, asked as one part. Its ask names, per profile, the keys that changed,
// and for a changed sandbox_mode, approval_policy or web_search key also the
// value and the effect the root rows word. A change that a line cannot judge
// asks nothing and refuses as before: a program, a credential-shaped key or
// value, the endpoint or key of a provider entry the baseline holds, an
// endpoint the policy would refuse, a security value the root rows show no
// effect for, and a profile's model_provider that aims neither at a provider
// codex defines nor at an entry of the launch config's provider table.
func codexProfilesTableConsent(
	_ opencode2Policy, keyPath []string, _ *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if ctx == nil || ctx.Document == nil || ctx.Baseline == nil ||
		len(keyPath) != 1 || keyPath[0] != keyCodexProfiles {
		return Consent{}, false
	}
	table := lookupMember(ctx.Document, keyCodexProfiles)
	if table == nil {
		return Consent{}, false
	}
	named, ok := codexProfilesAskText(ctx, table)
	if !ok {
		return Consent{}, false
	}
	return Consent{
		Kind: ConsentProfiles, Provider: "", Host: "", EnvVar: "", Integration: "", Profiles: named,
	}, true
}

// codexProfileProgramKeys are the members of a profile whose value runs or
// loads something a single consent line cannot judge.
var codexProfileProgramKeys = []string{hookCommand, "notify"}

// codexProfileSecurityKeys are the reviewed security settings whose ask names
// the value and its effect beside the key.
var codexProfileSecurityKeys = []string{keyCodexSandboxMode, keyCodexApprovalPolicy, keyCodexWebSearch}

// codexProfilesAskText names the session's profiles change for the ask: per
// profile the keys that changed below it, with value and effect for a security
// key. ok is false when a change holds what the line cannot name: a limit,
// an unjudged security value or provider target, an unshowable profile or key,
// or a changed profile with no key to name.
func codexProfilesAskText(ctx *PolicyContext, table *configdecode.TransferValue) (string, bool) {
	var pieces []string
	tablePath := []string{keyCodexProfiles}
	for _, profile := range table.Members {
		profilePath := append(slices.Clone(tablePath), profile.Key)
		if !codexProfilesMemberChanges(ctx, tablePath, profile) {
			continue
		}
		if codexProfilesMemberRefuses(ctx, profilePath, tablePath, profile) || !PrintableName(profile.Key) {
			return "", false
		}
		keys, ok := codexProfileChangedKeys(ctx, profilePath, profilePath, profile.Value)
		if !ok || len(keys) == 0 {
			return "", false
		}
		pieces = append(pieces, profile.Key+": "+strings.Join(keys, ", "))
	}
	if len(pieces) == 0 {
		return "", false
	}
	return strings.Join(pieces, "; "), true
}

// codexProfileChangedKeys are the keys that changed below the profile at
// profilePath, each with what the ask claims about it: the key's path below the
// profile, and for a security key also the value and effect. Subtrees the
// baseline still holds change nothing the ask names, so a profile that only
// added entries names its additions.
func codexProfileChangedKeys(
	ctx *PolicyContext, profilePath, path []string, node *configdecode.TransferValue,
) ([]string, bool) {
	var keys []string
	for _, member := range node.Members {
		memberPath := append(slices.Clone(path), member.Key)
		if !codexProfilesMemberChanges(ctx, path, member) {
			continue
		}
		if codexProfilesMemberRefuses(ctx, profilePath, path, member) || !PrintableName(member.Key) {
			return nil, false
		}
		if member.Value.Kind == configdecode.TransferObject {
			below, ok := codexProfileChangedKeys(ctx, profilePath, memberPath, member.Value)
			if !ok {
				return nil, false
			}
			keys = append(keys, below...)
			continue
		}
		key := strings.Join(memberPath[len(profilePath):], ".")
		if named, isSecurity := codexProfileSecurityText(ctx, profilePath, key, member); isSecurity {
			keys = append(keys, named)
			continue
		}
		keys = append(keys, key)
	}
	return keys, true
}

// codexProfilesMemberChanges reports whether member differs from what the
// baseline records at its path below path.
func codexProfilesMemberChanges(
	ctx *PolicyContext, path []string, member configdecode.TransferMember,
) bool {
	comparison, _ := ctx.Baseline.Compare(append(slices.Clone(path), member.Key), member.Value)
	return comparison != NodeEqual
}

// codexProfilesMemberRefuses judges one changed member of a table below entry
// path under the profile at profilePath: a program, a changed endpoint or key
// of a provider the baseline holds, a security value the root rows do not show
// changed, or a provider target the ask names nothing about.
func codexProfilesMemberRefuses(
	ctx *PolicyContext, profilePath, entryPath []string, member configdecode.TransferMember,
) bool {
	if slices.Contains(codexProfileProgramKeys, member.Key) {
		return true
	}
	if slices.Contains(codexProfileSecurityKeys, member.Key) {
		_, judged := codexProfileSecurityText(ctx, profilePath, member.Key, member)
		return !judged
	}
	if member.Key == keyCodexModelProvider {
		return codexProfileProviderTargetRefuses(ctx, member.Value)
	}
	if member.Key != keyCodexBaseURL && member.Key != keyCodexEnvKey {
		return false
	}
	return codexProfilesEndpointOrKeyRefuses(ctx, entryPath, member.Key, member.Value)
}

// codexProfileSecurityText is what the ask names about a changed security
// member: the key, the value, and where the root rows word an effect for the
// value in the sandbox the profile works with, that effect. ok is false when
// the root rows do not show the value changed under a profile: an off-list
// word, a reference, or an unreviewed approval policy.
func codexProfileSecurityText(
	ctx *PolicyContext, profilePath []string, key string, member configdecode.TransferMember,
) (string, bool) {
	if member.Value.Kind != configdecode.TransferString || holdsReference(member.Value.Scalar) {
		return "", false
	}
	var effect settingEffect
	switch member.Key {
	case keyCodexSandboxMode:
		known, ok := codexSandboxEffects[member.Value.Scalar]
		if !ok {
			return "", false
		}
		effect = known
	case keyCodexApprovalPolicy:
		switch member.Value.Scalar {
		case codexApprovalNever:
			effect = codexApprovalEffect(nil, member.Value, codexProfileSandboxContext(ctx, profilePath))
		case codexApprovalOnRequest:
			effect = harmless
		default:
			return "", false
		}
	case keyCodexWebSearch:
		if !slices.Contains(codexSearchModes, member.Value.Scalar) {
			return "", false
		}
		effect = codexWebSearchEffect(nil, member.Value, codexProfileSandboxContext(ctx, profilePath))
	default:
		return "", false
	}
	text := key + " " + member.Value.Scalar
	if effect.reason != "" {
		text += " (" + effect.reason + ")"
	}
	return text, true
}

// codexProfileProviderTargetRefuses judges a changed model_provider inside a
// profile like the root switch's consent does: an id that is neither a provider
// codex defines nor an entry of the launch config's provider table has nothing
// the ask can name it by.
func codexProfileProviderTargetRefuses(ctx *PolicyContext, value *configdecode.TransferValue) bool {
	if value.Kind != configdecode.TransferString {
		return true
	}
	return !slices.Contains(codexBuiltInProviders, value.Scalar) &&
		lookupMember(ctx.Current, codexConfigUnit().ProviderKey, value.Scalar) == nil
}

// codexProfileSandboxContext is the document codexApprovalEffect and
// codexWebSearchEffect read for a profile: the sandbox mode the profile works
// with, its own sandbox_mode given or the config's, which the root rows' words
// already judge.
func codexProfileSandboxContext(ctx *PolicyContext, profilePath []string) *configdecode.TransferDocument {
	root := objectValue()
	root.Members = []configdecode.TransferMember{{
		Key: keyCodexSandboxMode, KeyOffset: 0,
		Value: &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: codexProfileSandbox(
			ctx, profilePath,
		), Tag: "", Members: nil, Elements: nil, Offset: -1},
	}}
	//exhaustruct:ignore // a judged document holds only the sandbox mode
	return &configdecode.TransferDocument{Root: root}
}

// codexProfileSandbox is the sandbox mode the members of the profile at
// profilePath work with: the profile's own sandbox_mode where it holds a plain
// string, since codex merges a profile over the config, and otherwise the
// config's.
func codexProfileSandbox(ctx *PolicyContext, profilePath []string) string {
	if profile := lookupMember(ctx.Document, profilePath...); profile != nil {
		if sandbox := lookupChild(profile, keyCodexSandboxMode); sandbox != nil &&
			sandbox.Kind == configdecode.TransferString {
			return sandbox.Scalar
		}
	}
	return codexSandboxMode(ctx.Document)
}

// codexProfilesEndpointOrKeyRefuses judges a changed base_url or env_key under
// entryPath: the baseline holding the entry makes it an existing provider's
// endpoint or key, which refuses; a new one must be an endpoint the policy
// admits, or the name of a variable that is no credential.
func codexProfilesEndpointOrKeyRefuses(
	ctx *PolicyContext, entryPath []string, name string, value *configdecode.TransferValue,
) bool {
	if ctx.Baseline.Holds(entryPath) {
		return true
	}
	switch name {
	case keyCodexBaseURL:
		return codexBaseURLDecision(value).Disposition != Allow
	default:
		return value.Kind != configdecode.TransferString || !isEnvVarName(value.Scalar) ||
			secretshape.LooksLikeSecretValue(value.Scalar)
	}
}

// codexProviderIsNew reports whether provider is absent from both the baseline
// and the current launch config.
func codexProviderIsNew(
	baseline EffectFingerprint, current *configdecode.TransferDocument, provider string,
) bool {
	entry := []string{codexConfigUnit().ProviderKey, provider}
	return !baseline.Holds(entry) && lookupMember(current, entry...) == nil
}

func codexProviderInCurrent(ctx *PolicyContext, provider string) bool {
	if ctx == nil {
		return false
	}
	return lookupMember(ctx.Current, codexConfigUnit().ProviderKey, provider) != nil
}

// codexNewProviderConsent is the consent a new provider's entry or key needs.
func codexNewProviderConsent(
	_ opencode2Policy, keyPath []string, _ *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if ctx == nil || ctx.Document == nil || (len(keyPath) != 2 && len(keyPath) != 3) ||
		keyPath[0] != codexConfigUnit().ProviderKey ||
		!codexProviderIsNew(ctx.Baseline, ctx.Current, keyPath[1]) {
		return Consent{}, false
	}
	kind := ConsentProvider
	if len(keyPath) == 3 {
		kind = ConsentAPIKey
	}
	host := ""
	if binding, ok := codexKeyBinding(ctx.Document, keyPath[:2]); ok {
		host = binding.Host
	}
	return Consent{
		Kind: kind, Provider: keyPath[1], Host: host, EnvVar: "", Integration: "",
	}, true
}

// codexRows is the reviewed codex policy: the first row that matches a path
// decides it, and a path no row matches is unreviewed.
var codexRows = func() []policyRow {
	id := segment{names: nil, match: nil, static: false, shown: SafeEntryName}
	providers := named(codexConfigUnit().ProviderKey)
	headersHelpers := named("headers_helper", "http_headers_helper")
	switchRow := reviewedScalarRow(configdecode.TransferBool, jsonTrue, jsonFalse)
	reasoningSummaries := []string{keyAuto, "concise", "detailed", jsonNone}
	verbosityLevels := []string{"low", "medium", "high"}
	fileOpeners := []string{"vscode", "vscode-insiders", "windsurf", "cursor", jsonNone}
	return []policyRow{
		row(pathRow(codexCredentialStoreDecision),
			named(secretshape.CredentialStoreKey, secretshape.MCPCredentialStoreKey)).havingWordEffect(
			func(keyPath []string, word string, _ *configdecode.TransferDocument) bool {
				return slices.Contains(secretshape.CredentialStores(keyPath[0]), word)
			},
			func([]string, *configdecode.TransferValue, *configdecode.TransferDocument) settingEffect {
				return harmless
			},
		),
		row(valueRow(modelNameDecision), named(keyModel, "review_model")).saved().
			dependingOn(
				[]string{keyCodexProfile}, []string{keyCodexProfiles},
				[]string{keyCodexModelProvider}, []string{codexConfigUnit().ProviderKey},
			).
			consenting(codexModelProviderConsent).having(harmless),
		row(pathRow(codexModelProviderDecision), named(keyCodexModelProvider)).
			consenting(codexModelProviderConsent).havingWordKnown(
			func(word string, document *configdecode.TransferDocument) bool {
				return slices.Contains(codexBuiltInProviders, word) ||
					lookupMember(document, codexConfigUnit().ProviderKey, word) != nil
			},
			harmless,
		),
		row(valueRow(codexProfileSelectionDecision), named(keyCodexProfile)).comparingExactly().
			consenting(codexProfileSwitchConsent),
		row(matchingRow(codexEffort), named("model_reasoning_effort", "plan_mode_reasoning_effort")).saved().
			having(harmless),
		row(
			wordRow(reasoningSummaries...),
			named("model_reasoning_summary"),
		).saved().havingWordList(reasoningSummaries, harmless),
		row(wordRow(verbosityLevels...), named("model_verbosity")).saved().
			havingWordList(verbosityLevels, harmless),
		row(
			wordRow(codexSearchModes...),
			named(keyCodexWebSearch),
		).saved().comparing(CompareHeld).consenting(codexSecurityConsent).havingWordEffect(
			func(_ []string, word string, _ *configdecode.TransferDocument) bool {
				return slices.Contains(codexSearchModes, word)
			},
			codexWebSearchEffect,
		),
		row(
			wordRow(fileOpeners...),
			named("file_opener"),
		).saved().havingWordList(fileOpeners, harmless),
		row(valueRow(codexSizeDecision), named(codexSizes...)).leftOut().having(harmless),
		row(boolRow, named("hide_agent_reasoning", "show_raw_agent_reasoning")).saved().having(harmless),
		row(objectRow, named(keyCodexTUI)).saved().having(harmless),
		row(boolRow, named(keyCodexTUI), named("animations", "show_tooltips", "vim_mode_default")).
			saved().having(harmless),
		row(matchingRow(codexTheme), named(keyCodexTUI), named("theme")).saved().having(harmless),
		row(objectRow, named("features")).saved().having(harmless),
		row(switchRow, named("features"), named(codexShellTool)).
			saved().
			havingByValue(map[string]settingEffect{
				jsonFalse: restricts("the agent runs no commands").otherwise("the agent runs commands"),
			}, harmless),
		row(switchRow, named("features"), named(codexFeaturesLeftOut...)).leftOut().having(harmless),
		// "never" asks for nothing, so the user has to declare it.
		row(valueRow(codexApprovalDecision), named(keyCodexApprovalPolicy)).
			saved().comparing(CompareHeld).consenting(codexSecurityConsent).
			havingEffect(codexApprovalEffect),
		row(wordRow(codexSandboxModes...), named(keyCodexSandboxMode)).
			saved().comparing(CompareHeld).consenting(codexSecurityConsent).
			havingWordValues(codexSandboxEffects, undecided),

		row(objectRow, providers).saved().having(harmless),
		row(pathRow(codexProviderDecision), providers, id).
			consenting(codexNewProviderConsent).having(harmless).asOnePart(),
		row(pathRow(codexProviderNameDecision), providers, id, named(keyName)).having(harmless),
		row(valueRow(codexBaseURLDecision), providers, id, named(keyCodexBaseURL)).
			comparingEndpoint().havingEffect(endpointEffect(entryProvider, usualCodexBasePath)),
		row(wordRow("responses"), providers, id, named("wire_api")).
			havingWordList([]string{"responses"}, harmless),
		// Either sends a credential the import does not scope: the user's OpenAI
		// login, or the key outside an HTTPS request.
		row(pathRow(falseOnly), providers, id, named("requires_openai_auth", "supports_websockets")).having(harmless),
		row(numberRow(0, maxCodexProviderNumber, true), providers, id, named(codexProviderNumbers...)).having(harmless),
		row(pathRow(codexBearerTokenDecision), providers, id, named(keyCodexBearerToken)).
			consenting(codexNewProviderConsent).having(harmless),
		row(pathRow(codexEnvKeyDecision), providers, id, named(keyCodexEnvKey)).
			consenting(codexNewProviderConsent).having(harmless),
		// codex sends a provider's query_params verbatim, so the parameter rows
		// judge it: api-version pins Azure's API version, and every other
		// parameter or shape refuses where it sits.
		row(valueRow(codexQueryParamsDecision), providers, id, named(keyCodexQueryParams)).having(harmless),
		row(valueRow(codexAPIVersionDecision), providers, id, named(keyCodexQueryParams), named(keyCodexAPIVersion)).
			having(harmless),
		rowAndBelow(pathRow(unsupportedSetting), providers, id, named(
			"http_headers",
			keyCodexEnvHTTPHeaders,
			keyCodexQueryParams,
			"auth",
			"aws",
			"gateway_oauth",
			"credential_file",
		)),
		// They redirect the user's OpenAI login.
		row(pathRow(unsupportedSetting), named("openai_base_url", "chatgpt_base_url")),
		rowAndBelow(
			pathRow(unsupportedSetting),
			named(keyCodexProfiles),
			id,
			named("openai_base_url", "chatgpt_base_url"),
		),

		// A helper that prints headers or a token yields a credential.
		rowAndBelow(credentialHelper, named(keyCodexMCP), id, headersHelpers),
		rowAndBelow(credentialHelper, named("otel"), headersHelpers),
		// Other credential fields of an MCP server stay refused, also when their
		// values look like plain configuration.
		rowAndBelow(
			pathRow(unsupportedSetting),
			named(keyCodexMCP),
			id,
			named("http_headers", keyCodexEnvHTTPHeaders, "env"),
		),
		// Profile-scoped helpers can redirect credentials, so they refuse even in
		// write-back rather than being left out while another setting is saved.
		rowAndBelow(excluded, named(keyCodexProfiles), id, named(keyCodexMCP), id, headersHelpers),
		rowAndBelow(excluded, named(keyCodexProfiles), id, named("otel"), headersHelpers),
		rowAndBelow(excluded, named(keyCodexProfiles), id, providers, id, named("auth")),
		row(objectRow, named(keyCodexMCP)).having(harmless),
		row(valueRow(codexMCPServerDecision), named(keyCodexMCP), id).
			asMCPServer(codexMCPServerEffect).
			uncompared(),
		// The URL is admitted for every server, and only a bound bearer
		// variable has its literal https host checked.
		// gomutants:disable-next-line RETURN_ZERO reason="allow() is the zero Decision"
		row(valueRow(func(*configdecode.TransferValue) Decision { return allow() }),
			named(keyCodexMCP), id, named("url")).
			having(harmless),
		row(pathRow(codexMCPBearerEnvVarDecision), named(keyCodexMCP), id, named(keyCodexBearerEnvVar)).
			having(harmless),
		unreviewedRowAndBelow(named(keyCodexMCP), id),
		unreviewedRowAndBelow(named("notify")).having(runsProgram("runs a program")),
		unreviewedRowAndBelow(named(keyPlugins, "marketplaces")).having(runsProgram("loads code")),
		unreviewedRowAndBelow(named("otel")),
		// Unreviewed settings, spelled so a refusal can name them.
		unreviewedRowAndBelow(providers, id, id),
		unreviewedRowAndBelow(named(keyCodexTUI), id),
		unreviewedRowAndBelow(named("features"), id),
		// A profile switches what codex selects per its name, so a changed or
		// added table asks as one part; its limits stay refused.
		unreviewedRowAndBelow(named(keyCodexProfiles)).comparingBelow(CompareExact).
			consenting(codexProfilesTableConsent),
		unreviewedRowAndBelow(id),
	}
}()

// codexApprovalDecision admits codex's default policy and leaves any other to
// the user tier, except the retired `untrusted`, which codex does not start
// with.
func codexApprovalDecision(node *configdecode.TransferValue) Decision {
	switch {
	case node.Kind != configdecode.TransferString:
		return refuseNonString(node)
	case node.Scalar == "on-request":
		return allow()
	case node.Scalar == "untrusted":
		decision := refuse(ReasonValueOutsideDomain)
		decision.Meaning = "codex no longer accepts `untrusted` and does not start with it"
		return decision
	default:
		return unreviewed()
	}
}

// codexProfileSelectionDecision leaves profile names to the user on import but
// rejects non-string forms before write-back can compare them as unreviewed.
func codexProfileSelectionDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferString {
		return refuseNonString(node)
	}
	return unreviewed()
}

// What codex does without a setting of the user's, in the sandbox: its sandbox
// is off by the launcher's system config, and the workspace it trusts asks on
// request.
const (
	codexSandboxDefault  = "`danger-full-access`, set by agents-sandbox: the VM is the boundary"
	codexApprovalDefault = "`on-request`"
)

// codexSandboxMode is the document's sandbox mode, or the launcher's default
// from the system config when it sets none.
func codexSandboxMode(document *configdecode.TransferDocument) string {
	if mode := lookupMember(document, keyCodexSandboxMode); mode != nil {
		return mode.Scalar
	}
	return codexFullAccess
}

// codexSandboxEffects is the effect of each reviewed sandbox_mode value; the
// profiles ask reads it to word what a profile's own mode changes.
var codexSandboxEffects = map[string]settingEffect{
	codexReadOnly:       restricts("codex keeps its commands from writing").otherwise(codexSandboxDefault),
	codexWorkspaceWrite: restricts("codex limits where its commands write").otherwise(codexSandboxDefault),
	codexFullAccess:     harmless,
}

// codexApprovalEffect judges an approval policy against on-request, codex's
// default for the workspace the launcher trusts. Without prompts a read-only
// agent cannot get out of its sandbox; in any other it only asks less.
var codexApprovalEffect rowEffect = func(
	_ []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	switch node.Scalar {
	case "on-request":
		return harmless
	case codexApprovalNever:
		if codexSandboxMode(document) == codexReadOnly {
			return restricts("the agent cannot ask to leave its read-only sandbox").otherwise(codexApprovalDefault)
		}
		return loosens("the agent never asks").otherwise(codexApprovalDefault)
	}
	return undecided
}

// codexWebSearchEffect judges a search mode against codex's default, cached.
// Without its own sandbox codex turns cached into live, but keeps a configured
// indexed or disabled.
var codexWebSearchEffect rowEffect = func(
	_ []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	searchesLive := codexSandboxMode(document) == codexFullAccess
	without := "cached search results"
	if searchesLive {
		without = "live web search"
	}
	switch node.Scalar {
	case codexSearchOff:
		return restricts("the agent cannot search the web").otherwise(without)
	case "indexed":
		if searchesLive {
			return restricts("the agent searches an index, not the live web").otherwise(without)
		}
		return loosens("the agent searches more than codex's cache").otherwise(without)
	case "live":
		if searchesLive {
			return harmless
		}
		return loosens("the agent searches the live web").otherwise(without)
	case "cached":
		return harmless
	}
	return undecided
}

// codexTable is the codex rows; they read nothing from the opencode2 policy
// value a decision is called with.
var codexTable = rowTable{rows: codexRows, receiver: opencode2Policy{catalogue: nil, providers: nil}}

// referringSettings collects the values no row of the policy decides, each
// under its own name: only there can a word name an MCP server. A server's id
// is its own name and refers to nothing.
func (codexPolicy) referringSettings(document *configdecode.TransferDocument) *configdecode.TransferValue {
	referring := *document.Root
	referring.Members = codexUnreviewedSettings(nil, document.Root)
	return &referring
}

func codexUnreviewedSettings(path []string, node *configdecode.TransferValue) []configdecode.TransferMember {
	var settings []configdecode.TransferMember
	for _, member := range node.Members {
		memberPath := append(slices.Clone(path), member.Key)
		if codexTable.reviews(memberPath) {
			settings = append(settings, codexUnreviewedSettings(memberPath, member.Value)...)
			continue
		}
		if memberPath[0] == keyCodexMCP {
			member.Key = ""
		}
		settings = append(settings, member)
	}
	return settings
}

// codexSizeDecision admits a count. Its key may say "token", which the shape
// rules would read as a credential's.
func codexSizeDecision(node *configdecode.TransferValue) Decision {
	decision := numberIn(node, 0, maxModelLimit, true)
	decision.ChildrenDecided = decision.Disposition == Allow
	return decision
}

// codexModelProviderDecision admits a provider codex defines or this file does.
func codexModelProviderDecision(_ []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if ctx != nil && node.Kind == configdecode.TransferString {
		providerKey := codexConfigUnit().ProviderKey
		if lookupMember(ctx.Document, providerKey, node.Scalar) != nil {
			// The provider's own row judges the id.
			return allow()
		}
		if slices.ContainsFunc(ctx.LeftOut, func(path []string) bool {
			return slices.Equal(path, []string{providerKey, node.Scalar})
		}) {
			return refuse(ReasonValueOutsideDomain)
		}
	}
	return wordIn(node, slices.Contains(codexBuiltInProviders, node.Scalar))
}

func codexProviderDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if id := keyPath[1]; !SafeEntryName(id) || slices.Contains(codexBuiltInProviders, id) {
		return refuse(ReasonValueOutsideDomain)
	}
	return objectOnly(node)
}

// codexProviderNameDecision admits a display name; one that selects a login of
// codex's own is left to the user tier.
func codexProviderNameDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if slices.Contains(codexBuiltInAuthNames, node.Scalar) {
		return unreviewed()
	}
	return displayNameAllowed(keyPath, node, ctx)
}

// codexEndpoint parses a base URL codex may use: https to a plain DNS name, or
// http or https to a local host, with no userinfo, query or fragment.
func codexEndpoint(node *configdecode.TransferValue) (*url.URL, bool) {
	if node == nil {
		return nil, false
	}
	endpoint, err := url.Parse(node.Scalar)
	if err != nil || endpoint.User != nil || strings.ContainsAny(node.Scalar, "?#") {
		return nil, false
	}
	host := strings.ToLower(endpoint.Hostname())
	switch {
	case localEndpointHost(host):
		return endpoint, endpoint.Scheme == schemeHTTP || endpoint.Scheme == schemeHTTPS
	case !plainDNSName.MatchString(host) || ambiguousHostSpelling(host):
		return nil, false
	}
	return endpoint, endpoint.Scheme == schemeHTTPS
}

// codexCredentialStoreDecision admits the stores that keep a login in the
// sandbox. A keyring is probably missing there and an ephemeral login is lost,
// so those are the user tier's.
func codexCredentialStoreDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	switch {
	case node.Kind != configdecode.TransferString || holdsReference(node.Scalar):
		return refuseNonString(node)
	case node.Scalar == "file" || node.Scalar == "auto":
		return allow()
	case !slices.Contains(secretshape.CredentialStores(keyPath[0]), node.Scalar):
		if secretshape.LooksLikeSecretValue(node.Scalar) {
			return refuse(ReasonExcludedPath)
		}
		decision := unreviewed()
		decision.ChildrenDecided = true
		return decision
	default:
		return unreviewed()
	}
}

func usualCodexBasePath(urlPath string) bool { return slices.Contains(codexBasePaths, urlPath) }

// codexBaseURLDecision admits an endpoint with a usual API path; any other path
// could hold a token, so it is the user tier's.
func codexBaseURLDecision(node *configdecode.TransferValue) Decision {
	endpoint, ok := codexEndpoint(node)
	if !ok {
		return refuseNonString(node)
	}
	if !usualCodexBasePath(strings.TrimSuffix(endpoint.EscapedPath(), "/")) {
		return unreviewed()
	}
	return allow()
}

// codexKeyBinding is the secret a provider's key binds: it is sent to the host
// of the provider's base URL, in codex's one credential header. ok is false
// without a base URL the policy accepts.
func codexKeyBinding(document *configdecode.TransferDocument, provider []string) (CredentialBinding, bool) {
	endpoint, ok := codexEndpoint(lookupMember(document, append(slices.Clone(provider), keyCodexBaseURL)...))
	if !ok {
		return CredentialBinding{}, false
	}
	host := strings.ToLower(endpoint.Hostname())
	return CredentialBinding{
		Provider: provider[1], EnvVar: readback.DerivedEnvVarName(provider[1]), Hosts: []string{host}, Host: host,
		HeaderField: codexAuthHeader, Form: ReferenceVariable,
	}, true
}

// codexBearerTokenDecision turns a provider's literal token into a secret and
// the member into the env_key that names it, since codex expands no placeholder.
func codexBearerTokenDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	provider := keyPath[:2]
	envKey := append(slices.Clone(provider), keyCodexEnvKey)
	binding, ok := codexKeyBinding(ctx.Document, provider)
	switch {
	case node.Kind != configdecode.TransferString:
		return refuse(ReasonCredentialUnclassified)
	case node.Scalar == "":
		return refuse(ReasonValueOutsideDomain)
	case holdsReference(node.Scalar):
		// gomutants:disable-next-line RETURN_ZERO reason="the walker refuses an admitted value that holds a reference with the same reason"
		return refuse(ReasonUnauthorizedReference)
	case lookupMember(ctx.Document, envKey...) != nil:
		return refuse(ReasonCredentialConflict)
	case !ok, localEndpointHost(binding.Host), !isEnvVarName(binding.EnvVar):
		// The sandbox substitutes no secret for a local host, and a variable
		// name cannot start with a digit.
		return refuse(ReasonCredentialUnclassified)
	case refusesUninterceptedPortCredential(
		ctx, keyPath, node, append(slices.Clone(provider), keyCodexBaseURL)...,
	):
		return refuse(ReasonCredentialEndpointPort)
	}
	binding.RenamedTo = keyCodexEnvKey
	return Decision{Disposition: StaticCredential, Reason: "", Binding: &binding}
}

// codexMCPKeyBinding is the secret an MCP server's bearer_token_env_var binds:
// it is sent to the host of the server's url, in codex's authorization header.
func codexMCPKeyBinding(
	document *configdecode.TransferDocument, server []string,
) (CredentialBinding, bool) {
	host, ok := remoteMCPHost(lookupMember(document, append(slices.Clone(server), "url")...))
	if !ok {
		return CredentialBinding{}, false
	}
	return CredentialBinding{
		Provider: "mcp-" + server[1], EnvVar: "", Hosts: []string{host}, Host: host,
		HeaderField: codexAuthHeader, Form: ReferenceVariable,
	}, true
}

// codexEnvKeyDecision admits the name of a variable a declared secret fills for
// the provider's host and codex's credential header.
func codexEnvKeyDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	binding, ok := codexKeyBinding(ctx.Document, keyPath[:2])
	return codexVariableKeyDecision(keyPath, node, ctx, binding, ok, keyCodexBaseURL)
}

// codexMCPBearerEnvVarDecision admits the name of a variable a declared secret
// fills for the MCP server's url host and codex's authorization header.
func codexMCPBearerEnvVarDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	binding, ok := codexMCPKeyBinding(ctx.Document, keyPath[:2])
	return codexVariableKeyDecision(keyPath, node, ctx, binding, ok, "url")
}

// codexVariableKeyDecision applies the env_key rules to a bare variable name a
// codex credential path names, bound to its endpoint host and authorization
// header.
func codexVariableKeyDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
	binding CredentialBinding, bindingOK bool, addressMember string,
) Decision {
	name := node.Scalar
	if !bindingOK || node.Kind != configdecode.TransferString || !isEnvVarName(name) ||
		secretshape.LooksLikeSecretValue(name) {
		// What is no variable name may be the key itself.
		return refuse(ReasonCredentialUnclassified)
	}
	if localEndpointHost(binding.Host) {
		// The sandbox substitutes no secret for a local host, declared or not.
		return refuse(ReasonCredentialUnclassified)
	}
	_, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, name, []string{codexAuthHeader})
	_, limited := ctx.HeaderScopes[name]
	switch {
	case !declared && limited:
		conflict := refuse(ReasonCredentialConflict)
		conflict.Meaning = headerLimitMeaning(binding.HeaderFields())
		return conflict
	case !declared && ctx.Direction == TransferSeed &&
		uninterceptedPortEndpoint(ctx.Document, append(slices.Clone(keyPath[:2]), addressMember)...):
		return refuse(ReasonCredentialEndpointPort)
	}
	binding.EnvVar = name
	decision := declaredReference(ctx, binding)
	if !declared && codexVariableName.MatchString(name) {
		decision.Binding = &binding
	}
	return decision
}

// remoteMCPHost parses an MCP server URL that names its https host literally:
// a plain DNS name with no userinfo, query or fragment, and no reference or
// dollar expansion. It returns the lower-cased host.
func remoteMCPHost(node *configdecode.TransferValue) (string, bool) {
	if node == nil || holdsReference(node.Scalar) ||
		strings.Contains(node.Scalar, "$") ||
		strings.ContainsFunc(node.Scalar, func(character rune) bool {
			return unicode.IsSpace(character) || unicode.IsControl(character)
		}) {
		return "", false
	}
	endpoint, err := url.Parse(node.Scalar)
	if err != nil || endpoint.Scheme != schemeHTTPS || endpoint.User != nil ||
		strings.ContainsAny(node.Scalar, "?#") {
		return "", false
	}
	host := strings.ToLower(endpoint.Hostname())
	if !plainDNSName.MatchString(host) || ambiguousHostSpelling(host) {
		return "", false
	}
	return host, true
}

// codexMCPServerURL parses an MCP server URL that names its https host
// literally: a plain DNS name with no userinfo, query or fragment, and no
// reference or dollar expansion.
func codexMCPServerURL(node *configdecode.TransferValue) (*url.URL, bool) {
	if _, ok := remoteMCPHost(node); !ok {
		return nil, false
	}
	endpoint, _ := url.Parse(node.Scalar)
	return endpoint, true
}

// codexReviewedMCPServer reports whether the entry is a reviewed remote server:
// exactly a fixed url and bearer_token_env_var.
func codexReviewedMCPServer(node *configdecode.TransferValue) bool {
	// Only a table has members, so two of them are the reviewed shape's.
	if node == nil || len(node.Members) != 2 {
		return false
	}
	address := lookupChild(node, "url")
	if _, ok := codexMCPServerURL(address); !ok {
		return false
	}
	bearer := lookupChild(node, keyCodexBearerEnvVar)
	return bearer != nil && bearer.Kind == configdecode.TransferString
}

// codexMCPServerDecision admits a reviewed server and leaves every other server
// entry to the user tier.
func codexMCPServerDecision(node *configdecode.TransferValue) Decision {
	if codexReviewedMCPServer(node) {
		return allow()
	}
	return unreviewed()
}

// codexMCPServerEffect names a reviewed server and its URL in the import
// summary, since the URL path may hold a token; another entry is judged like
// any other server.
func codexMCPServerEffect(
	_ []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if codexReviewedMCPServer(node) {
		return loosensByChoice("connects to " + inASCII(lookupChild(node, "url").Scalar))
	}
	return mcpServerEffect(nil, node, document)
}

// codexQueryParamsDecision admits a provider's query_params table when it holds
// members; it decides none of them, so the parameter rows judge each member and
// the query-table shape rule does not judge the table as a whole.
func codexQueryParamsDecision(node *configdecode.TransferValue) Decision {
	// Only a table has members.
	if len(node.Members) == 0 {
		return refuse(ReasonValueOutsideDomain)
	}
	decision := allow()
	decision.ChildrenDecided = true
	return decision
}

// codexAPIVersionDecision admits the api-version query parameter with a
// version-shaped value. The row is spelled api-version, so the unsupported
// settings row still judges every other member of the table below it.
func codexAPIVersionDecision(node *configdecode.TransferValue) Decision {
	if !codexAPIVersion.MatchString(node.Scalar) {
		return refuseNonString(node)
	}
	return allow()
}
