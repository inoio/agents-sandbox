package transfer

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// Direction is which way a config transfer moves: the first-run seed copies a
// host file into the sandbox's managed config, the write-back copies the
// session's managed config back to the host scope.
type Direction int

const (
	TransferSeed Direction = iota
	TransferWriteBack
)

// TransferReason is the value-free class of a transfer refusal.
type TransferReason string

const (
	ReasonHarnessUnsupported TransferReason = "harness-unsupported"
	ReasonUnsupportedFormat  TransferReason = "unsupported-format"
	ReasonInvalidSyntax      TransferReason = "invalid-syntax"
	ReasonAmbiguousDocument  TransferReason = "ambiguous-document"
	// ReasonSplitMCPServer marks an MCP server that two members give an endpoint.
	ReasonSplitMCPServer     TransferReason = "split-mcp-server"
	ReasonUnsupportedFile    TransferReason = "unsupported-file"
	ReasonUnsupportedPath    TransferReason = "unsupported-path"
	ReasonExcludedPath       TransferReason = "excluded-path"
	ReasonValueOutsideDomain TransferReason = "value-outside-domain"
	// ReasonOmittedEntryChanged marks an entry that changed after the user was asked about it.
	ReasonOmittedEntryChanged TransferReason = "omitted-entry-changed"
	//nolint:gosec // G101: a reason code, not a credential
	ReasonCredentialUnclassified TransferReason = "credential-unclassified"
	ReasonMCPHeaderUnsupported   TransferReason = "mcp-header-unsupported"
	// ReasonCredentialEndpointPort marks a credential for an https endpoint on
	// a port the runtime substitutes no secret on.
	//nolint:gosec // G101: a reason code, not a credential
	ReasonCredentialEndpointPort TransferReason = "credential-endpoint-port"
	//nolint:gosec // G101: a reason code, not a credential
	ReasonCredentialConflict    TransferReason = "credential-conflict"
	ReasonDependencyMissing     TransferReason = "dependency-missing"
	ReasonUnauthorizedReference TransferReason = "unauthorized-reference"
	ReasonWriteBackChanged      TransferReason = "writeback-changed"
	ReasonBaselineMissing       TransferReason = "baseline-missing"
	ReasonLimitExceeded         TransferReason = "limit-exceeded"
)

// Disposition is what a policy decides for one entry.
type Disposition int

const (
	// Allow admits the entry; its value is still shape-checked.
	Allow Disposition = iota
	// Refuse refuses the entry with the decision's reason.
	Refuse
	// Unreviewed leaves the entry to the user path tier.
	Unreviewed
	// StaticCredential marks a literal credential the transfer replaces with
	// its secret placeholder.
	StaticCredential
	// AuthorizedReference marks a declared, host-scope-checked reference.
	AuthorizedReference
)

// Decision is a policy's answer for one entry.
type Decision struct {
	Disposition Disposition
	Reason      TransferReason
	// Binding names the credential a StaticCredential or AuthorizedReference
	// decision binds, and the secret a refusal for a missing declaration
	// lacks; nil otherwise.
	Binding *CredentialBinding
	// ChildrenDecided marks a container whose every child a row decides, or a
	// leaf whose domain holds no credential, so the shape rules, which go by the
	// key's wording, do not apply to it.
	//exhaustruct:optional
	ChildrenDecided bool
	// Meaning replaces the reason's generic meaning in a refusal; empty keeps
	// it. It never holds a value of the document.
	//exhaustruct:optional
	Meaning string
	// CredentialHelper marks a refused command that yields a credential. A
	// write-back never saves it: it leaves it out, and refuses only a changed one
	// that a user pattern covers.
	//exhaustruct:optional
	CredentialHelper bool
	// LeftOutSetting marks an unreviewed value of a row the write-back names and
	// leaves out as a reviewed independent setting, rather than offering it as an
	// unknown setting.
	//exhaustruct:optional
	LeftOutSetting bool
}

// CredentialBinding is what a credential path binds: the provider, the
// env-var name of its secret, the hosts the secret is scoped to, and the
// provider endpoint host those scopes cover.
type CredentialBinding struct {
	Provider string
	EnvVar   string
	Hosts    []string
	Host     string
	// Prefix is what a header value holds in front of the credential, such as
	// "Bearer "; it stays in the installed value.
	//exhaustruct:optional
	Prefix string
	// HeaderField is the one request header the secret is substituted into,
	// empty for any.
	//exhaustruct:optional
	HeaderField string
	// KeyHeaders are the headers a key outside a header is limited to, empty
	// for any.
	//exhaustruct:optional
	KeyHeaders []string
	// RenamedTo, when set, is the member that names EnvVar in place of the
	// literal credential, for a harness that expands no placeholder.
	//exhaustruct:optional
	RenamedTo string
	// Form is the spelling of a reference.
	//exhaustruct:optional
	Form ReferenceForm
}

// HeaderFields returns the headers the binding's secret is limited to, empty
// for any.
func (b CredentialBinding) HeaderFields() []string {
	if b.HeaderField != "" {
		return []string{b.HeaderField}
	}
	return b.KeyHeaders
}

// PolicyContext is what a policy may consult beyond the entry itself.
type PolicyContext struct {
	Direction Direction
	// Path is the file path of the document being walked, as TransferRequest
	// names it.
	Path     string
	Document *configdecode.TransferDocument
	// DeclaredEnvVars maps a declared secret's env-var name to the hosts its
	// declaration scopes.
	DeclaredEnvVars map[string][]string
	// HeaderScopes are the declarations limited to header fields.
	//exhaustruct:optional
	HeaderScopes map[string]envsecret.HeaderScope
	// LiteralPlaceholders names the declared secrets whose placeholder is
	// envsecret.PlaceholderFor(name). A ${NAME} reference reaches only those:
	// the harness sends it verbatim, and the runtime substitutes only a
	// declaration's placeholder.
	LiteralPlaceholders map[string]bool
	// UnitDocuments are the other documents the harness merges with Document.
	UnitDocuments []*configdecode.TransferDocument
	// Baseline is the recorded start effect, when a write-back asks whether a
	// provider is new.
	//exhaustruct:optional
	Baseline EffectFingerprint
	// Current is the current launch config, when a write-back asks whether a
	// provider is new.
	//exhaustruct:optional
	Current *configdecode.TransferDocument
	// LeftOut are the paths this walk left out of its files before walking, so
	// a policy can still tell a value referred to one of them.
	//exhaustruct:optional
	LeftOut [][]string
	// Unattended is true when no terminal can ask about a setting the user
	// tier leaves open, so a policy may refuse an optional entry to be left out
	// and reported instead of failing its unit.
	//exhaustruct:optional
	Unattended bool
}

// CompareMode is how the write-back compares a path with the baseline.
type CompareMode int

const (
	CompareNone CompareMode = iota
	// CompareExact requires the value to equal the baseline's.
	CompareExact
	// CompareEndpoint requires an endpoint to equal the baseline's even when
	// its value is otherwise unreviewed.
	CompareEndpoint
	// CompareOrderedGroup requires the ordered group to equal the baseline's.
	CompareOrderedGroup
	// CompareAppend lets a list of values gain elements and refuses the loss
	// of any element the baseline holds.
	CompareAppend
	// CompareHeld lets the value change and refuses its removal.
	CompareHeld
	// CompareElements lets a list of values gain or lose elements; the
	// baseline records them so an addition is told from an unchanged element.
	CompareElements
)

// ConsentKind is what a write-back addition needs individual consent for.
type ConsentKind int

const (
	ConsentProvider ConsentKind = iota
	ConsentAPIKey
	ConsentMCP
	ConsentPlugin
	// ConsentPermission is a rule the agent may use without asking.
	ConsentPermission
	// ConsentPermissionMode is a default permission mode that asks less.
	ConsentPermissionMode
	// ConsentSecurity is a security-relevant setting changed on save, such as
	// codex's sandbox mode, approval policy or web search.
	ConsentSecurity
	// ConsentModelMove moves an opencode2 model to another provider: Provider
	// is the new one and Integration the old one. Codex's model_provider
	// switch reuses the kind, which names the moved provider.
	ConsentModelMove
	// ConsentMCPCommand adds an opencode2 local MCP server command: Integration
	// carries the command.
	ConsentMCPCommand
	// ConsentProfileMove switches codex's active profile: Provider is the new
	// and Integration the old profile, empty when none was active.
	ConsentProfileMove
	// ConsentProfiles is the change of codex's profiles table a save asks
	// about as one part.
	ConsentProfiles
)

// Consent is one individual consent a write-back change needs.
type Consent struct {
	Kind     ConsentKind
	Provider string
	Host     string
	// Integration is the reviewed endpoint, exact package selector, the
	// setting a ConsentSecurity changes, or the old provider of a
	// ConsentModelMove.
	Integration string
	// EnvVar is the env-var name a ConsentAPIKey grants, so the apply step can
	// write that secret declaration. A ConsentProvider leaves it empty.
	EnvVar string
	// Effect says what a ConsentSecurity change lets the agent do, empty when
	// the setting name suffices.
	//exhaustruct:optional
	Effect string
	// Profiles is what a ConsentProfiles ask names: for each profile whose
	// settings the session changed, the keys that changed below it, and for a
	// changed sandbox_mode, approval_policy or web_search key also the new
	// value and what the policy's rows word it does. Empty for every other
	// consent kind.
	//exhaustruct:optional
	Profiles string
}

// TransferPolicy is a harness's reviewed transfer policy: which files it
// transfers and, per decoded key path, what it admits.
type TransferPolicy interface {
	Name() string
	HarnessVersion() string
	FileSupported(path string) bool
	// UnitMember reports whether a host file belongs to the harness's transfer
	// unit: the files the harness reads together, all of which must pass for
	// any to install, including one the transfer never copies.
	UnitMember(path string) bool
	// SpellingPairs names each pair of spellings the harness normalizes to one
	// setting, as dotted key paths, v1 first; a unit carrying both refuses.
	SpellingPairs() [][2]string
	// StaticSegment reports whether the last segment of path is a member name
	// the policy names statically, which a refusal location always shows and the
	// member-key checks exempt.
	StaticSegment(path []string) bool
	Decides(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision
	Compare(path []string) CompareMode
}

// WriteBackPolicy is the part of a policy only the after-run write-back needs;
// a policy that implements it supports the write-back, and the seed never
// depends on it.
type WriteBackPolicy interface {
	TransferPolicy
	// Consent reports the individual consent a write-back change at path
	// needs; a model target names its provider in the value.
	Consent(path []string, node *configdecode.TransferValue, ctx *PolicyContext) (Consent, bool)
	// UnitFiles lists the home-relative paths of the files the harness reads
	// its config from, the unit the write-back reads.
	UnitFiles() []string
	// ManagedFile is the unit member the launcher reconciles its managed
	// config into, keeping the settings the agent writes there.
	ManagedFile() string
	// ProviderEntry is the path of a provider's entry, which a model target
	// naming the provider needs no consent for once the baseline holds it.
	ProviderEntry(provider string) []string
	// Dependencies lists other paths whose baseline values a saved change at
	// path requires to remain unchanged.
	Dependencies(path []string) [][]string
}

// WriteBackPolicyFor returns the harness's reviewed policy when it supports
// the write-back.
func WriteBackPolicyFor(agentName string) (WriteBackPolicy, bool) {
	// An unknown harness has a nil policy, which is no write-back policy.
	policy, _ := PolicyFor(agentName)
	writeBack, ok := policy.(WriteBackPolicy)
	return writeBack, ok
}

// transferPolicies registers each reviewed policy by harness name.
var transferPolicies = map[string]func() TransferPolicy{
	"opencode2":   opencode2TransferPolicy,
	"claude-code": claudeCodeTransferPolicy,
	"codex":       codexTransferPolicy,
	"pi":          piTransferPolicy,
}

// PolicyFor returns the reviewed transfer policy for a harness.
func PolicyFor(agentName string) (TransferPolicy, bool) {
	newPolicy, ok := transferPolicies[agentName]
	if !ok {
		return nil, false
	}
	return newPolicy(), true
}

// TransferRequest is one file to transfer.
type TransferRequest struct {
	Path    string
	Content []byte
	// Policy is the non-nil reviewed harness policy, resolved by the caller.
	Policy       TransferPolicy
	Direction    Direction
	UserPatterns []keypattern.Pattern
	// DeclaredEnvVars maps a declared secret's env-var name to the hosts its
	// declaration scopes.
	DeclaredEnvVars map[string][]string
	// HeaderScopes are the declarations limited to header fields.
	//exhaustruct:optional
	HeaderScopes map[string]envsecret.HeaderScope
	// LiteralPlaceholders names the declared secrets whose placeholder is
	// envsecret.PlaceholderFor(name). A ${NAME} reference reaches only those:
	// the harness sends it verbatim, and the runtime substitutes only a
	// declaration's placeholder.
	LiteralPlaceholders map[string]bool
	// UnitDocuments are the parsed documents of the other files the harness
	// merges with this one: a name one of them declares resolves here too.
	UnitDocuments []*configdecode.TransferDocument
	// LeftOut are the paths of the settings the user switched off in this file
	// (ReviewImport): they are removed before the walk, with the tables that
	// empties. A remaining setting may mention them.
	//exhaustruct:optional
	LeftOut [][]string
	// PlainTextApprovals approve exact occurrences to copy with a colliding
	// credential's value as plain text.
	//exhaustruct:optional
	PlainTextApprovals []PlainTextOccurrence
	// collectPlainTextCollisions reports static collisions on the result instead
	// of refusing them, so ReviewImport can ask about them.
	//exhaustruct:optional
	collectPlainTextCollisions bool
	// PruneHooks, when set, is the fingerprint of the hooks table the user
	// reviewed (ReviewHooks): the handlers not among KeptHooks are removed before
	// the walk. A table that changed since, or a kept handler that can no longer
	// run, refuses the file.
	//exhaustruct:optional
	PruneHooks string
	// KeptHooks are the positions (Hook.Position) of the handlers the user
	// selected.
	//exhaustruct:optional
	KeptHooks []int
	// PrunePlugins, when its Fingerprint is set, removes the plugin entries the
	// user left out after ReviewPlugins.
	//exhaustruct:optional
	PrunePlugins PluginSelection
	// PruneCommands, when its Fingerprint is set, removes the local MCP server
	// entries the user left out, or the review blocked, after ReviewCommands.
	//exhaustruct:optional
	PruneCommands CommandSelection
	// HookScripts decides the scripts the pruned hooks may call, as the review did.
	HookScripts HookScripts
	// SetAsideUnreviewed removes each unreviewed setting the user did not
	// authorize from the content instead of refusing the file for it, and lists
	// it in TransferResult.SetAside. Every other setting is still decided with
	// the whole file in view.
	//exhaustruct:optional
	SetAsideUnreviewed bool
	// authorizeAll walks as if the user had authorized every unreviewed
	// setting, which leaves what the walk refuses in any case.
	//exhaustruct:optional
	authorizeAll bool
	// Unattended is true when no terminal can ask the user about an unreviewed
	// setting; a policy may leave such an optional entry out instead of refusing
	// its unit.
	//exhaustruct:optional
	Unattended bool
	// Baseline is the recorded start effect, when a write-back asks whether a
	// credential is unchanged.
	//exhaustruct:optional
	Baseline EffectFingerprint
}

// HeaderSecret is one request header whose literal credential a transfer
// stores as a secret for Host, limited to HeaderFields (empty for any header).
type HeaderSecret struct {
	Path         []string
	Host         string
	HeaderFields []string
}

// TransferRefusal is one value-free refusal.
type TransferRefusal struct {
	Reason TransferReason
	// Location is rendered for display: a key name that is safe to print or
	// "<key N>". It never holds a value.
	Location []string
	// Offset is the byte offset in the input, -1 when the refusal has none.
	Offset int
	// Meaning replaces the reason's generic meaning; empty keeps it.
	//exhaustruct:optional
	Meaning string
	// Collision names the occurrence of a credential's value that causes an
	// excluded-path refusal and where the credential comes from.
	//exhaustruct:optional
	Collision *Collision
	// Lacks is the secret a bare variable name refers to and nothing declares,
	// when the name can be shown.
	//exhaustruct:optional
	Lacks *CredentialBinding
	// path is the decoded path of the refused setting, nil for a refusal of the
	// whole file.
	//exhaustruct:optional
	path []string
	// keys are the walked keys Location is rendered from, until it is.
	//exhaustruct:optional
	keys []int
}

// CredentialReference is a declared, host-scope-checked reference the walker
// accepted at a credential path. Host is the provider endpoint the declaration
// had to cover, and Form the reference's spelling, which for ${NAME} needs the
// declaration's placeholder to be that literal.
type CredentialReference struct {
	Path     []string
	Provider string
	EnvVar   string
	Hosts    []string
	Host     string
	Form     ReferenceForm
	// HeaderFields are the headers the reference is sent in, empty for any.
	//exhaustruct:optional
	HeaderFields []string
}

// BoundBy reports whether the declarations still bind the reference the way the
// walker accepted it: hosts maps each usable declaration to its host scopes,
// headers holds those limited to header fields, and literal names those whose
// placeholder is ${NAME}, as
// envsecret.DeclaredForTransfer reports them.
func (r CredentialReference) BoundBy(
	hosts map[string][]string, headers map[string]envsecret.HeaderScope, literal map[string]bool,
) bool {
	// An undeclared name has no scopes, so none covers the host.
	scopes, _ := scopesFor(hosts, headers, r.EnvVar, r.HeaderFields)
	return (r.Form != ReferenceDollar || literal[r.EnvVar]) && len(coveringScopes(scopes, r.Host)) > 0
}

// TransferResult is what a transfer produced. Content is set only when nothing
// refused.
type TransferResult struct {
	Content []byte
	// Original is the parsed document before any credential replacement;
	// Installed is the replaced document Content encodes, set with Content.
	Original  *configdecode.TransferDocument
	Installed *configdecode.TransferDocument
	// Credentials holds the literal replacements; References the declared
	// references the walker accepted.
	Credentials  []readback.Credential
	References   []CredentialReference
	Dependencies []string
	Refusals     []TransferRefusal
	// Declarable holds the decoded path of each unsupported-path refusal, in
	// refusal order: what the user tier could authorize.
	Declarable []DeclarablePath
	// Missing names the secret each {env:NAME} reference lacks, in document
	// order; the seed may offer to create them.
	Missing  []MissingSecret
	Approved [][]string
	// DroppedState holds the path of each piece of the harness's own state the
	// walk removed.
	DroppedState [][]string
	// SetAside holds the topmost path of each unreviewed setting left out under
	// TransferRequest.SetAsideUnreviewed, and of each credential helper.
	// Original still holds them; Installed and Content never do.
	SetAside [][]string
	// UnreviewedSettings holds the topmost paths of the unreviewed settings left
	// out under TransferRequest.SetAsideUnreviewed that the write-back may offer
	// as chosen lines: rows the policy leaves out and credential helpers are
	// excluded.
	UnreviewedSettings [][]string
	// removedCredentials are the values that may be credentials of the settings
	// TransferRequest.LeftOut removes, which Residue looks for too.
	removedCredentials []locatedCredential
	// stored are the literal credentials the walk classified, also of a walk
	// that refuses and so replaces none.
	stored []HeaderSecret
	// storedValues are those credentials themselves, of any length.
	storedValues []string
	// PlainTextProviders names the providers whose credential literal equals
	// the provider name and stays in the installed config as plain text.
	PlainTextProviders []string
	// PlainTextCollisions are the unapproved occurrences of a credential value
	// beside the credential itself.
	//exhaustruct:optional
	PlainTextCollisions []PlainTextCollision
	// renamedPaths pairs each member a credential renamed with its new path.
	renamedPaths [][2][]string
}

// MissingSecret is a secret a reference needs and nothing declares:
// the env-var name, the host it would be sent to, the headers it would be
// limited to (empty for any), and the path of the reference.
type MissingSecret struct {
	EnvVar       string
	Host         string
	HeaderFields []string
	Path         []string
}

// DeclarablePath is an unreviewed path the walk refused: its decoded key path,
// and whether it holds a container, whose descendants a pattern must name too.
type DeclarablePath struct {
	Path      []string
	Container bool
}

// staticLocation is a literal credential the walk accepted, with its value in
// memory, for the replacement.
type staticLocation struct {
	path    []string
	value   string
	binding CredentialBinding
}

// transferWalk is what the walk collected.
type transferWalk struct {
	// removedCredentials is TransferResult.removedCredentials.
	removedCredentials []locatedCredential
	document           *configdecode.TransferDocument
	refusals           []TransferRefusal
	statics            []staticLocation
	references         []CredentialReference
	approved           [][]string
	// approvedSeen indexes approved by approvedKey, so recording stays linear.
	approvedSeen       map[string]bool
	declarable         []DeclarablePath
	missing            []MissingSecret
	droppedState       [][]string
	setAside           [][]string
	unreviewedSettings [][]string
	// keys are the member names the walk visited, in document order.
	keys []walkedKey
}

// walkedKey is one visited member name, kept until a refusal location needs it.
type walkedKey struct {
	path  []string
	named bool
}

// stateDropper is the optional policy role that removes what a harness keeps in
// its config beside the user's settings. It returns the paths to report.
type stateDropper interface {
	DropState(document *configdecode.TransferDocument) [][]string
}

// fileDecider is the optional policy role that decides a walked document at the
// file's own terms, after its members walked: the whole-file composition rules
// beside — pi composes a provider entry only beside what it reads — and the
// members a harness's file schema requires beside a copy that holds nothing
// else. Its refusals append to the members', so neither pre-empts the other.
type fileDecider interface {
	fileDecide(filePath string, document *configdecode.TransferDocument) []TransferRefusal
}

// Transfer walks one file through its harness's non-nil policy and the user path tier
// and, when nothing refuses, returns the content to install.
func Transfer(req TransferRequest) TransferResult {
	walk := walkTransfer(req.Policy, req)
	//exhaustruct:ignore // Content, credentials, and dependencies are set once nothing refused
	result := TransferResult{
		Original:   walk.document,
		Refusals:   walk.refusals,
		Approved:   walk.approved,
		Declarable: walk.declarable,
		Missing:    walk.missing,

		DroppedState:       walk.droppedState,
		SetAside:           walk.setAside,
		UnreviewedSettings: walk.unreviewedSettings,
	}
	for _, static := range walk.statics {
		result.storedValues = append(result.storedValues, static.value)
		// A literal bound to no secret refuses and stores nothing.
		if len(static.binding.Hosts) > 0 {
			result.stored = append(result.stored, HeaderSecret{
				Path: static.path, Host: static.binding.Hosts[0], HeaderFields: static.binding.HeaderFields(),
			})
		}
	}
	if len(walk.refusals) > 0 {
		return result
	}
	result.Original = cloneTransferDocument(walk.document)
	removeSettings(walk.document, walk.setAside)
	credentials, collisions, refusal, replaced := replaceStaticCredentials(
		req.Policy, walk.document, req.Path, walk.statics,
		collisionNameCredentials(req, result.Original, walk.removedCredentials),
		req.PlainTextApprovals, req.collectPlainTextCollisions)
	result.PlainTextCollisions = collisions
	if !replaced {
		result.Refusals = []TransferRefusal{refusal}
		return result
	}
	result.Credentials = credentials
	result.PlainTextProviders = plainTextProviders(walk.statics)
	for _, static := range walk.statics {
		if static.binding.RenamedTo == "" {
			// gomutants:disable-next-line INVERT_LOOP_CTRL reason="codex is the only policy that renames, and every static it accepts renames, so breaking here never skips a later rename"
			continue
		}
		renamed := append(slices.Clone(static.path[:len(static.path)-1]), static.binding.RenamedTo)
		result.renamedPaths = append(result.renamedPaths, [2][]string{slices.Clone(static.path), renamed})
	}
	result.removedCredentials = walk.removedCredentials
	result.References = walk.references
	// Encode fails only for a tree no parser produces, and the walk parsed this
	// one.
	result.Content, _ = configdecode.Encode(walk.document)
	result.Installed = walk.document
	result.Dependencies = ReferenceNamesExcept(req.Policy, nil, walk.document.Root)
	// ReferenceNamesExcept does not know a bare variable name, such as codex's env_key
	// or an opencode2 env list entry, as a reference.
	for _, reference := range walk.references {
		if reference.EnvVar != "" {
			result.Dependencies = append(result.Dependencies, reference.EnvVar)
		}
	}
	slices.Sort(result.Dependencies)
	result.Dependencies = slices.Compact(result.Dependencies)
	return result
}

// collisionNameCredentials are the values that hide a path segment in a
// collision refusal: the removed credentials' values, the other members'
// parsed documents, and this file's pre-removal parse, since a key may spell a
// value the walk removed.
func collisionNameCredentials(
	req TransferRequest, original *configdecode.TransferDocument, removed []locatedCredential,
) []string {
	credentials := collisionValues(removed)
	credentials = append(credentials, documentCredentials(append(slices.Clone(req.UnitDocuments), original)...)...)
	return credentials
}

// walkTransfer parses the file and walks it in document order, collecting
// every refusal.
func walkTransfer(policy TransferPolicy, req TransferRequest) transferWalk {
	//exhaustruct:ignore // the walk fills the rest
	walk := transferWalk{}
	format, known := configdecode.FormatFor(path.Base(req.Path))
	if !known || !policy.FileSupported(req.Path) {
		walk.refusals = []TransferRefusal{FileRefusal(ReasonUnsupportedFile)}
		return walk
	}
	document, err := configdecode.ParseTransfer(format, req.Content, readback.MaxHashedBytes)
	if err != nil {
		walk.refusals = []TransferRefusal{parseRefusal(err)}
		return walk
	}
	walk.document = document
	if dropper, ok := policy.(stateDropper); ok {
		walk.droppedState = dropper.DropState(document)
	}
	walk.removedCredentials = locatedCredentialsAt(document, req.LeftOut)
	for index := range walk.removedCredentials {
		walk.removedCredentials[index].provider = providerOfPath(policy, walk.removedCredentials[index].path)
	}
	changed := false
	if req.PruneHooks != "" {
		changed = EntryFingerprint(document, []string{keyHooks}) != req.PruneHooks ||
			!pruneHooks(document, req.HookScripts, req.KeptHooks)
	}
	if selection := req.PrunePlugins; selection.Fingerprint != "" {
		if pluginFingerprint(document) == selection.Fingerprint {
			prunePlugins(document, selection.Left)
		} else {
			changed = true
		}
	}
	if selection := req.PruneCommands; selection.Fingerprint != "" {
		if EntryFingerprint(document, []string{keyMCP}) == selection.Fingerprint {
			pruneCommands(document, selection.Left)
		} else {
			changed = true
		}
	}
	// After the pruning, whose fingerprints are of the whole file.
	removeSettings(document, req.LeftOut)
	if changed {
		walk.refusals = []TransferRefusal{
			{Reason: ReasonOmittedEntryChanged, Location: nil, Offset: document.Root.Offset},
		}
		return walk
	}
	if document.Root.Kind != configdecode.TransferObject {
		// A non-object root holds no path a pattern could authorize.
		walk.refusals = []TransferRefusal{
			{Reason: ReasonValueOutsideDomain, Location: nil, Offset: document.Root.Offset},
		}
		return walk
	}
	//exhaustruct:ignore // the root needs only the shape rules
	if !(&transferVisitor{walk: &walk}).admitsShape(nil, document.Root, true, "") {
		return walk
	}
	visitor := transferVisitor{
		policy:   policy,
		patterns: keypattern.NewSet(req.UserPatterns),
		context: &PolicyContext{
			Direction:           req.Direction,
			Path:                req.Path,
			Document:            document,
			DeclaredEnvVars:     req.DeclaredEnvVars,
			HeaderScopes:        req.HeaderScopes,
			LiteralPlaceholders: req.LiteralPlaceholders,
			UnitDocuments:       req.UnitDocuments,
			Baseline:            req.Baseline,
			LeftOut:             req.LeftOut,
			Unattended:          req.Unattended,
		},
		walk:               &walk,
		assumeAuthorized:   req.authorizeAll,
		at:                 nil,
		setAsideUnreviewed: req.SetAsideUnreviewed,
	}
	// gomutants:disable-next-line INVERT_NEGATIVES,INTEGER_DECREMENT,INTEGER_INCREMENT reason="the root is named, so no refusal ever reports its key offset"
	visitor.visitContainer(nil, nil, document.Root, memberName{key: "", named: true, offset: -1, own: false})
	// The file's own decisions past the members walked, only beside a members'
	// walk that refuses nothing: a refused member already refuses the file
	// whole, and its own refusal names what refused.
	if decider, ok := policy.(fileDecider); ok && len(walk.refusals) == 0 {
		walk.refusals = append(walk.refusals, walk.markPathRefusals(decider.fileDecide(req.Path, document))...)
	}
	walk.renderLocations(policy, req)
	return walk
}

// renderLocations names every refusal's location. It does nothing without a
// refusal, so that a clean walk collects no credentials.
func (w *transferWalk) renderLocations(policy TransferPolicy, req TransferRequest) {
	// gomutants:disable-next-line INTEGER_DECREMENT,BRANCH_IF reason="the early return only saves work: without a refusal there is no location to name"
	if len(w.refusals) == 0 {
		return
	}
	// Parsed afresh: a key may spell a value the walk removed from its document.
	format, _ := configdecode.FormatFor(path.Base(req.Path))
	original, _ := configdecode.ParseTransfer(format, req.Content, readback.MaxHashedBytes)
	credentials := documentCredentials(append(slices.Clone(req.UnitDocuments), original)...)
	shown := make([]string, len(w.keys))
	// unnamed numbers the keys a location hides, per document, in order.
	unnamed := 0
	for index, key := range w.keys {
		if key.named || showsKeyName(policy, key.path, credentials) {
			shown[index] = key.path[len(key.path)-1]
			continue
		}
		unnamed++
		shown[index] = "<key " + strconv.Itoa(unnamed) + ">"
	}
	for index, refusal := range w.refusals {
		for _, key := range refusal.keys {
			w.refusals[index].Location = append(w.refusals[index].Location, shown[key])
		}
		w.refusals[index].keys = nil
	}
}

// parseRefusal maps a parse error to its refusal. ParseTransfer reports every
// failure as a TransferError; anything else would refuse as invalid syntax
// without an offset.
func parseRefusal(err error) TransferRefusal {
	refusal := FileRefusal(ReasonInvalidSyntax)
	if transferErr, ok := errors.AsType[*configdecode.TransferError](err); ok {
		refusal.Offset = transferErr.Offset
		switch transferErr.Reason {
		case configdecode.TransferInvalidSyntax:
		case configdecode.TransferAmbiguousDocument:
			refusal.Reason = ReasonAmbiguousDocument
		case configdecode.TransferLimitExceeded:
			refusal.Reason = ReasonLimitExceeded
		case configdecode.TransferUnsupportedFormat:
			refusal.Reason = ReasonUnsupportedFormat
		}
	}
	return refusal
}

// markPathRefusals is where each file-level refusal's path lies among the
// walked keys: the walked keys are a path's segments, so the refusal renders
// from the same names the member refusals carry, or hides where a walked name
// is one of the credential values.
func (w *transferWalk) markPathRefusals(refusals []TransferRefusal) []TransferRefusal {
	for index, refusal := range refusals {
		for position, key := range w.keys {
			if PathWithin(refusal.path, key.path) {
				refusals[index].keys = append(refusals[index].keys, position)
			}
		}
	}
	return refusals
}

// transferVisitor walks one document.
type transferVisitor struct {
	policy   TransferPolicy
	patterns keypattern.Set
	context  *PolicyContext
	walk     *transferWalk
	// assumeAuthorized treats every path as user-authorized: a trial walk
	// below an offered container sets it to see what accepting the offer leaves.
	assumeAuthorized bool
	// setAsideUnreviewed is TransferRequest.SetAsideUnreviewed.
	setAsideUnreviewed bool
	// at is the decoded path of the node being decided.
	at []string
}

// segmentShower is the optional policy role that lets a refusal location print
// a member name no row spells, without exempting the key from the member-key
// checks.
type segmentShower interface {
	ShownSegment(path []string) bool
}

func shownSegment(policy TransferPolicy, path []string) bool {
	shower, ok := policy.(segmentShower)
	return ok && shower.ShownSegment(path)
}

// memberName is the member name a node sits under: its decoded key, whether
// the policy names it statically, and whether this node is the member's own
// value (an array element shares its array's member name but not its key).
type memberName struct {
	key    string
	named  bool
	offset int
	own    bool
}

// visitContainer walks a container's members or elements.
func (v *transferVisitor) visitContainer(
	decoded []string, rendered []int, node *configdecode.TransferValue, name memberName,
) {
	// Only a container reaches the walk.
	//exhaustive:ignore
	switch node.Kind {
	case configdecode.TransferObject:
		for _, member := range node.Members {
			childDecoded := append(slices.Clone(decoded), member.Key)
			named := v.policy.StaticSegment(childDecoded)
			childRendered := append(slices.Clone(rendered), len(v.walk.keys))
			v.walk.keys = append(v.walk.keys, walkedKey{path: childDecoded, named: named})
			v.visit(childDecoded, childRendered, member.Value,
				memberName{key: member.Key, named: named, offset: member.KeyOffset, own: true})
		}
	case configdecode.TransferArray:
		element := name
		// gomutants:disable-next-line STATEMENT_REMOVE reason="a key that refuses does so at its member's own visit, which returns before descending, and no reviewed array row is allowed while its elements are unreviewed, so the re-check refuses nothing new"
		element.own = false
		for _, child := range node.Elements {
			v.visit(decoded, rendered, child, element)
		}
	}
}

// showsKeyName reports whether a location may print the member name ending
// keyPath, which the policy does not name statically: a name the policy shows or
// a plain one, without a token run and holding none of the credentials.
func showsKeyName(policy TransferPolicy, keyPath, credentials []string) bool {
	name := keyPath[len(keyPath)-1]
	return (shownSegment(policy, keyPath) && !holdsOpaqueRun(name) || PrintableName(name)) &&
		!holdsAny(name, credentials)
}

// holdsAny reports whether name matches one of values.
func holdsAny(name string, values []string) bool {
	return slices.ContainsFunc(values, func(value string) bool { return collisionMatches(name, value) })
}

// refusesMemberKey records a refusal for a member name no policy names when it
// carries a reference or a secret-shaped value, or, on a path the user tier
// admits, when it names a stored secret. A dynamic key under a reviewed path
// (a provider id, a permission pattern) is the policy's to judge by name, so
// a deny rule for "*secret*" is not refused for its wording.
func (v *transferVisitor) refusesMemberKey(name memberName, rendered []int, tier bool) bool {
	// gomutants:disable-next-line EXPRESSION_REMOVE,INVERT_LOGICAL,BRANCH_IF reason="no reviewed opencode2 row names a key that holds a reference or a secret, and an element re-check refuses nothing its member did not (see visitContainer)"
	if name.named || !name.own {
		return false
	}
	switch {
	case holdsReference(name.key):
		v.refuse(ReasonUnauthorizedReference, rendered, name.offset)
	case secretshape.LooksLikeSecretValue(name.key):
		v.refuse(ReasonExcludedPath, rendered, name.offset)
	case tier && secretshape.NamesAStoredSecret(name.key):
		v.refuse(ReasonExcludedPath, rendered, name.offset)
	default:
		return false
	}
	return true
}

// shapeKey is the key the shape rules judge a leaf under: the member name when
// the policy names it or the user tier admits it, else none, so a reviewed
// dynamic key lends its wording to no value.
func shapeKey(name memberName, tier bool) string {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="no reviewed row allows a plain value under a key the shape rules read as a secret, so a named key's wording never changes a decision yet"
	if name.named || tier {
		return name.key
	}
	return ""
}

// visit decides one node and walks into an admitted container.
func (v *transferVisitor) visit(decoded []string, rendered []int, node *configdecode.TransferValue, name memberName) {
	v.at = decoded
	container := node.Kind == configdecode.TransferObject || node.Kind == configdecode.TransferArray
	decision := v.policy.Decides(decoded, node, v.context)
	tier := decision.Disposition == Unreviewed
	if decision.Disposition == Refuse {
		if decision.CredentialHelper && v.setAsideUnreviewed {
			v.setAsideHelper(decoded, container)
			return
		}
		v.refuse(decision.Reason, rendered, node.Offset)
		v.walk.refusals[len(v.walk.refusals)-1].Meaning = decision.Meaning
		if decision.Binding != nil {
			v.recordMissing(*decision.Binding, decoded)
		}
		return
	}
	if v.setsAside(decision, decoded, node, container) {
		return
	}
	// A key that refuses on its own wording is never offered as declarable.
	if v.refusesMemberKey(name, rendered, tier) {
		return
	}
	key := shapeKey(name, tier)
	if container && !name.own {
		// An array element is no table of its own: a list of name/value
		// records is judged per record.
		key = ""
	}
	if tier && !v.userAuthorized(decoded, container) {
		v.visitUnauthorized(decoded, rendered, node, name, container, key, decision.ChildrenDecided)
		return
	}
	switch decision.Disposition {
	case StaticCredential:
		binding := bindingOf(decision)
		v.walk.statics = append(v.walk.statics, staticLocation{
			path: slices.Clone(decoded), value: strings.TrimPrefix(node.Scalar, binding.Prefix), binding: binding,
		})
		return
	case AuthorizedReference:
		binding := bindingOf(decision)
		v.walk.references = append(v.walk.references, CredentialReference{
			Path: slices.Clone(decoded), Provider: binding.Provider, EnvVar: binding.EnvVar, Hosts: binding.Hosts,
			Host: binding.Host, Form: binding.Form, HeaderFields: binding.HeaderFields(),
		})
		return
	case Refuse, Allow, Unreviewed:
	}
	if !decision.ChildrenDecided && !v.admitsShape(rendered, node, container, key) {
		return
	}
	v.approve(decoded, tier)
	if container {
		v.visitContainer(decoded, rendered, node, name)
	}
}

// visitUnauthorized walks a table with consent for single members member by
// member, and refuses any other unreviewed node, offering its path where
// authorizing it would clear the refusal.
func (v *transferVisitor) visitUnauthorized(
	decoded []string, rendered []int, node *configdecode.TransferValue, name memberName, container bool, key string,
	childrenDecided bool,
) {
	// A path whose own shape refuses, or a container a descendant of which
	// would still refuse, is never offered: authorizing it could not clear the
	// refusal.
	if !childrenDecided && !v.admitsShape(rendered, node, container, key) {
		return
	}
	if v.authorizesMembers(decoded, node) {
		v.visitContainer(decoded, rendered, node, name)
		return
	}
	if v.descendantsRefuse(decoded, rendered, node, name) {
		return
	}
	v.refuse(ReasonUnsupportedPath, rendered, node.Offset)
	v.walk.declarable = append(v.walk.declarable, DeclarablePath{Path: slices.Clone(decoded), Container: container})
}

// setsAside records an unreviewed node that is left out rather than refused, and
// reports whether it did. A node inside a list has no path of its own to leave
// out, so it refuses.
func (v *transferVisitor) setsAside(
	decision Decision, decoded []string, node *configdecode.TransferValue, container bool,
) bool {
	if !v.setAsideUnreviewed || decision.Disposition != Unreviewed || v.userAuthorized(decoded, container) ||
		v.authorizesMembers(decoded, node) ||
		lookupMember(v.context.Document, decoded...) != node {
		return false
	}
	v.walk.setAside = append(v.walk.setAside, slices.Clone(decoded))
	if !decision.LeftOutSetting {
		v.walk.unreviewedSettings = append(v.walk.unreviewedSettings, slices.Clone(decoded))
	}
	return true
}

// setAsideHelper leaves the credential helper at the decoded path out. A helper
// inside a list has no path of its own, so the whole list is left out. One a
// user pattern covers is approved too, so the write-back holds it fixed.
func (v *transferVisitor) setAsideHelper(decoded []string, container bool) {
	path := slices.Clone(removablePath(v.context.Document, decoded))
	v.walk.setAside = append(v.walk.setAside, path)
	v.approve(path, v.userAuthorized(decoded, container))
}

// removablePath is decoded, a path the walk visited, cut at the first list on it.
func removablePath(document *configdecode.TransferDocument, decoded []string) []string {
	node := document.Root
	for index, name := range decoded {
		if node = lookupChild(node, name); node.Kind == configdecode.TransferArray {
			return decoded[:index+1]
		}
	}
	return decoded
}

// recordMissing records the secret that would satisfy the refusal just made, so
// the seed can offer to create it. A bare variable name is named in the refusal
// too, also when no secret may be offered for it.
func (v *transferVisitor) recordMissing(binding CredentialBinding, decoded []string) {
	if binding.Form == ReferenceVariable {
		v.walk.refusals[len(v.walk.refusals)-1].Lacks = &binding
		if !offerableSecretBinding(v.context.Direction, binding) {
			return
		}
	}
	v.walk.missing = append(v.walk.missing, MissingSecret{
		EnvVar: binding.EnvVar, Host: binding.Host, HeaderFields: binding.HeaderFields(),
		Path: slices.Clone(decoded),
	})
}

// descendantsRefuse walks an offered container's members as if its offer were
// accepted and, when any of them would still refuse, records those refusals in
// place of the offer and reports true. A leaf has no members to refuse.
func (v *transferVisitor) descendantsRefuse(
	decoded []string, rendered []int, node *configdecode.TransferValue, name memberName,
) bool {
	//exhaustruct:ignore // a trial walk only collects refusals
	trial := transferWalk{document: v.walk.document, keys: v.walk.keys}
	trialVisitor := *v
	trialVisitor.walk = &trial
	trialVisitor.assumeAuthorized = true
	trialVisitor.visitContainer(decoded, rendered, node, name)
	if len(trial.refusals) == 0 {
		return false
	}
	v.walk.refusals = append(v.walk.refusals, trial.refusals...)
	v.walk.missing = append(v.walk.missing, trial.missing...)
	v.walk.keys = trial.keys
	return true
}

// admitsShape applies the shape rules to a node under key, refusing it when
// they find a credential.
func (v *transferVisitor) admitsShape(
	rendered []int, node *configdecode.TransferValue, container bool, key string,
) bool {
	if container {
		return v.admitsContainer(rendered, node, key)
	}
	return v.admitsLeaf(rendered, node, key)
}

// approve records a path the user tier admitted, once: an array's elements
// share its path. A container is recorded too, so an empty one a pattern
// reaches is visible to the caller's containment check.
func (v *transferVisitor) approve(decoded []string, tier bool) {
	key := approvedKey(decoded)
	if !tier || v.walk.approvedSeen[key] {
		return
	}
	if v.walk.approvedSeen == nil {
		v.walk.approvedSeen = map[string]bool{}
	}
	v.walk.approvedSeen[key] = true
	v.walk.approved = append(v.walk.approved, slices.Clone(decoded))
}

// approvedKey spells a decoded path unambiguously: each segment is quoted.
func approvedKey(decoded []string) string {
	return fmt.Sprintf("%q", decoded)
}

// admitsLeaf applies the reference and shape rules to an admitted value leaf.
func (v *transferVisitor) admitsLeaf(rendered []int, node *configdecode.TransferValue, key string) bool {
	switch {
	case holdsReference(node.Scalar):
		v.refuse(ReasonUnauthorizedReference, rendered, node.Offset)
	case secretshape.EntryLeaksValue(key, transferToAny(node)):
		v.refuse(ReasonExcludedPath, rendered, node.Offset)
	default:
		return true
	}
	return false
}

// admitsContainer applies the shape rules a container carries as a whole: a
// command's flag and its credential argument, a name/value record whose name
// marks its value as a secret, or an env, header, or query table under key
// holding an entry its table rule does not clear.
func (v *transferVisitor) admitsContainer(rendered []int, node *configdecode.TransferValue, key string) bool {
	converted := transferToAny(node)
	elements, _ := converted.([]any)
	record, _ := converted.(map[string]any)
	if secretshape.ArgumentsLeakValue(elements) || slices.ContainsFunc(elements, secretshape.AssignmentLeaksValue) ||
		secretshape.NameValuePairLeaksValue(record) || secretshape.TableLeaksValue(key, record) {
		v.refuse(ReasonExcludedPath, rendered, node.Offset)
		return false
	}
	return true
}

// authorizesMembers reports whether a user pattern authorizes something inside
// the table at the decoded path. It never does for an empty table, which consent
// for a member would otherwise admit.
func (v *transferVisitor) authorizesMembers(decoded []string, node *configdecode.TransferValue) bool {
	return len(node.Members) > 0 && v.patterns.Below(decoded)
}

// userAuthorized reports whether a user pattern authorizes the node at the
// decoded path, or the walk assumes its offer accepted.
func (v *transferVisitor) userAuthorized(decoded []string, container bool) bool {
	if v.assumeAuthorized {
		return true
	}
	return v.patterns.Match(decoded, container)
}

func (v *transferVisitor) refuse(reason TransferReason, rendered []int, offset int) {
	v.walk.refusals = append(v.walk.refusals, TransferRefusal{
		Reason: reason, Location: nil, Offset: offset, keys: slices.Clone(rendered), path: slices.Clone(v.at),
	})
}

// holdsReference reports whether text carries a reference form, or the
// unterminated opening of one.
func holdsReference(text string) bool {
	return strings.Contains(text, referenceOpenDollar) || strings.Contains(text, referenceOpenEnv) ||
		strings.Contains(text, referenceOpenFile) || strings.Contains(text, referenceOpenIdentity)
}

// sandboxReferencePolicy marks reference values that resolve from the
// sandbox's own environment rather than a declared secret.
type sandboxReferencePolicy interface {
	sandboxReference(keyPath []string, value string) bool
}

// ReferenceNamesExcept returns the env-var names every ${NAME} and {env:NAME}
// reference in the value at keyPath names, sorted and unique, leaving out those
// the policy says resolve from the sandbox's environment.
func ReferenceNamesExcept(
	policy TransferPolicy, keyPath []string, node *configdecode.TransferValue,
) []string {
	skip := func([]string, string) bool { return false }
	if sandbox, ok := policy.(sandboxReferencePolicy); ok {
		skip = sandbox.sandboxReference
	}
	var names []string
	var visit func([]string, *configdecode.TransferValue)
	visit = func(path []string, value *configdecode.TransferValue) {
		switch value.Kind {
		case configdecode.TransferObject:
			for _, member := range value.Members {
				visit(append(slices.Clone(path), member.Key), member.Value)
			}
		case configdecode.TransferArray:
			for _, element := range value.Elements {
				visit(path, element)
			}
		case configdecode.TransferString:
			if !skip(path, value.Scalar) {
				names = append(names, namesIn(value.Scalar)...)
			}
		case configdecode.TransferNumber, configdecode.TransferBool, configdecode.TransferNull:
		}
	}
	visit(keyPath, node)
	slices.Sort(names)
	return slices.Compact(names)
}

// namesIn returns the names of the closed ${NAME} and {env:NAME} references in
// text.
func namesIn(text string) []string {
	var names []string
	for _, opening := range []string{referenceOpenDollar, referenceOpenEnv} {
		rest := text
		for {
			// A missing opening leaves nothing to close, so one check ends both.
			_, after, _ := strings.Cut(rest, opening)
			name, tail, closed := strings.Cut(after, "}")
			if !closed {
				break
			}
			if name != "" {
				names = append(names, name)
			}
			rest = tail
		}
	}
	return names
}

// transferToAny converts a transfer node to the decoded shape the shape rules
// read.
func transferToAny(node *configdecode.TransferValue) any {
	switch node.Kind {
	case configdecode.TransferObject:
		object := make(map[string]any, len(node.Members))
		for _, member := range node.Members {
			object[member.Key] = transferToAny(member.Value)
		}
		return object
	case configdecode.TransferArray:
		elements := make([]any, 0, len(node.Elements))
		for _, element := range node.Elements {
			elements = append(elements, transferToAny(element))
		}
		return elements
	case configdecode.TransferString:
		return node.Scalar
	case configdecode.TransferNumber:
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="ParseFloat treats every bit size but 32 as 64"
		number, err := strconv.ParseFloat(node.Scalar, 64)
		if err != nil {
			return node.Scalar
		}
		return number
	case configdecode.TransferBool:
		return node.Scalar == jsonTrue
	case configdecode.TransferNull:
	}
	return nil
}
