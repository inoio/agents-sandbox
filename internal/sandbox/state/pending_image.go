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
	// Owner identifies the background reservation that wrote this marker.
	// Progress updates and failure clears are conditional on it so a
	// superseded job cannot overwrite or remove its successor's marker.
	Owner           string    `yaml:"owner,omitempty"`
	Status          string    `yaml:"status"`
	SourceSignature string    `yaml:"source_signature,omitempty"`
	Trigger         string    `yaml:"trigger,omitempty"`
	AgentVersion    string    `yaml:"agent_version,omitempty"`
	Digest          string    `yaml:"digest,omitempty"`
	Ref             string    `yaml:"ref,omitempty"`
	CreatedAt       time.Time `yaml:"created_at"`
}

// Pending-image marker statuses: building is the reservation taken before the
// background task starts, built records a completed Docker build with its
// target identity, and loaded records the content ref cached in microsandbox.
const (
	PendingImageStatusBuilding = "building"
	PendingImageStatusBuilt    = "built"
	PendingImageStatusLoaded   = "loaded"
)

// pendingImageSchema versions the marker envelope independently of HomeState.
const pendingImageSchema = 1

const pendingImageFileName = "pending-image.yaml"

// ErrPendingImageNotFound is returned when a key has no pending-image marker.
var ErrPendingImageNotFound = errors.New("pending image marker not found")

// ErrPendingImageOwnerMismatch is returned by owner-conditional marker writes
// when another reservation currently owns the marker.
var ErrPendingImageOwnerMismatch = errors.New("pending image marker is owned by another reservation")

var (
	marshalPendingImage    = yaml.Marshal
	removePendingImageFile = os.Remove
	statPendingImageRoot   = os.Stat
	walkPendingImageRoot   = filepath.WalkDir
)

// PendingImagePath returns the path of the key's pending-image sidecar.
func PendingImagePath(k Key) string {
	return slugPath(k, pendingImageFileName)
}

// WritePendingImage atomically writes the key's pending-image marker under
// the key's home lock, so a reservation and an owner-conditional clear cannot
// interleave.
func WritePendingImage(k Key, pending PendingImage) error {
	return withHomeLock(k, func() error {
		return writePendingImageLocked(k, pending)
	})
}

// writePendingImageLocked writes the marker; the caller holds the key's home
// lock.
func writePendingImageLocked(k Key, pending PendingImage) error {
	path := PendingImagePath(k)
	if err := requireAbsoluteStatePath(path); err != nil {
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

// UpdatePendingImageOwned reads, mutates, and atomically rewrites the key's
// marker while holding the key's home lock, conditional on the marker still
// carrying owner. A missing marker returns ErrPendingImageNotFound without
// creating one; another reservation's marker returns
// ErrPendingImageOwnerMismatch without a write; a mutate error leaves the
// marker unchanged.
func UpdatePendingImageOwned(k Key, owner string, mutate func(*PendingImage) error) error {
	return withHomeLock(k, func() error {
		pending, err := ReadPendingImage(k)
		if err != nil {
			return err
		}
		if pending.Owner != owner {
			return ErrPendingImageOwnerMismatch
		}
		if err := mutate(&pending); err != nil {
			return err
		}
		return writePendingImageLocked(k, pending)
	})
}

// ClearPendingImage removes the key's pending-image marker under the key's home
// lock. A missing marker is a no-op.
func ClearPendingImage(k Key) error {
	return withHomeLock(k, func() error {
		return clearPendingImageLocked(k)
	})
}

// ClearPendingImageOwned removes the key's pending-image marker only while it
// still carries owner, under the key's home lock. A missing or other-owner
// marker is left untouched as a no-op.
func ClearPendingImageOwned(k Key, owner string) error {
	return withHomeLock(k, func() error {
		pending, err := ReadPendingImage(k)
		if err != nil {
			if errors.Is(err, ErrPendingImageNotFound) {
				return nil
			}
			return err
		}
		if pending.Owner != owner {
			return nil
		}
		return clearPendingImageLocked(k)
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
		return Key{}, fmt.Errorf("locate pending image marker %s under %s: %w", path, root, err)
	}
	parts := strings.Split(filepath.Dir(relative), string(filepath.Separator))
	switch len(parts) {
	case 1:
		if parts[0] == "" || parts[0] == "." {
			return Key{}, fmt.Errorf("pending image marker %s has no project key", path)
		}
		return Key{Slug: parts[0], Agent: ""}, nil
	case 2:
		return Key{Slug: parts[0], Agent: parts[1]}, nil
	default:
		return Key{}, fmt.Errorf("pending image marker %s is not under a key directory", path)
	}
}
