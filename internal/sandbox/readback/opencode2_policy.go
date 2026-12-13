package readback

// The opencode2 transfer policy is the reviewed authorization table for
// opencode2's config files. Its rows were probed against opencode2 v2.2.5 (the
// evidence in plans/2026-12-03-strict-transfer-task0.md §2); they describe the
// supported schema context, not a version boundary. The tree's post-GA fixture
// is 2.2.6, so the current release must be re-probed (`opencode debug config`,
// `opencode debug agents`) before this comment or a fixture claims it.
//
// Reading a path does not authorize it. A row's domain is checked even when a
// user pattern admits the path, and the shape rules still refuse a recognizable
// credential inside a reviewed value. An excluded path is credential-bearing and
// no tier can admit it; an unreviewed path needs the user tier.
//
// The v1 `permission` object, `plugin` array, `snapshot` switch, and
// `compaction.reserved` value are accepted as aliases of their v2 spellings.
// Both spellings of one pair inside one document are ambiguous and refuse.

import (
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

const opencode2Revision = "opencode2/2026-12-03"

// The policy's repeated schema names, kept as constants so the table stays a
// table rather than a scatter of string literals.
const (
	opencode2KeyProvider     = "provider"
	opencode2KeyOptions      = "options"
	opencode2KeyModels       = "models"
	opencode2KeyAPIKey       = "apiKey"
	opencode2KeyHeaders      = "headers"
	opencode2KeyShell        = "shell"
	opencode2KeyWebsearch    = "websearch"
	opencode2KeyAgent        = "agent"
	opencode2KeyPermission   = "permission"
	opencode2KeyPermissions  = "permissions"
	opencode2KeyPlugin       = "plugin"
	opencode2KeyPlugins      = "plugins"
	opencode2KeySnapshot     = "snapshot"
	opencode2KeySnapshots    = "snapshots"
	opencode2KeyCompaction   = "compaction"
	opencode2KeyInput        = "input"
	opencode2KeyOutput       = "output"
	opencode2KeyModel        = "model"
	opencode2KeySmallModel   = "small_model"
	opencode2KeyDefaultAgent = "default_agent"
	opencode2KeyFormatter    = "formatter"
	opencode2KeyLSP          = "lsp"
	opencode2KeyName         = "name"
	opencode2KeyBaseURL      = "baseURL"
	opencode2KeyCost         = "cost"
	opencode2KeyInterleaved  = "interleaved"
	opencode2KeyBuffer       = "buffer"
	opencode2KeyShare        = "share"
	opencode2KeyMCP          = "mcp"
	opencode2KeyNPM          = "npm"
	opencode2KeyLimit        = "limit"
	opencode2KeyReserved     = "reserved"
	opencode2KeyModalities   = "modalities"
	opencode2KeyReasoning    = "reasoning"
	opencode2KeyRandom       = "random"
	opencode2KeyAuto         = "auto"
	opencode2BoolTrue        = "true"
	opencode2BoolFalse       = "false"
)

// opencode2SchemaURLs are the two schema URLs the reviewed rows cite.
var opencode2SchemaURLs = []string{
	"https://opencode.ai/config.json",
	"https://v2.opencode.ai/config.json",
}

var (
	opencode2ProviderIDPattern = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,63}$`)
	opencode2ModelIDPattern    = regexp.MustCompile(`^[A-Za-z0-9~][A-Za-z0-9._:@/~-]{0,127}$`)
	opencode2MCPNamePattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	opencode2NPMPackagePattern = regexp.MustCompile(
		`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*(@[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?)?$`,
	)
)

// opencode2ShellNames are the standard shells the `shell` row names.
var opencode2ShellNames = []string{"bash", "zsh", "sh", "fish", "dash", "ksh"}

// opencode2PermissionActions are the v2 action names observed on v2.2.5. The
// three names that looked like a separate policy vocabulary (mcp.use,
// plugin.use, integration.connect) are deliberately absent until verified.
var opencode2PermissionActions = []string{
	"browser", "edit", "execute", "external_directory", "glob", "grep",
	"opencode_list_mcp_resources", "opencode_read_mcp_resource", "provider.use",
	"question", "read", opencode2KeyShell, "skill", "skill.use", "subagent", "tool.use",
	"webfetch", opencode2KeyWebsearch, "*",
}

// opencode2PermissionV1Aliases are the v1 keys that translate onto a v2 action.
var opencode2PermissionV1Aliases = []string{"bash", "write", "patch", "task"}

// opencode2PermissionResourcePunctuation is the bounded glob/command alphabet a
// permission pattern may use. `{`, `}`, and `$` are absent on purpose: they
// begin a reference form (G1).
const opencode2PermissionResourcePunctuation = " *?[]!-_./\\:=,@+"

// opencode2Policy is the reviewed opencode2 table. The catalogue is the pinned
// models.dev snapshot; a refresh widens an id domain and authorizes no new path.
type opencode2Policy struct {
	catalogue *modelsdev.Catalogue
}

func opencode2TransferPolicy() TransferPolicy {
	return &opencode2Policy{catalogue: modelsdev.Pin()}
}

func (*opencode2Policy) Name() string     { return "opencode2" }
func (*opencode2Policy) Revision() string { return opencode2Revision }

// FileSupported reports the seedable files: opencode.json and opencode.jsonc.
// config.json is a merged-unit member inspected through InspectUnitMember but
// never seeded; json5/yaml/yml siblings are outside the unit.
func (*opencode2Policy) FileSupported(path string) bool {
	switch baseName(path) {
	case "opencode.json", "opencode.jsonc":
		return true
	}
	return false
}

func baseName(path string) string {
	if index := strings.LastIndexAny(path, `/\`); index >= 0 {
		return path[index+1:]
	}
	return path
}

// opencode2SpellingPairs is the one v1/v2 pair table: the structural scan
// derives its spellings from it, so a pair is added in one place.
var opencode2SpellingPairs = [][2]string{
	{opencode2KeyPermission, opencode2KeyPermissions},
	{opencode2KeyPlugin, opencode2KeyPlugins},
	{opencode2KeySnapshot, opencode2KeySnapshots},
	{"compaction.reserved", "compaction.buffer"},
}

// SpellingPairs names the v1/v2 spellings so the unit pass can detect one
// spelling in one merged file and the other in a sibling.
func (*opencode2Policy) SpellingPairs() [][2]string {
	return opencode2SpellingPairs
}

// opencode2RootNames are the structural root members the policy reviews. They
// are static names; a root member outside this set is candidate-controlled.
var opencode2RootNames = []string{
	"$schema",
	opencode2KeyProvider,
	opencode2KeyModel,
	opencode2KeySmallModel,
	"enabled_providers",
	"disabled_providers",
	opencode2KeyWebsearch,
	opencode2KeyPermission,
	opencode2KeyPermissions,
	opencode2KeyShell,
	opencode2KeyShare,
	opencode2KeyDefaultAgent,
	opencode2KeyCompaction,
	opencode2KeySnapshot,
	opencode2KeySnapshots,
	opencode2KeyFormatter,
	opencode2KeyLSP,
	opencode2KeyMCP,
	opencode2KeyPlugin,
	opencode2KeyPlugins,
	opencode2KeyAgent,
}

// opencode2ProviderMemberNames are the reviewed provider-entry members.
var opencode2ProviderMemberNames = []string{
	opencode2KeyNPM, opencode2KeyName, opencode2KeyOptions, opencode2KeyModels,
}

// opencode2ProviderOptionNames are the reviewed provider-options members.
var opencode2ProviderOptionNames = []string{
	opencode2KeyBaseURL, opencode2KeyAPIKey, "setCacheKey", opencode2KeyHeaders,
}

// opencode2ModelEntryNames are the reviewed model-entry members.
var opencode2ModelEntryNames = []string{
	opencode2KeyName,
	"attachment",
	opencode2KeyReasoning,
	"tool_call",
	opencode2KeyCost,
	opencode2KeyLimit,
	opencode2KeyModalities,
	"family",
	opencode2KeyInterleaved,
	opencode2KeyHeaders,
	opencode2KeyOptions,
}

// opencode2MCPEntryNames are the structural MCP-entry members. The entry and
// its members stay unreviewed, but their names are the harness's own, so a
// diagnostic may name them while the server id becomes <key N>.
var opencode2MCPEntryNames = []string{
	"type", "command", "args", "url", "enabled", "env", "headers",
	"oauth", "timeout",
}

// opencode2CompactionMemberNames are the reviewed compaction members.
var opencode2CompactionMemberNames = []string{
	opencode2KeyAuto, "prune", opencode2KeyReserved, opencode2KeyBuffer,
}

// opencode2AgentMemberNames are the structural agent-entry members.
var opencode2AgentMemberNames = []string{
	opencode2KeyModel, "temperature", "top_p", "prompt", "description", "tools",
	opencode2KeyPermission, opencode2KeyPermissions, "steps", "disable",
}

// StaticSegment reports whether path's final segment is a name the policy
// defines, rather than a candidate-controlled value. Provider, model, MCP
// server, and agent ids, permission resources, and plugin selectors are values,
// so they are never static even when the policy accepts them.
func (p *opencode2Policy) StaticSegment(path []string) bool {
	if len(path) == 0 {
		return false
	}
	if len(path) == 1 {
		return slicesContainsString(opencode2RootNames, path[0])
	}
	switch path[0] {
	case opencode2KeyProvider:
		return opencode2ProviderStatic(path)
	case opencode2KeyWebsearch:
		return len(path) == 2 && path[1] == opencode2KeyProvider
	case opencode2KeyPermission:
		return len(path) == 2 && opencode2V1PermissionKey(path[1])
	case opencode2KeyPermissions:
		return len(path) == 3 && opencode2PermissionRuleMember(path[2])
	case opencode2KeyCompaction:
		return len(path) == 2 && slicesContainsString(opencode2CompactionMemberNames, path[1])
	case opencode2KeyMCP:
		return len(path) == 3 && slicesContainsString(opencode2MCPEntryNames, path[2])
	case opencode2KeyAgent:
		if len(path) == 3 {
			return slicesContainsString(opencode2AgentMemberNames, path[2])
		}
		return len(path) == 5 && path[2] == opencode2KeyPermissions &&
			opencode2PermissionRuleMember(path[4])
	}
	return false
}

func opencode2ProviderStatic(path []string) bool {
	switch len(path) {
	case 2:
		return false // the provider id is candidate-controlled
	case 3:
		return slicesContainsString(opencode2ProviderMemberNames, path[2])
	case 4:
		switch path[2] {
		case opencode2KeyOptions:
			return slicesContainsString(opencode2ProviderOptionNames, path[3])
		case opencode2KeyModels:
			return false // the model id is candidate-controlled
		}
	case 5:
		return path[2] == opencode2KeyModels &&
			slicesContainsString(opencode2ModelEntryNames, path[4])
	case 6:
		if path[2] != opencode2KeyModels {
			return false
		}
		switch path[4] {
		case opencode2KeyCost:
			return slicesContainsString(opencode2CostMembers, path[5])
		case opencode2KeyLimit:
			return slicesContainsString(opencode2LimitMembers, path[5])
		case opencode2KeyModalities:
			return path[5] == opencode2KeyInput || path[5] == opencode2KeyOutput
		case opencode2KeyInterleaved:
			return path[5] == "field"
		}
	}
	return false
}

// opencode2PermissionRuleMember reports a v2 rule member name.
func opencode2PermissionRuleMember(member string) bool {
	switch member {
	case "action", "resource", "effect":
		return true
	}
	return false
}

// opencode2Spelling returns the v2 spelling of a policy path and reports
// whether the input used a v1 spelling. Only structural positions are mapped,
// so a provider or model id that happens to spell a pair member is untouched.
func opencode2Spelling(path []string) ([]string, bool) {
	if len(path) == 0 {
		return path, false
	}
	normalized := append([]string(nil), path...)
	changed := false
	switch path[0] {
	case opencode2KeyPermission:
		normalized[0] = opencode2KeyPermissions
		changed = true
	case opencode2KeyPlugin:
		normalized[0] = opencode2KeyPlugins
		changed = true
	case opencode2KeySnapshot:
		normalized[0] = opencode2KeySnapshots
		changed = true
	case opencode2KeyCompaction:
		if len(path) >= 2 && path[1] == opencode2KeyReserved {
			normalized[1] = opencode2KeyBuffer
			changed = true
		}
	case opencode2KeyAgent:
		if len(path) >= 3 && path[len(path)-1] == opencode2KeyPermission {
			normalized[len(path)-1] = opencode2KeyPermissions
			changed = true
		}
	}
	return normalized, changed
}

// DecidesContainer and Decides share one table: a container row authorizes the
// container only, and every child is decided at its own path.
func (p *opencode2Policy) DecidesContainer(
	path []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	return p.Decides(path, node, ctx)
}

func (p *opencode2Policy) Decides(
	path []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(path) == 0 {
		return opencode2Unreviewed()
	}
	switch path[0] {
	case "$schema":
		return opencode2SchemaRow(path, node)
	case opencode2KeyProvider:
		return p.providerRow(path, node, ctx)
	case opencode2KeyModel, opencode2KeySmallModel:
		return p.modelReferenceOK(path, node, ctx)
	case "enabled_providers", "disabled_providers":
		return p.providerListRow(path, node, ctx)
	case opencode2KeyWebsearch:
		return p.websearchRow(path, node, ctx)
	case opencode2KeyPermission:
		return p.permissionV1Row(path, node)
	case opencode2KeyPermissions:
		return p.permissionV2Row(path, node, ctx)
	case opencode2KeyShell:
		if len(path) == 1 {
			return opencode2ShellRow(node)
		}
	case opencode2KeyShare:
		if len(path) == 1 {
			return opencode2EnumRow(node, "manual", opencode2KeyAuto, "disabled")
		}
	case opencode2KeyDefaultAgent:
		if len(path) == 1 {
			return opencode2EnumRow(node, "build", "plan")
		}
	case opencode2KeyCompaction:
		return p.compactionRow(path, node)
	case opencode2KeySnapshot, opencode2KeySnapshots:
		if len(path) == 1 {
			return opencode2BooleanRow(node)
		}
	case opencode2KeyFormatter, opencode2KeyLSP:
		if len(path) == 1 {
			return opencode2BooleanOnlyRow(node)
		}
	case opencode2KeyMCP:
		if len(path) == 1 {
			return opencode2ContainerRow(node)
		}
		return p.mcpEntryAllowed(path, node, ctx)
	case opencode2KeyPlugin, opencode2KeyPlugins:
		return p.pluginRow(path, node, ctx)
	}
	return opencode2Unreviewed()
}

func (p *opencode2Policy) providerRow(
	path []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(path) == 1 {
		return opencode2ContainerRow(node)
	}
	if decision := p.providerIDOK(path, node, nil); decision.Disposition != Allow {
		return decision
	}
	if len(path) == 2 {
		return opencode2ContainerRow(node)
	}
	switch path[2] {
	case opencode2KeyNPM:
		if len(path) == 3 {
			return p.npmMatchesProvider(path, node)
		}
	case opencode2KeyName:
		if len(path) == 3 {
			return p.displayNameAllowed(path, node)
		}
	case opencode2KeyOptions:
		return p.providerOptionsRow(path, node, ctx)
	case opencode2KeyModels:
		return p.modelsRow(path, node)
	}
	return opencode2Unreviewed()
}

func (p *opencode2Policy) providerOptionsRow(
	path []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(path) == 3 {
		return opencode2ContainerRow(node)
	}
	member := path[3]
	switch member {
	case opencode2KeyBaseURL:
		if len(path) == 4 {
			return p.baseURLAllowed(path, node, ctx)
		}
	case opencode2KeyAPIKey:
		if len(path) == 4 {
			return opencode2APIKeyDecision(node)
		}
	case "setCacheKey":
		if len(path) == 4 {
			return opencode2BooleanRow(node)
		}
	}
	if opencode2ExcludedMember(member) {
		return opencode2Refuse(ReasonExcludedPath)
	}
	return opencode2Unreviewed()
}

func (p *opencode2Policy) modelsRow(
	path []string, node *configdecode.TransferValue,
) Decision {
	if len(path) == 3 {
		return opencode2ContainerRow(node)
	}
	return p.modelEntryRow(path, node)
}

func (p *opencode2Policy) modelEntryRow(
	path []string, node *configdecode.TransferValue,
) Decision {
	modelID := path[3]
	if !opencode2ModelIDPattern.MatchString(modelID) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if len(path) == 4 {
		return opencode2ContainerRow(node)
	}
	switch path[4] {
	case opencode2KeyName:
		if len(path) == 5 {
			return p.displayNameAllowed(path, node)
		}
	case "attachment", opencode2KeyReasoning, "tool_call":
		if len(path) == 5 {
			return opencode2BooleanRow(node)
		}
	case opencode2KeyCost:
		return opencode2ModelCostRow(path, node)
	case opencode2KeyLimit:
		return opencode2ModelLimitRow(path, node)
	case opencode2KeyModalities:
		return opencode2ModalitiesRow(path, node)
	case "family":
		if len(path) == 5 {
			return opencode2FamilyRow(node, p.catalogue)
		}
	case opencode2KeyInterleaved:
		return opencode2InterleavedRow(path, node)
	case opencode2KeyHeaders:
		return opencode2Refuse(ReasonExcludedPath)
	case opencode2KeyOptions:
		return opencode2ModelOptionsRow(path, node)
	}
	return opencode2Unreviewed()
}

// opencode2CostMembers are the model cost fields the row names; an unknown
// member is dropped by opencode2 and stays unreviewed here.
var opencode2CostMembers = []string{
	opencode2KeyInput,
	opencode2KeyOutput,
	"cache_read",
	"cache_write",
	"input_audio",
	"output_audio",
	opencode2KeyReasoning,
}

// opencode2LimitMembers are the model limit fields the row names.
var opencode2LimitMembers = []string{"context", opencode2KeyOutput, opencode2KeyInput}

func opencode2ModelCostRow(path []string, node *configdecode.TransferValue) Decision {
	switch {
	case len(path) == 5:
		return opencode2ContainerRow(node)
	case len(path) == 6 && slicesContainsString(opencode2CostMembers, path[5]):
		return opencode2NumberRow(node, 0, 1000)
	}
	return opencode2Unreviewed()
}

func opencode2ModelLimitRow(path []string, node *configdecode.TransferValue) Decision {
	switch {
	case len(path) == 5:
		return opencode2ContainerRow(node)
	case len(path) == 6 && slicesContainsString(opencode2LimitMembers, path[5]):
		return opencode2IntegerRow(node, 0, 100_000_000)
	}
	return opencode2Unreviewed()
}

func opencode2ModelOptionsRow(path []string, node *configdecode.TransferValue) Decision {
	if len(path) == 5 {
		return opencode2ContainerRow(node)
	}
	if len(path) >= 6 && opencode2ExcludedMember(path[5]) {
		return opencode2Refuse(ReasonExcludedPath)
	}
	return opencode2Unreviewed()
}

func opencode2ModalitiesRow(path []string, node *configdecode.TransferValue) Decision {
	if len(path) == 5 {
		return opencode2ContainerRow(node)
	}
	if len(path) == 6 && (path[5] == opencode2KeyInput || path[5] == opencode2KeyOutput) {
		return opencode2ContainerRow(node)
	}
	if len(path) == 7 {
		if path[5] != opencode2KeyInput && path[5] != opencode2KeyOutput {
			return opencode2Refuse(ReasonValueOutsideDomain)
		}
		return opencode2EnumRow(node, "text", "image", "audio", "video", "pdf")
	}
	return opencode2Unreviewed()
}

func opencode2InterleavedRow(path []string, node *configdecode.TransferValue) Decision {
	if len(path) == 5 {
		if node.Kind == configdecode.TransferObject {
			return opencode2Allow()
		}
		if node.Kind == configdecode.TransferBool && node.Scalar == opencode2BoolTrue {
			return opencode2Allow()
		}
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if len(path) == 6 && path[5] == "field" {
		return opencode2EnumRow(node, "reasoning_content", "reasoning_details")
	}
	return opencode2Unreviewed()
}

func opencode2FamilyRow(node *configdecode.TransferValue, catalogue *modelsdev.Catalogue) Decision {
	if node.Kind != configdecode.TransferString || !catalogue.HasFamily(node.Scalar) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

func (p *opencode2Policy) compactionRow(
	path []string, node *configdecode.TransferValue,
) Decision {
	if len(path) == 1 {
		return opencode2ContainerRow(node)
	}
	if len(path) != 2 {
		return opencode2Unreviewed()
	}
	switch path[1] {
	case opencode2KeyAuto, "prune":
		return opencode2BooleanRow(node)
	case opencode2KeyReserved, opencode2KeyBuffer:
		return opencode2CompactionBufferRow(node)
	}
	return opencode2Unreviewed()
}

func opencode2CompactionBufferRow(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferNumber {
		if value, ok := opencode2Integer(node); ok && value >= 0 && value <= 1_000_000 {
			return opencode2Allow()
		}
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if node.Kind == configdecode.TransferString {
		percent, ok := strings.CutSuffix(node.Scalar, "%")
		if ok && opencode2CanonicalPercent(percent) {
			return opencode2Allow()
		}
	}
	return opencode2Refuse(ReasonValueOutsideDomain)
}

func (p *opencode2Policy) permissionV1Row(
	path []string, node *configdecode.TransferValue,
) Decision {
	if len(path) == 1 {
		if node.Kind != configdecode.TransferObject {
			return opencode2Refuse(ReasonValueOutsideDomain)
		}
		return opencode2Allow()
	}
	if !opencode2V1PermissionKey(path[1]) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	switch len(path) {
	case 2:
		if node.Kind == configdecode.TransferObject {
			return opencode2Allow()
		}
		return opencode2EffectRow(node)
	case 3:
		if !permissionResourceAllowed(path[2]) {
			return opencode2Refuse(ReasonValueOutsideDomain)
		}
		return opencode2EffectRow(node)
	default:
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
}

func (p *opencode2Policy) permissionV2Row(
	path []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(path) == 1 {
		if node.Kind != configdecode.TransferArray {
			return opencode2Refuse(ReasonValueOutsideDomain)
		}
		return opencode2Allow()
	}
	if len(path) == 2 {
		if node.Kind != configdecode.TransferObject {
			return opencode2Refuse(ReasonValueOutsideDomain)
		}
		return opencode2Allow()
	}
	return p.permissionRuleAllowed(path, node, ctx)
}

// permissionRuleAllowed validates one v2 rule member: exactly action, resource,
// and effect, with a bounded action set and resource alphabet.
func (p *opencode2Policy) permissionRuleAllowed(
	path []string, node *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	if len(path) != 3 {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	switch path[2] {
	case "action":
		return opencode2V2ActionRow(node)
	case "resource":
		if node.Kind == configdecode.TransferString && permissionResourceAllowed(node.Scalar) {
			return opencode2Allow()
		}
		return opencode2Refuse(ReasonValueOutsideDomain)
	case "effect":
		return opencode2EffectRow(node)
	}
	return opencode2Refuse(ReasonValueOutsideDomain)
}

func opencode2V2ActionRow(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferString &&
		slicesContainsString(opencode2PermissionActions, node.Scalar) {
		return opencode2Allow()
	}
	return opencode2Refuse(ReasonValueOutsideDomain)
}

func opencode2V1PermissionKey(key string) bool {
	return slicesContainsString(opencode2PermissionActions, key) ||
		slicesContainsString(opencode2PermissionV1Aliases, key)
}

func opencode2EffectRow(node *configdecode.TransferValue) Decision {
	return opencode2EnumRow(node, "allow", "ask", "deny")
}

func permissionResourceAllowed(resource string) bool {
	for _, r := range resource {
		if unicode.IsLetter(r) || unicode.IsDigit(r) ||
			strings.ContainsRune(opencode2PermissionResourcePunctuation, r) {
			continue
		}
		return false
	}
	return true
}

// mcpEntryAllowed keeps every remote and local MCP entry unreviewed until the
// D7 URL list is written, and excludes the credential-bearing members no tier
// can admit.
func (p *opencode2Policy) mcpEntryAllowed(
	path []string, _ *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	if len(path) >= 2 && !opencode2MCPNamePattern.MatchString(path[1]) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if len(path) >= 3 && opencode2ExcludedMember(path[2]) {
		return opencode2Refuse(ReasonExcludedPath)
	}
	return opencode2Unreviewed()
}

func (p *opencode2Policy) pluginRow(
	path []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(path) == 1 {
		if node.Kind != configdecode.TransferArray {
			return opencode2Refuse(ReasonValueOutsideDomain)
		}
		return opencode2Unreviewed()
	}
	if len(path) == 2 {
		return p.pluginSelectorAllowed(path, node, ctx)
	}
	return opencode2Unreviewed()
}

// pluginSelectorAllowed keeps a valid npm registry package unreviewed so the
// user tier decides whether to transfer it, and refuses the code-loading forms
// (file:, git+, URL, path, range, object) outright.
func (p *opencode2Policy) pluginSelectorAllowed(
	_ []string, node *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	if node.Kind != configdecode.TransferString || !opencode2NPMPackagePattern.MatchString(node.Scalar) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Unreviewed()
}

func (p *opencode2Policy) websearchRow(
	path []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(path) == 1 {
		return opencode2ContainerRow(node)
	}
	if len(path) == 2 && path[1] == opencode2KeyProvider {
		return p.websearchProviderDecision(node, ctx)
	}
	return opencode2Unreviewed()
}

func (p *opencode2Policy) websearchProviderDecision(
	node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if node.Kind == configdecode.TransferBool && node.Scalar == opencode2BoolFalse {
		return opencode2Allow()
	}
	if node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if node.Scalar == opencode2KeyRandom {
		return opencode2Allow()
	}
	return p.providerReferenceDecision(node.Scalar, ctx)
}

func (p *opencode2Policy) providerListRow(
	path []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(path) == 1 {
		if node.Kind != configdecode.TransferArray {
			return opencode2Refuse(ReasonValueOutsideDomain)
		}
		return opencode2Allow()
	}
	if len(path) != 2 || node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return p.providerReferenceDecision(node.Scalar, ctx)
}

// providerIDOK validates a provider id: the snapshot's character class, anchored
// on a letter so the derived <ID>_API_KEY is an identifier. 302ai and a_b are
// known refusals; a 65-character id exceeds the bound.
func (p *opencode2Policy) providerIDOK(
	path []string, _ *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	if len(path) < 2 || !opencode2ProviderIDPattern.MatchString(path[1]) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

func (p *opencode2Policy) npmMatchesProvider(
	path []string, node *configdecode.TransferValue,
) Decision {
	if len(path) < 3 || node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	providerID := path[1]
	provider, known := p.catalogue.ProviderFor(providerID)
	if !known {
		if node.Scalar == "@ai-sdk/openai-compatible" {
			return opencode2Allow()
		}
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if provider.NPM != "" && node.Scalar == provider.NPM {
		return opencode2Allow()
	}
	return opencode2Refuse(ReasonValueOutsideDomain)
}

// baseURLAllowed accepts a URL whose path is empty, "/", or a snapshot API
// path, with no userinfo, query, or fragment. Plain http is accepted only for a
// loopback host or the sandbox's host gateway, for every provider (O6).
func (p *opencode2Policy) baseURLAllowed(
	path []string, node *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	if len(path) < 2 || node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	parsed, err := url.Parse(node.Scalar)
	if err != nil || parsed.Host == "" {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	requestPath := strings.TrimSuffix(parsed.Path, "/")
	if !p.baseURLPathAllowed(requestPath) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	switch parsed.Scheme {
	case "https":
		return opencode2Allow()
	case "http":
		if opencode2LocalHost(parsed.Hostname()) {
			return opencode2Allow()
		}
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Refuse(ReasonValueOutsideDomain)
}

func (p *opencode2Policy) baseURLPathAllowed(path string) bool {
	if path == "" {
		return true
	}
	for _, provider := range p.catalogue.Providers {
		if strings.TrimSuffix(provider.APIPath, "/") == path {
			return true
		}
	}
	return false
}

// opencode2LocalHost reports a loopback host or the sandbox's host gateway.
func opencode2LocalHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.EqualFold(host, "host.microsandbox.internal") {
		return true
	}
	address := net.ParseIP(host)
	return address != nil && address.IsLoopback()
}

// modelReferenceOK accepts <provider>/<model> split at the first slash, where
// the provider is declared in the document or the snapshot, and the model is in
// the document's provider or the snapshot.
func (p *opencode2Policy) modelReferenceOK(
	_ []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	providerID, modelID, found := strings.Cut(node.Scalar, "/")
	if !found || providerID == "" || modelID == "" {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if !opencode2ProviderIDPattern.MatchString(providerID) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if !p.providerKnown(providerID, ctx) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if !p.modelKnown(providerID, modelID, ctx) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

func (p *opencode2Policy) providerReferenceDecision(id string, ctx *PolicyContext) Decision {
	if !opencode2ProviderIDPattern.MatchString(id) || !p.providerKnown(id, ctx) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

func (p *opencode2Policy) providerKnown(providerID string, ctx *PolicyContext) bool {
	if ctx != nil && ctx.Document != nil && opencode2DocumentProvider(ctx.Document, providerID) != nil {
		return true
	}
	_, known := p.catalogue.ProviderFor(providerID)
	return known
}

func (p *opencode2Policy) modelKnown(providerID, modelID string, ctx *PolicyContext) bool {
	if ctx != nil && ctx.Document != nil {
		if provider := opencode2DocumentProvider(ctx.Document, providerID); provider != nil {
			if models := opencode2ObjectMember(provider, opencode2KeyModels); models != nil &&
				opencode2ObjectMember(models, modelID) != nil {
				return true
			}
		}
	}
	return p.catalogue.HasModel(providerID, modelID)
}

func (p *opencode2Policy) displayNameAllowed(
	_ []string, node *configdecode.TransferValue,
) Decision {
	if node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	runes := []rune(node.Scalar)
	if len(runes) > 64 {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	for _, r := range runes {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return opencode2Refuse(ReasonValueOutsideDomain)
		}
	}
	return opencode2Allow()
}

// Compare reports the G4 groups. A path not named here is not held fixed.
func (p *opencode2Policy) Compare(path []string) CompareMode {
	normalized, _ := opencode2Spelling(path)
	if len(normalized) == 0 {
		return CompareNone
	}
	switch normalized[0] {
	case opencode2KeyPermissions:
		return CompareOrderedGroup
	case opencode2KeyPlugins,
		opencode2KeyShell,
		opencode2KeyShare,
		opencode2KeyDefaultAgent,
		opencode2KeyFormatter,
		opencode2KeyLSP:
		return CompareExact
	case opencode2KeyMCP:
		if len(normalized) >= 2 {
			return CompareExact
		}
	case opencode2KeyProvider:
		if len(normalized) >= 3 && normalized[2] == opencode2KeyNPM {
			return CompareExact
		}
		if len(normalized) >= 4 && normalized[2] == opencode2KeyOptions &&
			(normalized[3] == opencode2KeyBaseURL || normalized[3] == opencode2KeyAPIKey) {
			return CompareExact
		}
	case opencode2KeyAgent:
		if len(normalized) >= 3 && normalized[len(normalized)-1] == opencode2KeyPermissions {
			return CompareOrderedGroup
		}
	}
	return CompareNone
}

// Consent names the D8 approval a write-back needs for a path: a new provider
// entry, a provider-target row, or a new apiKey. A model-target row's provider id
// comes from its value, so the walk passes the node. Host is left empty: the
// write-back comparison (Task 8) resolves the merged endpoint host, and EnvVar
// from the candidate binding.
func (p *opencode2Policy) Consent(path []string, node *configdecode.TransferValue) (Consent, bool) {
	normalized, _ := opencode2Spelling(path)
	if len(normalized) == 0 {
		return Consent{}, false
	}
	switch {
	case len(normalized) == 2 && normalized[0] == opencode2KeyProvider:
		return Consent{
			Kind:     ConsentProvider,
			Provider: normalized[1],
			Host:     "",
			EnvVar:   "",
		}, true
	case len(normalized) >= 4 && normalized[0] == opencode2KeyProvider &&
		normalized[2] == opencode2KeyOptions && normalized[3] == opencode2KeyAPIKey:
		return Consent{
			Kind:     ConsentAPIKey,
			Provider: normalized[1],
			Host:     "",
			EnvVar:   "",
		}, true
	case len(normalized) == 1 && (normalized[0] == opencode2KeyModel || normalized[0] == opencode2KeySmallModel):
		if node == nil || node.Kind != configdecode.TransferString {
			return Consent{}, false
		}
		providerID, _, found := strings.Cut(node.Scalar, "/")
		if !found || providerID == "" {
			return Consent{}, false
		}
		return Consent{Kind: ConsentProvider, Provider: providerID, Host: "", EnvVar: ""}, true
	case len(normalized) == 2 && normalized[0] == opencode2KeyWebsearch && normalized[1] == opencode2KeyProvider:
		return opencode2WebsearchConsent(node)
	}
	return Consent{}, false
}

// opencode2WebsearchConsent names the provider a websearch.provider value
// selects. false, opencode2KeyRandom, and an empty string name none.
func opencode2WebsearchConsent(node *configdecode.TransferValue) (Consent, bool) {
	if node == nil || node.Kind != configdecode.TransferString ||
		node.Scalar == opencode2KeyRandom || node.Scalar == "" {
		return Consent{}, false
	}
	return Consent{Kind: ConsentProvider, Provider: node.Scalar, Host: "", EnvVar: ""}, true
}

// SpellingConflict scans the structural parents where a v1/v2 pair is legal:
// the root, and any agent.<name> object. The root holds every pair in the
// table; the agent-scoped permission pair is checked separately because its
// parent is the agent entry. A provider or model id named like a pair is
// untouched.
func (p *opencode2Policy) SpellingConflict(document *configdecode.TransferDocument) bool {
	if document == nil || document.Root == nil || document.Root.Kind != configdecode.TransferObject {
		return false
	}
	root := document.Root
	for _, pair := range p.SpellingPairs() {
		if opencode2MemberPathExists(root, pair[0]) && opencode2MemberPathExists(root, pair[1]) {
			return true
		}
	}
	agents := opencode2ObjectMember(root, opencode2KeyAgent)
	if agents == nil || agents.Kind != configdecode.TransferObject {
		return false
	}
	for _, agent := range agents.Members {
		if agent.Value.Kind != configdecode.TransferObject {
			continue
		}
		if opencode2ObjectMember(agent.Value, opencode2KeyPermission) != nil &&
			opencode2ObjectMember(agent.Value, opencode2KeyPermissions) != nil {
			return true
		}
	}
	return false
}

// SpellingHolders reports the decoded paths of the conflicting pair a document
// holds, the v2 spelling's path first when it holds both, so a member can be
// attributed through a path it actually holds.
func (p *opencode2Policy) SpellingHolders(document *configdecode.TransferDocument) [][]string {
	if document == nil || document.Root == nil || document.Root.Kind != configdecode.TransferObject {
		return nil
	}
	root := document.Root
	for _, pair := range p.SpellingPairs() {
		v1, v2 := opencode2MemberPathExists(root, pair[0]), opencode2MemberPathExists(root, pair[1])
		if v1 && v2 {
			return [][]string{{pair[1]}, {pair[0]}}
		}
	}
	agents := opencode2ObjectMember(root, opencode2KeyAgent)
	if agents == nil || agents.Kind != configdecode.TransferObject {
		return nil
	}
	for _, agent := range agents.Members {
		if agent.Value.Kind != configdecode.TransferObject {
			continue
		}
		v1 := opencode2ObjectMember(agent.Value, opencode2KeyPermission) != nil
		v2 := opencode2ObjectMember(agent.Value, opencode2KeyPermissions) != nil
		if v1 && v2 {
			return [][]string{
				{opencode2KeyAgent, agent.Key, opencode2KeyPermissions},
				{opencode2KeyAgent, agent.Key, opencode2KeyPermission},
			}
		}
	}
	return nil
}

func opencode2MemberPathExists(node *configdecode.TransferValue, spelling string) bool {
	current := node
	for segment := range strings.SplitSeq(spelling, ".") {
		if current == nil || current.Kind != configdecode.TransferObject {
			return false
		}
		current = opencode2ObjectMember(current, segment)
		if current == nil {
			return false
		}
	}
	return true
}

// opencode2CanonicalPercent reports a bare decimal 1-99 with no leading zero or
// sign, so "01%" and "+1%" refuse.
func opencode2CanonicalPercent(percent string) bool {
	if percent == "" || percent[0] < '1' || percent[0] > '9' {
		return false
	}
	for _, r := range percent[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	value, err := strconv.Atoi(percent)
	return err == nil && value >= 1 && value <= 99
}

func opencode2SchemaRow(path []string, node *configdecode.TransferValue) Decision {
	if len(path) != 1 || node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	if slicesContainsString(opencode2SchemaURLs, node.Scalar) {
		return opencode2Allow()
	}
	return opencode2Refuse(ReasonValueOutsideDomain)
}

func opencode2ShellRow(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	for _, shell := range opencode2ShellNames {
		if node.Scalar == shell || node.Scalar == "/bin/"+shell || node.Scalar == "/usr/bin/"+shell {
			return opencode2Allow()
		}
	}
	return opencode2Refuse(ReasonValueOutsideDomain)
}

func opencode2APIKeyDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferString {
		return opencode2Refuse(ReasonExcludedPath)
	}
	if form, name, isReference := referenceName(node.Scalar); isReference {
		if form == ReferenceFile || form == ReferenceUnterminated {
			return opencode2Refuse(ReasonUnauthorizedReference)
		}
		if form != ReferenceNone && (name != "" || form == ReferenceUnterminated) {
			return Decision{Disposition: AuthorizedReference, Reason: ""}
		}
	}
	if opencode2EnumLookingAPIKey(node.Scalar) {
		return opencode2Refuse(ReasonExcludedPath)
	}
	return Decision{Disposition: StaticCredential, Reason: ""}
}

// opencode2EnumLookingAPIKey reports a value a finite-domain rule would accept;
// at a credential path it is indistinguishable from a mistyped credential, so it
// refuses rather than becoming a secret placeholder.
func opencode2EnumLookingAPIKey(value string) bool {
	switch value {
	case opencode2BoolTrue, opencode2BoolFalse, "null", "allow", "ask", "deny":
		return true
	}
	return false
}

// opencode2ExcludedMember reports a credential-bearing member name. Under any
// options object these members pass to the provider SDK, so they are excluded
// rather than unreviewed.
func opencode2ExcludedMember(member string) bool {
	switch member {
	case opencode2KeyHeaders, opencode2KeyAPIKey, "oauth", "environment", "clientSecret":
		return true
	}
	return looksLikeSecretShapedKey(member)
}

func opencode2BooleanRow(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferBool {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

// opencode2BooleanOnlyRow accepts a boolean and refuses the object form, which
// configures commands rather than a switch.
func opencode2BooleanOnlyRow(node *configdecode.TransferValue) Decision {
	return opencode2BooleanRow(node)
}

func opencode2EnumRow(node *configdecode.TransferValue, allowed ...string) Decision {
	if node.Kind != configdecode.TransferString || !slicesContainsString(allowed, node.Scalar) {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

func opencode2NumberRow(node *configdecode.TransferValue, minimum, maximum float64) Decision {
	if node.Kind != configdecode.TransferNumber {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	value, err := strconv.ParseFloat(node.Scalar, 64)
	if err != nil || value < minimum || value > maximum {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

func opencode2IntegerRow(node *configdecode.TransferValue, minimum, maximum int64) Decision {
	if node.Kind != configdecode.TransferNumber {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	value, ok := opencode2Integer(node)
	if !ok || value < minimum || value > maximum {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

func opencode2Integer(node *configdecode.TransferValue) (int64, bool) {
	value, err := strconv.ParseInt(node.Scalar, 10, 64)
	return value, err == nil
}

func opencode2ContainerRow(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferObject && node.Kind != configdecode.TransferArray {
		return opencode2Refuse(ReasonValueOutsideDomain)
	}
	return opencode2Allow()
}

func opencode2Allow() Decision { return Decision{Disposition: Allow, Reason: ""} }

func opencode2Unreviewed() Decision { return Decision{Disposition: Unreviewed, Reason: ""} }

func opencode2Refuse(reason TransferRefusalReason) Decision {
	return Decision{Disposition: Refuse, Reason: reason}
}

func slicesContainsString(values []string, candidate string) bool {
	return slices.Contains(values, candidate)
}

// opencode2DocumentProvider returns the provider entry a document declares.
func opencode2DocumentProvider(document *configdecode.TransferDocument, providerID string) *configdecode.TransferValue {
	if document == nil || document.Root == nil {
		return nil
	}
	providers := opencode2ObjectMember(document.Root, opencode2KeyProvider)
	return opencode2ObjectMember(providers, providerID)
}

// opencode2ObjectMember returns an object member's value, or nil when node is
// not an object or has no such member.
func opencode2ObjectMember(node *configdecode.TransferValue, key string) *configdecode.TransferValue {
	if node == nil || node.Kind != configdecode.TransferObject {
		return nil
	}
	for _, member := range node.Members {
		if member.Key == key {
			return member.Value
		}
	}
	return nil
}
