package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
)

// Key identifies a project artifact by project slug and agent.
type Key struct {
	Slug  string
	Agent string
}

func stateRoot() string {
	return configpaths.Get().UserStateDir()
}

// locksDir is the never-deleted tree holding every lock file. Lock files live
// outside the removable per-key state directory so removing a key's state can
// never delete the lock a concurrent writer holds (or resurrect removed state).
func locksDir() string {
	return filepath.Join(stateRoot(), "locks")
}

// KeyDir returns the state directory for a project/agent key.
func KeyDir(k Key) string {
	return filepath.Join(stateRoot(), k.Slug, k.Agent)
}

// slugDir returns the per-project state directory (not agent-scoped), used for
// per-project claims.
func slugDir(slug string) string {
	return filepath.Join(stateRoot(), slug)
}

// slugPath returns a path under the key's state directory.
func slugPath(k Key, parts ...string) string {
	return filepath.Join(append([]string{KeyDir(k)}, parts...)...)
}

// FingerprintState is the shared shape of the VM-config fingerprints. Hash
// decides whether the setting changed; Entries are the setting's sorted display
// lines, kept so a change can be shown as old → new. Entries never carry an env
// or secret value.
type FingerprintState struct {
	Hash    string           `yaml:"hash,omitempty"`
	Entries FingerprintLines `yaml:"entries,omitempty"`
}

// FingerprintLines are a fingerprint's display entries. A nil value means none
// were recorded (a state written before entries existed); an empty one is a
// recorded empty setting, and it is persisted as such.
type FingerprintLines []string

// IsZero keeps a recorded empty list from being omitted: only nil is zero.
func (l FingerprintLines) IsZero() bool {
	return l == nil
}

// EnvState tracks environment-variable fingerprint data for a project.
type EnvState = FingerprintState

// SecretState tracks secret fingerprint data for a project.
type SecretState = FingerprintState

// NetworkState tracks network-policy fingerprint data for a project.
type NetworkState = FingerprintState

// MountState tracks host bind-mount fingerprint data for a project.
type MountState = FingerprintState

// Install-provenance values of HomeState.AgentSource and HomeState.DockerSource,
// baked into the runner image: the tool installed the component, or the user did.
const (
	AgentSourceTool = "tool"
	AgentSourceUser = "user"
)

// LoginShellState records the login shell resolved for a runner image, so an
// unchanged image is not re-probed on every attach. The digest travels beside
// the shell because prepare updates HomeState.ImageDigest on an image change
// without touching this section.
type LoginShellState struct {
	ImageDigest string `yaml:"image_digest"`
	Shell       string `yaml:"shell"`
}

// PendingLiveModifyKind identifies the live modification a pending record
// covers.
type PendingLiveModifyKind string

const (
	// PendingLiveModifyEnv records a pending live env modification.
	PendingLiveModifyEnv PendingLiveModifyKind = "env"
	// PendingLiveModifyMount records a pending live extra-mount modification.
	PendingLiveModifyMount PendingLiveModifyKind = "mount"
)

// PendingLiveModifyState is the durable pending live-modify record: the kind of
// modification that started and the ownership token of the launch that last
// wrote it. A completion compares its token and leaves a newer record untouched.
type PendingLiveModifyState struct {
	Kind  PendingLiveModifyKind `yaml:"kind"`
	Token string                `yaml:"token"`
}

// HomeState represents the per-project state file contents.
//
//exhaustruct:ignore
type HomeState struct {
	HomeVolume  string `yaml:"home_volume"`
	ImageDigest string `yaml:"image_digest"`
	// HomeManifest is the canonical manifest JSON of the image's /home/dev
	// contents the volume was last synced with; empty for a pre-manifest state.
	HomeManifest string `yaml:"home_manifest,omitempty"`
	// PendingHomeSync reports that the volume carries HomeManifest as a seed
	// baseline that may still be behind ImageDigest, so the next launch must
	// run the keep merge/sync before recording the image as synced. It is set
	// when a reused retained replacement seeded from an earlier image becomes
	// the recorded home volume.
	PendingHomeSync bool         `yaml:"pending_home_sync,omitempty"`
	AgentVersion    string       `yaml:"agent_version,omitempty"`
	AgentSource     string       `yaml:"agent_source,omitempty"`
	DockerSource    string       `yaml:"docker_source,omitempty"`
	OfferedVersions []string     `yaml:"offered_versions,omitempty"`
	EnvState        EnvState     `yaml:"env_state,omitempty"`
	SecretState     SecretState  `yaml:"secret_state,omitempty"`
	NetworkState    NetworkState `yaml:"network_state,omitempty"`
	MountState      MountState   `yaml:"mount_state,omitempty"`

	// PendingLiveModify is the durable pre-mutation record for a live env or
	// mount modification. It is written with a fresh ownership token before any
	// live Modify or owed follow-up runs, and cleared together with the verified
	// fingerprint only after the follow-up succeeds. While it is present,
	// planning treats its kind as changed independently of the persisted
	// fingerprints.
	PendingLiveModify *PendingLiveModifyState `yaml:"pending_live_modify,omitempty"`

	// LoginShell records the guest account's login shell for the runner image.
	LoginShell *LoginShellState `yaml:"login_shell,omitempty"`

	// HostCopySettledVolume names the home volume a run with
	// provision-host-config off does not ask about: one created from the image
	// that no run has copied host config into since, or one the user chose to
	// keep. While a question is open, it holds a unique `asked:` token; the answer
	// can settle only while that token remains current. Any other HomeVolume may
	// hold host credentials.
	HostCopySettledVolume string `yaml:"host_copy_settled_volume,omitempty"`

	// RecoveredHomeVolume is the home volume a 0.6–0.8 VM-only identity adoption
	// preserved by destroying a legacy VM whose state file was lost. That
	// adoption recorded it before the destroy, because the legacy VM was then
	// gone and its mount could no longer be read; home resolution recovers it
	// into HomeVolume (with the current digest and fingerprints) and clears the
	// field. No writer remains, so the field is only ever read; an empty value
	// means the state is settled.
	RecoveredHomeVolume string `yaml:"recovered_home_volume,omitempty"`

	// RetainedHomeVolumes names replacement home volumes edits kept after
	// failures (probe error, dropped attach, unconfirmed exit, refused state
	// write): a session may already have moved files into such a volume, so
	// removing it could destroy their only copy. Each record keeps its volume
	// owned — volume prune and the ownership guards see it — without making it
	// the project's home volume; volume remove releases it and a retried edit
	// may reuse it.
	RetainedHomeVolumes []string `yaml:"retained_home_volumes,omitempty"`

	// RetainedHomeVolumeManifests maps each retained replacement volume to the
	// canonical home manifest of the image it was seeded from, so reusing it
	// keeps that seed baseline instead of recording the current image's
	// manifest. Absent when the seed baseline is unknown (a pre-manifest image
	// or an older retained record).
	RetainedHomeVolumeManifests map[string]string `yaml:"retained_home_volume_manifests,omitempty"`

	// ResourcePressure records a detected VM resource-limit hit and whether the
	// user has answered a raise offer for it, so the same hit is not re-offered
	// (see specs/resources/resource-limit-proposal.md).
	ResourcePressure *ResourcePressureState `yaml:"resource_pressure,omitempty"`

	// DiskPressure records detected disk-limit hits keyed by kind (root-disk,
	// workspace-quota, tmp) and whether the user has answered their offers.
	DiskPressure map[string]DiskPressureState `yaml:"disk_pressure,omitempty"`

	// Learn records an in-flight or unreviewed learning session, so the
	// after-run can analyse it later (in this process or via config learn).
	Learn *LearnSession `yaml:"learn,omitempty"`

	// LearnRecording marks a VM created with the learn-mode observation overlay,
	// whose recording proxy is launcher state. Every VM creation write sets it.
	LearnRecording bool `yaml:"learn_recording,omitempty"`
}

// Offered reports whether v is in the project's explicit don't-offer set, so
// its agent upgrade is not offered again.
func (s *HomeState) Offered(v string) bool {
	return slices.Contains(s.OfferedVersions, v)
}

// MarkOffered records v in the project's explicit don't-offer set, so its agent
// upgrade is not offered again.
func (s *HomeState) MarkOffered(v string) {
	if !s.Offered(v) {
		s.OfferedVersions = append(s.OfferedVersions, v)
	}
}

// NewHomeState returns a HomeState with a zeroed EnvState/SecretState, ready
// for write-after-creation or write-after-action flows.
func NewHomeState(homeVolume, digest string) HomeState {
	return HomeState{
		HomeVolume:  homeVolume,
		ImageDigest: digest,
	}
}

// Fingerprints is the set of VM-config fingerprints persisted in HomeState.
// Seeding a fresh HomeState with the desired fingerprints keeps an empty
// (fingerprint-less) state from coexisting with a VM, where it would be
// mistaken for a change on the next decision (see NetworkChanged and
// specs/vm/reconfig-decision.md).
type Fingerprints struct {
	Env            EnvState
	Secret         SecretState
	Network        NetworkState
	Mount          MountState
	LearnRecording bool
}

// Apply copies the fingerprints onto hs and returns the updated state.
func (f Fingerprints) Apply(hs HomeState) HomeState {
	hs.EnvState = f.Env
	hs.SecretState = f.Secret
	hs.NetworkState = f.Network
	hs.MountState = f.Mount
	hs.LearnRecording = f.LearnRecording
	return hs
}

func stateFile(k Key) string {
	return slugPath(k, "state.yaml")
}

// marshalHomeState is indirect because the concrete HomeState shape cannot make
// yaml.Marshal fail, so only a substitute reaches the marshal failure path.
var marshalHomeState = yaml.Marshal

// requireAbsoluteStatePath rejects a resolved state path that is not absolute.
// Every state path is joined onto configpaths.UserStateDir(), which is absolute;
// a non-absolute path means the root failed to resolve (for example $HOME is
// unset), and using it would read or write relative to the process working
// directory instead of the launcher's state directory. A caller checks the
// concrete path a helper returned, not the helper's internals, so a helper that
// yields the zero value is caught too.
func requireAbsoluteStatePath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("state path %q is not absolute; the state root did not resolve", path)
	}
	return nil
}

// ErrStateNotFound is returned by ReadState when no state file exists yet.
var ErrStateNotFound = errors.New("state file not found")

// ErrStateUnparsable wraps a YAML parse failure in ReadState and ReadRootState,
// classifying a corrupt document distinctly from a missing one. WithHomeState
// returns it without writing so an unknown document is never clobbered; only
// recovery (RecoverHomeState) may discard an unparsable document.
var ErrStateUnparsable = errors.New("state file is unparsable")

// WriteInstalled reports whether a state write's error was raised after the
// rename already installed the new document: the on-disk state is the new one,
// and only a durability step failed (see atomicwrite.ErrInstalled). A caller
// that rolls back on a write error must not roll back when this is true, or it
// would discard the resource the installed state names.
func WriteInstalled(err error) bool {
	return errors.Is(err, atomicwrite.ErrInstalled)
}

// ReadState loads and parses the state file.
// Returns ErrStateNotFound with a nil state if no file exists.
// Returns ErrStateUnparsable-wrapped error for parse failures and a plain error
// for non-"not found" I/O errors.
func ReadState(k Key) (*HomeState, error) {
	path := stateFile(k)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrStateNotFound
		}
		return nil, fmt.Errorf("read state file %s: %w", path, err)
	}
	state, err := parseHomeState(data)
	if err != nil {
		return nil, fmt.Errorf("parse state file %s: %w", path, err)
	}
	return &state, nil
}

// parseHomeState is the pure unmarshal step of ReadState: arbitrary bytes in,
// HomeState or ErrStateUnparsable-wrapped error out, no file I/O. Kept separate
// so FuzzParseState can drive it without a filesystem. The schema is checked
// before the fields are decoded, so a newer document whose fields changed shape
// is refused with ErrStateSchemaUnsupported, never misread as unparsable.
func parseHomeState(data []byte) (HomeState, error) {
	if err := checkDocumentSchema(data, HomeStateSchema); err != nil {
		return HomeState{}, err
	}
	var state HomeState
	if err := yaml.Unmarshal(data, &state); err != nil {
		return HomeState{}, fmt.Errorf("%w: %w", ErrStateUnparsable, err)
	}
	return state, nil
}

// writeState atomically writes the state to disk. Unexported so every mutation
// flows through WithHomeState or RecoverHomeState.
func writeState(k Key, state HomeState) error {
	path := stateFile(k)
	if err := requireAbsoluteStatePath(path); err != nil {
		return err
	}
	data, err := marshalHomeState(versionedDocument[HomeState]{Schema: HomeStateSchema, Document: state})
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	if err := writeStateFile(path, data); err != nil {
		return fmt.Errorf("write state file: %w", err)
	}
	return nil
}

// RemoveHomeStateIf removes the state file and its per-agent directory only
// when shouldRemove reports true for the current document. The read, the
// decision, and the removal all run under one blocking home lock, so the
// decision cannot interleave with a concurrent writer that recreates or
// re-references the state between them.
//
// shouldRemove is called with the document read under the lock. A missing
// document removes nothing and is not passed to shouldRemove. An unreadable or
// unparsable document is returned as an error and nothing is removed, so an
// unknown document is never discarded.
//
// Lock files under locksDir are never removed. Legacy agent-less keys remove
// only the legacy state file so per-project claims and other agents' state
// survive.
func RemoveHomeStateIf(k Key, shouldRemove func(cur *HomeState) bool) error {
	return withHomeLock(k, func() error {
		return removeHomeStateIfLocked(k, shouldRemove)
	})
}

// removeHomeStateIfLocked is the read -> decide -> remove body of
// RemoveHomeStateIf and DestroyRegion.RemoveHomeStateIf, run by its caller
// while the home lock is held.
func removeHomeStateIfLocked(k Key, shouldRemove func(cur *HomeState) bool) error {
	cur, err := ReadState(k)
	if err != nil {
		if errors.Is(err, ErrStateNotFound) {
			return nil
		}
		return err
	}
	if !shouldRemove(cur) {
		return nil
	}
	return removeHomeStateLocked(k)
}

// removeHomeStateLocked removes the state file and its per-agent directory, run
// by its caller while the home lock is held.
func removeHomeStateLocked(k Key) error {
	if k.Agent != "" {
		return os.RemoveAll(KeyDir(k))
	}
	// Legacy agent-less state lived directly under the slug dir; remove only the
	// legacy state file, leaving per-project claims and sibling per-agent state
	// intact. The file was read under the lock, so it exists: there is no
	// not-exist case to tolerate.
	return os.Remove(filepath.Join(slugDir(k.Slug), "state.yaml"))
}
