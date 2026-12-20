package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

// PendingImage is the keyed sidecar recording a deferred background runner-image
// build for one project key. It is kept out of HomeState so adoption state and
// its schema stay untouched. A marker still within the prune age keeps the
// key's runner images alive until adoption, failure, cancellation, or expiry.
//
//exhaustruct:ignore
type PendingImage struct {
	Status          string    `yaml:"status"`
	SourceSignature string    `yaml:"source_signature,omitempty"`
	Trigger         string    `yaml:"trigger,omitempty"`
	AgentVersion    string    `yaml:"agent_version,omitempty"`
	Digest          string    `yaml:"digest,omitempty"`
	Ref             string    `yaml:"ref,omitempty"`
	CreatedAt       time.Time `yaml:"created_at"`
}

// LiveAt reports whether p was created within age as of now. A non-positive
// age treats every marker as expired.
func (p PendingImage) LiveAt(now time.Time, age time.Duration) bool {
	if age <= 0 {
		return false
	}
	return now.Sub(p.CreatedAt) < age
}

// Pending-image marker statuses: building is the reservation taken before the
// background task starts, built records a completed Docker build with its
// target identity, and loaded records the content ref cached in microsandbox.
const (
	PendingImageStatusBuilding = "building"
	PendingImageStatusBuilt    = "built"
	PendingImageStatusLoaded   = "loaded"
)

// Pending-image marker trigger values: stale records a deferred stale-image
// rebuild, and upgrade records an accepted background agent-upgrade rebuild.
const (
	PendingImageTriggerStale   = "stale"
	PendingImageTriggerUpgrade = "upgrade"
)

// pendingImageSchema versions the marker envelope independently of HomeState.
const pendingImageSchema = 1

const pendingImageFileName = "pending-image.yaml"

// ErrPendingImageNotFound is returned when a key has no pending-image marker.
var ErrPendingImageNotFound = errors.New("pending image marker not found")

var (
	marshalPendingImage     = yaml.Marshal
	removePendingImageFile  = os.Remove
	statPendingImageRoot    = os.Stat
	evalPendingImageSymlink = filepath.EvalSymlinks
	walkPendingImageRoot    = filepath.WalkDir
)

// PendingImagePath returns the path of the key's pending-image sidecar.
func PendingImagePath(k Key) string {
	return slugPath(k, pendingImageFileName)
}

// WritePendingImage atomically writes the key's pending-image marker under
// the key's home lock, so concurrent marker reads, updates, and clears cannot
// interleave.
func WritePendingImage(k Key, pending PendingImage) error {
	return withPendingImageMutationLock(func() error {
		return withHomeLock(k, func() error {
			return writePendingImageLocked(k, pending)
		})
	})
}

// writePendingImageLocked writes the marker; the caller holds the key's home
// lock.
func writePendingImageLocked(k Key, pending PendingImage) error {
	path := PendingImagePath(k)
	if err := requireAbsoluteStatePath(path); err != nil {
		return err
	}
	if _, err := readPendingImagePath(path); err != nil && !errors.Is(err, ErrPendingImageNotFound) {
		return err
	}
	data, err := marshalPendingImage(versionedDocument[PendingImage]{
		Schema:   pendingImageSchema,
		Document: pending,
	})
	if err != nil {
		return fmt.Errorf("marshal pending image marker: %w", err)
	}
	if err := writeStateFile(path, data); err != nil {
		return fmt.Errorf("write pending image marker: %w", err)
	}
	return nil
}

// ReadPendingImage loads the key's pending-image marker. A missing marker
// returns ErrPendingImageNotFound; an unreadable or unparsable marker fails
// closed with a non-nil error.
func ReadPendingImage(k Key) (PendingImage, error) {
	return readPendingImagePath(PendingImagePath(k))
}

func readPendingImagePath(path string) (PendingImage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return PendingImage{}, ErrPendingImageNotFound
		}
		return PendingImage{}, fmt.Errorf("read pending image marker %s: %w", path, err)
	}
	if err := checkDocumentSchema(data, pendingImageSchema); err != nil {
		return PendingImage{}, fmt.Errorf("parse pending image marker %s: %w", path, err)
	}
	var pending PendingImage
	if err := yaml.Unmarshal(data, &pending); err != nil {
		return PendingImage{}, fmt.Errorf("parse pending image marker %s: %w",
			path, fmt.Errorf("%w: %w", ErrStateUnparsable, err))
	}
	return pending, nil
}

// UpdatePendingImage reads, mutates, and atomically rewrites the key's marker
// while holding the key's home lock. A missing marker returns
// ErrPendingImageNotFound without creating one; a mutate error leaves the
// marker unchanged.
func UpdatePendingImage(k Key, mutate func(*PendingImage) error) error {
	return withPendingImageMutationLock(func() error {
		return withHomeLock(k, func() error {
			pending, err := ReadPendingImage(k)
			if err != nil {
				return err
			}
			if err := mutate(&pending); err != nil {
				return err
			}
			return writePendingImageLocked(k, pending)
		})
	})
}

// ClearPendingImage removes the key's pending-image marker under the key's home
// lock. A missing marker is a no-op; an unreadable or unparsable marker fails
// closed without being removed.
func ClearPendingImage(k Key) error {
	return withPendingImageMutationLock(func() error {
		return withHomeLock(k, func() error {
			if _, err := ReadPendingImage(k); err != nil {
				if errors.Is(err, ErrPendingImageNotFound) {
					return nil
				}
				return err
			}
			return clearPendingImageLocked(k)
		})
	})
}

// releasePendingImageOfferedLocked releases the offered upgrade claim of a
// building upgrade reservation. The caller holds the key's home lock.
func releasePendingImageOfferedLocked(k Key, pending PendingImage) error {
	if pending.Status != PendingImageStatusBuilding ||
		pending.Trigger != PendingImageTriggerUpgrade ||
		pending.AgentVersion == "" {
		return nil
	}
	return removeOfferedVersionLocked(k, pending.AgentVersion)
}

// ClearPendingImageReleasingOffered removes the key's pending-image marker and,
// when the marker is a building upgrade reservation, releases its offered
// version in the same locked transaction. A missing marker is a no-op.
func ClearPendingImageReleasingOffered(k Key) error {
	return withPendingImageMutationLock(func() error {
		return withHomeLock(k, func() error {
			pending, err := ReadPendingImage(k)
			if err != nil {
				if errors.Is(err, ErrPendingImageNotFound) {
					return nil
				}
				return err
			}
			if err := releasePendingImageOfferedLocked(k, pending); err != nil {
				return err
			}
			return clearPendingImageLocked(k)
		})
	})
}

// clearPendingImageLocked removes the marker file; the caller holds the key's
// home lock.
func clearPendingImageLocked(k Key) error {
	path := PendingImagePath(k)
	if err := requireAbsoluteStatePath(path); err != nil {
		return err
	}
	if err := removePendingImageFile(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove pending image marker %s: %w", path, err)
	}
	return nil
}

// PendingImages walks the state root and returns every keyed pending-image
// marker. A missing state root yields an empty map; an unreadable or unparsable
// marker fails closed.
func PendingImages() (map[Key]PendingImage, error) {
	markers := map[Key]PendingImage{}
	root := stateRoot()
	if err := requireAbsoluteStatePath(root); err != nil {
		return nil, err
	}
	if _, err := statPendingImageRoot(root); err != nil {
		if os.IsNotExist(err) {
			return markers, nil
		}
		return nil, fmt.Errorf("stat state root %s: %w", root, err)
	}
	resolvedRoot, err := evalPendingImageSymlink(root)
	if err != nil {
		return nil, fmt.Errorf("resolve state root %s: %w", root, err)
	}
	root = resolvedRoot
	if err := walkPendingImageRoot(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Name() != pendingImageFileName {
			return nil
		}
		key, err := pendingImageKeyForPath(root, path)
		if err != nil {
			return err
		}
		pending, err := readPendingImagePath(path)
		if err != nil {
			if errors.Is(err, ErrPendingImageNotFound) {
				return nil
			}
			return err
		}
		markers[key] = pending
		return nil
	}); err != nil {
		return nil, fmt.Errorf("walk state root %s for pending images: %w", root, err)
	}
	return markers, nil
}

// pendingImageKeyForPath derives the key from a marker path under the state
// root: <root>/<slug>/<agent>/pending-image.yaml, or the agent-less legacy
// <root>/<slug>/pending-image.yaml.
func pendingImageKeyForPath(root, path string) (Key, error) {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		// gomutants:disable-next-line ERRORF_WRAP reason="the filepath.Rel error has no sentinel or type for callers to match; only its message is preserved either way"
		return Key{}, fmt.Errorf("locate pending image marker %s under %s: %w", path, root, err)
	}
	parts := strings.Split(filepath.Dir(relative), string(filepath.Separator))
	switch len(parts) {
	case 1:
		if parts[0] == "." {
			return Key{}, fmt.Errorf("pending image marker %s has no project key", path)
		}
		return Key{Slug: parts[0], Agent: ""}, nil
	case 2:
		return Key{Slug: parts[0], Agent: parts[1]}, nil
	default:
		return Key{}, fmt.Errorf("pending image marker %s is not under a key directory", path)
	}
}

// ClearExpiredPendingImage removes the key's pending-image marker only when it
// is expired at now for age, re-reading the marker under the pending-image
// mutation and home locks so a replacement written after the caller's snapshot
// is preserved. An expired building upgrade reservation's offered version is
// released in the same locked transaction. A missing or unexpired marker is a
// no-op. Callers hold the key's background-job lock so a live job's marker is
// never retired.
func ClearExpiredPendingImage(k Key, now time.Time, age time.Duration) error {
	return withPendingImageMutationLock(func() error {
		return withHomeLock(k, func() error {
			pending, err := ReadPendingImage(k)
			if err != nil {
				if errors.Is(err, ErrPendingImageNotFound) {
					return nil
				}
				return err
			}
			if pending.LiveAt(now, age) {
				return nil
			}
			if err := releasePendingImageOfferedLocked(k, pending); err != nil {
				return err
			}
			return clearPendingImageLocked(k)
		})
	})
}
