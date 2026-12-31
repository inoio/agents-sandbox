package proc

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProcessChildren(t *testing.T) {
	t.Run("returns empty when proc cannot be read", func(t *testing.T) {
		previous := readProcessDirectory
		readProcessDirectory = func(string) ([]os.DirEntry, error) {
			return nil, errors.New("denied")
		}
		t.Cleanup(func() { readProcessDirectory = previous })
		if got := processChildren(); len(got) != 0 {
			t.Fatalf("processChildren = %v, want empty", got)
		}
	})

	t.Run("skips invalid entries and parses stat", func(t *testing.T) {
		entriesDir := t.TempDir()
		for _, name := range []string{"123", "456", "789", "not-a-pid"} {
			if err := os.Mkdir(filepath.Join(entriesDir, name), 0o755); err != nil {
				t.Fatalf("Mkdir %s: %v", name, err)
			}
		}
		entries, err := os.ReadDir(entriesDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		previousDirectory := readProcessDirectory
		previousStatFile := readProcessStatFile
		readProcessDirectory = func(string) ([]os.DirEntry, error) {
			return entries, nil
		}
		readProcessStatFile = func(path string) ([]byte, error) {
			switch path {
			case "/proc/123/stat":
				return []byte("123 (comm) S 1 1234 1234 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 555 0"), nil
			case "/proc/456/stat":
				return nil, errors.New("gone")
			case "/proc/789/stat":
				return []byte("malformed"), nil
			default:
				return nil, errors.New("unexpected path")
			}
		}
		t.Cleanup(func() {
			readProcessDirectory = previousDirectory
			readProcessStatFile = previousStatFile
		})
		got := processChildren()
		if len(got) != 1 || len(got[1]) != 1 || got[1][0] != (processIdentity{pid: 123, token: "555"}) {
			t.Fatalf("processChildren = %v, want pid 123 under parent 1", got)
		}
	})
}
