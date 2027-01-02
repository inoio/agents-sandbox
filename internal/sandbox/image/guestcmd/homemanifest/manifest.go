// Package homemanifest records and compares the contents of an image's home
// directory. It is shared by the launcher and the guest helper, so it imports
// only the standard library.
package homemanifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// Version is the manifest format version carried in the encoded document.
const Version = 1

// Filesystem operations are variables so tests can exercise their error paths.
var (
	lstatPath     = os.Lstat
	readDirectory = os.ReadDir
	readlinkPath  = os.Readlink
	openPath      = os.Open
	copyContents  = io.Copy
)

// Kind identifies the filesystem entry type a manifest entry describes.
type Kind string

const (
	KindFile    Kind = "file"
	KindDir     Kind = "dir"
	KindSymlink Kind = "symlink"
)

// Entry describes one path under the home root. Paths are slash-separated and
// relative to the root. Regular files carry Size, MtimeUnixNano, and the
// lowercase hex SHA-256 Digest; symlinks carry Target.
type Entry struct {
	Path          string      `json:"p,omitempty"`
	Kind          Kind        `json:"k,omitempty"`
	Mode          fs.FileMode `json:"m,omitempty"`
	Size          int64       `json:"s,omitempty"`
	MtimeUnixNano int64       `json:"t,omitempty"`
	Digest        string      `json:"d,omitempty"`
	Target        string      `json:"l,omitempty"`
}

// Manifest is the canonical description of the home directory's entries under
// root, excluding root itself.
type Manifest struct {
	Version int     `json:"v"`
	Entries []Entry `json:"e,omitempty"`
}

// Walk builds a manifest of root's contents without following symlinks. The
// root must be a directory and is excluded from the result. Entries the
// manifest cannot describe (FIFOs, sockets, and devices) are skipped, so
// runtime leftovers in a home tree never fail the walk.
func Walk(root string) (Manifest, error) {
	info, err := lstatPath(root)
	if err != nil {
		return Manifest{}, fmt.Errorf("stat home root: %w", err)
	}
	if !info.IsDir() {
		return Manifest{}, fmt.Errorf("home root %s is not a directory", root)
	}

	var entries []Entry
	if err := walkDirectory(root, "", &entries); err != nil {
		return Manifest{}, err
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	return Manifest{Version: Version, Entries: entries}, nil
}

func walkDirectory(root, relative string, entries *[]Entry) error {
	directory := root
	if relative != "" {
		directory = filepath.Join(root, filepath.FromSlash(relative))
	}
	children, err := readDirectory(directory)
	if err != nil {
		return fmt.Errorf("read directory %s: %w", directory, err)
	}
	for _, child := range children {
		childPath := child.Name()
		if relative != "" {
			childPath = relative + "/" + child.Name()
		}
		if !utf8.ValidString(child.Name()) {
			return fmt.Errorf("home manifest path %q is not valid UTF-8", childPath)
		}
		fullPath := filepath.Join(directory, child.Name())
		info, err := lstatPath(fullPath)
		if err != nil {
			return fmt.Errorf("stat %s: %w", childPath, err)
		}
		entry, described, err := describeEntry(childPath, fullPath, info)
		if err != nil {
			return err
		}
		if !described {
			continue
		}
		*entries = append(*entries, entry)
		if entry.Kind == KindDir {
			if err := walkDirectory(root, childPath, entries); err != nil {
				return err
			}
		}
	}
	return nil
}

func describeEntry(childPath, fullPath string, info fs.FileInfo) (Entry, bool, error) {
	entry := Entry{
		Path:          childPath,
		Kind:          "",
		Mode:          info.Mode().Perm(),
		Size:          0,
		MtimeUnixNano: 0,
		Digest:        "",
		Target:        "",
	}
	switch mode := info.Mode(); {
	case mode.IsRegular():
		digest, err := fileDigest(fullPath)
		if err != nil {
			return Entry{}, false, err
		}
		entry.Kind = KindFile
		entry.Size = info.Size()
		entry.MtimeUnixNano = info.ModTime().UnixNano()
		entry.Digest = digest
	case mode.IsDir():
		entry.Kind = KindDir
	case mode&os.ModeSymlink != 0:
		target, err := readlinkPath(fullPath)
		if err != nil {
			return Entry{}, false, fmt.Errorf("read symlink %s: %w", childPath, err)
		}
		if err := validateSymlinkTarget(childPath, target); err != nil {
			return Entry{}, false, err
		}
		entry.Kind = KindSymlink
		entry.Target = target
	default:
		return Entry{}, false, nil
	}
	return entry, true, nil
}

func fileDigest(filePath string) (string, error) {
	file, err := openPath(filePath)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", filePath, err)
	}
	defer func() { _ = file.Close() }()

	hash := sha256.New()
	if _, err := copyContents(hash, file); err != nil {
		return "", fmt.Errorf("hash %s: %w", filePath, err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// Parse decodes and validates a manifest document, failing closed on any
// malformed, unsafe, or unsupported content.
func Parse(data []byte) (Manifest, error) {
	if !utf8.Valid(data) {
		return Manifest{}, errors.New("parse home manifest: document is not valid UTF-8")
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("parse home manifest: %w", err)
	}
	if err := manifest.validate(); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// Encode validates the manifest and returns its canonical compact JSON with
// entries sorted by path.
func (m Manifest) Encode() ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	canonical := m
	canonical.Entries = slices.Clone(m.Entries)
	slices.SortFunc(canonical.Entries, func(a, b Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	// A manifest of strings and ints always encodes.
	encoded, _ := json.Marshal(canonical)
	return encoded, nil
}

func (m Manifest) validate() error {
	if m.Version != Version {
		return fmt.Errorf("unsupported home manifest version %d", m.Version)
	}
	seen := make(map[string]struct{}, len(m.Entries))
	for _, entry := range m.Entries {
		if err := entry.validate(); err != nil {
			return err
		}
		if _, duplicate := seen[entry.Path]; duplicate {
			return fmt.Errorf("duplicate home manifest path %q", entry.Path)
		}
		seen[entry.Path] = struct{}{}
	}
	return nil
}

func (e Entry) validate() error {
	if err := validatePath(e.Path); err != nil {
		return err
	}
	if e.Mode&^fs.FileMode(0o777) != 0 {
		return fmt.Errorf("home manifest entry %q has non-permission mode bits %#o", e.Path, e.Mode)
	}
	if e.Size < 0 {
		return fmt.Errorf("home manifest entry %q has negative size %d", e.Path, e.Size)
	}
	switch e.Kind {
	case KindFile:
		if !isLowerHexSHA256(e.Digest) {
			return fmt.Errorf("home manifest file %q has invalid digest %q", e.Path, e.Digest)
		}
		if e.Target != "" {
			return fmt.Errorf("home manifest file %q has a symlink target", e.Path)
		}
	case KindDir:
		if e.Digest != "" {
			return fmt.Errorf("home manifest directory %q has a digest", e.Path)
		}
		if e.Target != "" {
			return fmt.Errorf("home manifest directory %q has a symlink target", e.Path)
		}
		if e.Size != 0 {
			return fmt.Errorf("home manifest directory %q has a size", e.Path)
		}
	case KindSymlink:
		if err := validateSymlinkTarget(e.Path, e.Target); err != nil {
			return err
		}
		if e.Digest != "" {
			return fmt.Errorf("home manifest symlink %q has a digest", e.Path)
		}
		if e.Size != 0 {
			return fmt.Errorf("home manifest symlink %q has a size", e.Path)
		}
	case kindOpaque:
		return fmt.Errorf("home manifest entry %q has unknown kind %q", e.Path, e.Kind)
	default:
		return fmt.Errorf("home manifest entry %q has unknown kind %q", e.Path, e.Kind)
	}
	return nil
}

func validateSymlinkTarget(entryPath, target string) error {
	if target == "" {
		return fmt.Errorf("home manifest symlink %q has no target", entryPath)
	}
	if strings.ContainsRune(target, '\x00') {
		return fmt.Errorf("home manifest symlink %q has a NUL byte in its target", entryPath)
	}
	if !utf8.ValidString(target) {
		return fmt.Errorf("home manifest symlink %q has a target that is not valid UTF-8", entryPath)
	}
	return nil
}

func validatePath(entryPath string) error {
	if entryPath == "" {
		return errors.New("home manifest path is empty")
	}
	if entryPath == "." {
		return errors.New("home manifest path is the root")
	}
	if strings.HasPrefix(entryPath, "/") {
		return fmt.Errorf("home manifest path %q is absolute", entryPath)
	}
	if strings.ContainsRune(entryPath, '\x00') {
		return fmt.Errorf("home manifest path %q contains a NUL byte", entryPath)
	}
	if !utf8.ValidString(entryPath) {
		return fmt.Errorf("home manifest path %q is not valid UTF-8", entryPath)
	}
	for segment := range strings.SplitSeq(entryPath, "/") {
		if segment == ".." {
			return fmt.Errorf("home manifest path %q escapes the root", entryPath)
		}
	}
	if path.Clean(entryPath) != entryPath {
		return fmt.Errorf("home manifest path %q is not clean", entryPath)
	}
	return nil
}

func isLowerHexSHA256(digest string) bool {
	if len(digest) != sha256.Size*2 {
		return false
	}
	for index := range len(digest) {
		character := digest[index]
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
