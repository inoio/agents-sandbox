// Package analyser turns the facts a finished learn-mode session established —
// the home read-back and the observation channel — into findings: evidence plus
// one or more proposed, scoped writes. It also applies them interactively.
// See specs/onboarding/learn-mode/findings-and-apply.md.
package analyser

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"sort"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// Scope is the config layer one write targets.
type Scope string

const (
	// ScopePerSlugUser is the trusted per-repo-slug user layer
	// (~/.config/agents-sandbox/<repo-slug>/). It is the learn-mode proposal's
	// default because it needs no approval gate, and it is shared by every
	// clone of the remote.
	ScopePerSlugUser Scope = "per-slug-user"
	// ScopeProject is the committed project layer. Learn mode never targets it;
	// config harden writes it through the project trust gate.
	ScopeProject Scope = "project"
)

// Kind is whether a finding needs configuration or observation to be emitted.
// config harden runs the config-only subset; the after-run analyser runs both.
type Kind string

const (
	KindConfig      Kind = "config"
	KindObservation Kind = "observation"
)

// Evidence is the observed basis for a finding: destinations, counts, and
// credential-bearing header NAMES — never a value.
type Evidence struct {
	Summary      string
	Destinations []string
	Denied       []string
	Count        int
	Succeeded    bool
	Channel      string   // "readback" | "proxy"
	HeaderFields []string // credential-bearing header names, never values
	// Digest tells apart evidence the summary cannot: a digest of what the
	// finding writes, so a decline holds only for the same write.
	Digest string
}

// canonicalEvidence is the ordering-stable rendering Evidence is hashed over.
// Its field order is the hash contract: reorder it and every stored decline
// stops matching.
type canonicalEvidence struct {
	Summary      string   `json:"summary"`
	Destinations []string `json:"destinations"`
	Denied       []string `json:"denied"`
	Count        int      `json:"count"`
	Succeeded    bool     `json:"succeeded"`
	Channel      string   `json:"channel"`
	HeaderFields []string `json:"headerFields"`
	// Digest is omitted when empty, so evidence without one keeps the hash
	// it had before the field existed.
	Digest string `json:"digest,omitempty"`
}

// Hash returns a stable sha256 hex digest of the evidence alone. It is
// insensitive to the order of the list fields, so two renderings of the same
// observation key the same decline.
func (e Evidence) Hash() string {
	canonical := canonicalEvidence{
		Summary:      e.Summary,
		Destinations: sortedCopy(e.Destinations),
		Denied:       sortedCopy(e.Denied),
		Count:        e.Count,
		Succeeded:    e.Succeeded,
		Channel:      e.Channel,
		HeaderFields: sortedCopy(e.HeaderFields),
		Digest:       e.Digest,
	}
	// Evidence holds only strings, numbers, and bools, so its canonical
	// rendering cannot fail to marshal.
	rendered, _ := json.Marshal(canonical)
	sum := sha256.Sum256(rendered)
	return hex.EncodeToString(sum[:])
}

// sortedCopy returns a sorted copy of values, leaving the caller's slice (and
// its order) untouched.
func sortedCopy(values []string) []string {
	copied := append([]string(nil), values...)
	sort.Strings(copied)
	return copied
}

// Write is one proposed edit, in its own scope: Text is the user-facing
// sentence the applier renders in the accept prompt, beside the finding's
// evidence, and never carries a secret value. Action is the one change it
// makes; a nil Action makes no machine change and exists only so the prompt
// renders Text.
type Write struct {
	Scope  Scope
	Text   string
	Action Action
}

// Action is the one change a Write makes: a *ConfigKeyWrite, *SecretWrite,
// *FileModeWrite, *ManagedConfigWrite, *HomeFileWrite, or *Reference.
//
//sumtype:decl
type Action interface {
	// changesMachine reports whether applying the action changes a file; a
	// reference step only renders its text for the user to act on.
	changesMachine() bool
}

func (*ConfigKeyWrite) changesMachine() bool     { return true }
func (*SecretWrite) changesMachine() bool        { return true }
func (*FileModeWrite) changesMachine() bool      { return true }
func (*ManagedConfigWrite) changesMachine() bool { return true }
func (*HomeFileWrite) changesMachine() bool      { return true }
func (*Reference) changesMachine() bool          { return false }

// ConfigKey returns the write's launcher-config edit, or nil.
func (w Write) ConfigKey() *ConfigKeyWrite {
	action, _ := w.Action.(*ConfigKeyWrite)
	return action
}

// Secret returns the write's static secret edit, or nil.
func (w Write) Secret() *SecretWrite {
	action, _ := w.Action.(*SecretWrite)
	return action
}

// ManagedConfig returns the write's managed agent config file, or nil.
func (w Write) ManagedConfig() *ManagedConfigWrite {
	action, _ := w.Action.(*ManagedConfigWrite)
	return action
}

// HomeFile returns the write's provisioned home file, or nil.
func (w Write) HomeFile() *HomeFileWrite {
	action, _ := w.Action.(*HomeFileWrite)
	return action
}

// Reference returns the write's declarative reference step, or nil.
func (w Write) Reference() *Reference {
	action, _ := w.Action.(*Reference)
	return action
}

// ConfigKeyWrite sets Key to Value in the scope's launcher config, or deletes
// it when Remove is true (Value is then ignored).
type ConfigKeyWrite struct {
	Key    string
	Value  any
	Remove bool
	// LoginHosts are the egress-allow entries the lock keeps for the agent's
	// login rather than from the observation: the hosts its token renewal
	// reaches, which a session that did not renew never used.
	LoginHosts []string
	// AddEntries makes an allow-list write additive: the applier resolves the
	// list configured then plus these entries (a login host among them only
	// while that policy still admits it) once for the prompt, where it
	// replaces Value, the list as proposed against the analysed policy, and
	// again under the slug lock, which is the list written. So a proposal
	// applied after another session saved a policy keeps that policy's entries
	// and re-adds none that only the analysed policy had.
	AddEntries []string
	// InheritedEntries are the entries the sandbox already allows through
	// other layers, which an agent's own allow-list write does not carry; the
	// prompt shows them so it states everything that stays allowed.
	InheritedEntries []string
}

// FileModeWrite changes the mode of one of the scope's known files. It targets
// the scope's env.secret.yaml and carries no content. The finder only ever
// proposes a tightening (secretFileMode, 0600); the applier does not itself
// enforce narrow-only, so a caller must not propose a broader mode here.
type FileModeWrite struct {
	Mode fs.FileMode
}

// ManagedConfigWrite writes one host-side managed agent config file into the
// scope's agent config directory. Content is the file's bytes with each static
// secret value replaced by its placeholder; it carries no value.
type ManagedConfigWrite struct {
	// Name is the file name inside the agent config directory.
	Name string
	// Content is the file's bytes, holding a placeholder where a static secret
	// value stood.
	Content []byte
	// SelectionSettings are the fully redacted strict write-back lines, with
	// the parts that need consent marked. Nil for heuristic writes.
	//exhaustruct:optional
	SelectionSettings []transfer.ImportSetting
	// RequiresEnvVars names the env-var declarations Content references as
	// placeholders. The applier installs the file only when a user-scope secret
	// declares each name, so a placeholder never lands without the secret it
	// resolves to — the dependency the write rests on, not the proposal that
	// named it. Empty for a credential-free file.
	RequiresEnvVars []string
	// References are the existing secrets Content references at a credential
	// path, with what the analysis checked each declaration against. The
	// applier checks them again, so a declaration changed meanwhile (another
	// host, header-field scoping, or a placeholder no longer ${NAME}) does not
	// leave a reference its provider cannot use.
	References []transfer.CredentialReference
	// Replaces is the digest of the destination file Content was derived from,
	// ManagedConfigAbsent when it was derived from no file, or empty when
	// Content replaces whatever is there. The applier refuses a destination
	// that no longer matches, so a write never discards a change made meanwhile.
	Replaces string
	// Layers is the digest of the other config snippets the write was checked
	// against (ManagedConfigLayersDigest), or empty when it was checked against
	// none. The applier refuses a write once the snippets differ, since a
	// snippet added or changed meanwhile may override a saved setting.
	Layers string
	// IntegrationProvisioning is the exact launcher merge for a reviewed
	// integration write, which must provision no sibling config files.
	IntegrationProvisioning string
	// CreatesFirstSnippet marks a write derived while the agent had no config
	// snippet, and ProvisionHostConfig the switch it was derived under. The
	// applier refuses it once it would replace a copied host config file.
	CreatesFirstSnippet, ProvisionHostConfig bool
}

// ManagedConfigAbsent is ManagedConfigWrite.Replaces for a destination that
// did not exist.
const ManagedConfigAbsent = "absent"

// ManagedConfigDigest is the ManagedConfigWrite.Replaces of a destination
// holding content.
func ManagedConfigDigest(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// HomeFileWrite provisions one file into the VM home from the scope: the
// content is written beside the scope's config as home/<Name>, and the home:
// key maps Target to it with keep-login, so a renewing login the agent later
// stores there is left in place. The content holds a placeholder, never a
// secret value.
type HomeFileWrite struct {
	// Target is the VM-home-relative path the file is provisioned to.
	Target string
	// Name is the file name under the scope's home/ directory.
	Name string
	// Content is the file's bytes.
	Content []byte
}

// SecretWrite never persists its value: findings live in memory only, and a
// value is otherwise resolved by the writer when it applies.
type SecretWrite struct {
	// Value is the literal read at the setting a config write replaces, so it is
	// never looked up by name. Empty elsewhere.
	//exhaustruct:optional
	Value    string
	EnvVar   string
	Provider string
	Hosts    []string
	// UntrustedHosts are hosts none of strict transfer's trust rules admits:
	// the applier asks the user before storing the secret bound to them.
	//exhaustruct:optional
	UntrustedHosts []string
	HeaderFields   []string
	// Placeholder is the guest-visible value the rewritten declaration keeps
	// when the finding rewrites a secret the user already declared. It is empty
	// for a new declaration, which takes the env-var placeholder.
	Placeholder string
	Remove      bool
	// Source is where the value is read from when the write is applied: a scope
	// directory (read from its env.secret.yaml) or an agent config file (read
	// from its inline credential). It identifies a location, never a value. It
	// is empty for a session proposal, whose value the home read-back resolves.
	Source string
	// Target is the guest-visible placeholder the write acts on: a removal
	// carries the placeholder of the entry it removes, so the applier can tell
	// whether the same token is referenced elsewhere.
	Target string
}

// Reference is a declarative step that tells the user which placeholder to keep
// in an agent config in place of a literal credential. Its text is rendered for
// the placeholder the binding is confirmed or written with, never for the one the
// scan guessed, so a token the user copies is the one the runtime substitutes.
type Reference struct {
	// EnvVar is the secret the reference names.
	EnvVar string
}

// Text renders the step for placeholder.
func (r Reference) Text(placeholder string) string {
	return "In the agent config, replace the literal value with the reference " +
		placeholder + "; the runtime substitutes it for the declared hosts."
}

// Finding is one proposed change with the evidence that justifies it. Its
// writes are applied together: a move (remove from one scope, add to another)
// is two writes sharing one piece of evidence.
type Finding struct {
	Evidence     Evidence
	Writes       []Write // applied together; a move is two writes (remove, add)
	Kind         Kind
	EvidenceHash string // keys the decline memory; re-armed when the evidence changes
	// AlwaysAsk puts the finding to the user even under Save all: its scope was
	// learned from traffic, and accepting it grants a host the user has not set.
	AlwaysAsk bool
}

// withEvidenceHash returns the finding stamped with its evidence digest, so a
// decline recorded against it can be recognized while the evidence holds and
// re-armed once the evidence changes.
func (f Finding) withEvidenceHash() Finding {
	f.EvidenceHash = f.Evidence.Hash()
	return f
}

// RendersTextOnly reports whether a write is declarative: it has no action, or
// only a reference step, so it makes no machine change and only its Text is
// meaningful.
func (write Write) RendersTextOnly() bool {
	return write.Action == nil || !write.Action.changesMachine()
}
