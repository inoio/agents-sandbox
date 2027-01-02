package image

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed data/Dockerfile
var embeddedBaseToolsBlock []byte

//go:embed data/agents-sandbox-path.sh
var embeddedPathMergeScript []byte

//go:embed data/msb-trust.sh
var embeddedTrustHelperScript []byte

//go:embed data/msb-trust.LICENSE
var embeddedTrustHelperLicense []byte

//go:embed guestcmd
var embeddedGuestHelperSources embed.FS

// guestHelperSourceTree is the filesystem the helper source list is read from.
// It is a variable so a test can substitute a changed tree for the identity
// check.
type guestHelperSourceTree interface {
	fs.ReadDirFS
	fs.ReadFileFS
}

var guestHelperSources guestHelperSourceTree = embeddedGuestHelperSources

// guestHelperSourceDir is the build-context directory carrying the helper
// sources.
const guestHelperSourceDir = "guestcmd"

// pathMergeScript returns the profile.d merge script shipped in the build
// context and installed into the image.
func pathMergeScript() []byte { return embeddedPathMergeScript }

// trustHelperScript returns the CA-trust helper shipped in the build context and
// installed into the image. The bytes are vendored verbatim from microsandbox;
// data/msb-trust.LICENSE records the upstream version and re-sync command.
func trustHelperScript() []byte { return embeddedTrustHelperScript }

// trustHelperLicense returns the license shipped beside the CA-trust helper.
// The helper is upstream's Apache-2.0 work, so every recipient — the release
// binary that embeds these bytes, and the runner image that installs them — has
// to receive the license copy section 4(a) requires.
func trustHelperLicense() []byte { return embeddedTrustHelperLicense }

// guestHelperSourceFiles returns the guest helper's production .go sources in
// deterministic name order as build-context entries under guestcmd/, including
// nested packages such as guestcmd/homemanifest. Test files stay out of the
// image context.
func guestHelperSourceFiles() []buildContextFile {
	var files []buildContextFile
	appendGuestHelperSources(guestHelperSourceDir, &files)
	sort.Slice(files, func(i, j int) bool {
		return guestHelperSourceLess(files[i], files[j])
	})
	return files
}

func guestHelperSourceLess(a, b buildContextFile) bool {
	return a.name < b.name
}

func appendGuestHelperSources(directory string, files *[]buildContextFile) {
	entries, err := guestHelperSources.ReadDir(directory)
	if err != nil {
		panic(fmt.Sprintf("read embedded %s sources: %v", directory, err))
	}
	for _, entry := range entries {
		asset := path.Join(directory, entry.Name())
		if entry.IsDir() {
			appendGuestHelperSources(asset, files)
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		content, err := guestHelperSources.ReadFile(asset)
		if err != nil {
			panic(fmt.Sprintf("read embedded %s: %v", asset, err))
		}
		*files = append(*files, buildContextFile{name: asset, content: content, mode: dockerfileMode})
	}
}
