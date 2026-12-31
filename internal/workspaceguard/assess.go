package workspaceguard

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
)

// Relation describes how a protected path and the bind source must overlap to
// be a finding.
type Relation int

const (
	// BroadRoot is a directory that normally contains projects; only binding the
	// root itself or one of its ancestors is a finding.
	BroadRoot Relation = iota
	// SensitiveDirectory is a directory that must not overlap the bind source at
	// all.
	SensitiveDirectory
	// SensitiveFile is a file or socket that must not lie inside the bind source.
	SensitiveFile
)

// Finding is one sensitive host path matched against the bind source.
type Finding struct {
	Path   string
	Reason string
}

// Assessment is the result of checking a workspace bind against protected host
// paths.
type Assessment struct {
	BindRoot     string
	SharedGitDir string
	Findings     []Finding
}

// Sensitive reports whether any protected path matched.
func (a Assessment) Sensitive() bool { return len(a.Findings) > 0 }

type protectedSource struct {
	path     string
	reason   string
	relation Relation
}

var goos = runtime.GOOS

// Assess checks the identity's /workspace bind source and any outside-worktree
// shared git dir against the protected host paths derived from paths and env.
func Assess(identity git.Identity, paths configpaths.ConfigPaths, env func(string) string) Assessment {
	if env == nil {
		env = func(string) string { return "" }
	}
	bindRoot := resolvePath(identity.BindRoot)
	assessment := Assessment{BindRoot: bindRoot, SharedGitDir: "", Findings: nil}
	sources := protectedSources(paths, env)

	for _, source := range sources {
		if matches(source, bindRoot) {
			assessment.Findings = append(assessment.Findings, Finding{
				Path:   source.path,
				Reason: source.reason,
			})
		}
	}
	if identity.OutsideWorktree && identity.SharedGitDir != "" {
		sharedGitDir := resolvePath(identity.SharedGitDir)
		assessment.SharedGitDir = sharedGitDir
		for _, source := range sources {
			if matches(source, sharedGitDir) {
				assessment.Findings = append(assessment.Findings, Finding{
					Path:   source.path,
					Reason: "outside-worktree shared git dir: " + source.reason,
				})
			}
		}
	}
	if identity.CheckoutRoot == "" && bindRoot != "" && git.HasCheckoutChild(bindRoot) {
		assessment.Findings = append(assessment.Findings, Finding{
			Path:   bindRoot,
			Reason: "contains other checkouts",
		})
	}
	return assessment
}

func matches(source protectedSource, bindRoot string) bool {
	if bindRoot == "" {
		return false
	}
	switch source.relation {
	case BroadRoot:
		return within(bindRoot, source.path)
	case SensitiveDirectory:
		return within(source.path, bindRoot) || within(bindRoot, source.path)
	case SensitiveFile:
		return within(bindRoot, source.path)
	}
	return false
}

type addProtectedSource func(path, reason string, relation Relation)

func protectedSources(paths configpaths.ConfigPaths, env func(string) string) []protectedSource {
	var sources []protectedSource
	seen := map[string]bool{}
	add := func(path, reason string, relation Relation) {
		if path == "" {
			return
		}
		resolved := resolvePath(path)
		if resolved == "" || seen[resolved] {
			return
		}
		seen[resolved] = true
		sources = append(sources, protectedSource{path: resolved, reason: reason, relation: relation})
	}
	home, homeErr := paths.UserHomeDir()
	if homeErr == nil {
		home = resolvePath(home)
	}
	addBroadRoots(add, env, home, homeErr)
	addLauncherDirectories(add, paths, home, homeErr)
	addCredentialDirectories(add, env, home, homeErr)
	addSensitiveFiles(add, env)
	return sources
}

func addBroadRoots(add addProtectedSource, env func(string) string, home string, homeErr error) {
	if homeErr == nil {
		// Broad roots register first so a shared path keeps the broader relation.
		add(home, "home directory", BroadRoot)
	}
	add("/", "filesystem root", BroadRoot)
	if temp := env("TMPDIR"); temp != "" {
		add(temp, "temporary directory", BroadRoot)
	}
	add("/tmp", "temporary directory", BroadRoot)
	add("/var/tmp", "temporary directory", BroadRoot)
}

func addLauncherDirectories(
	add addProtectedSource,
	paths configpaths.ConfigPaths,
	home string,
	homeErr error,
) {
	configDir := paths.UserConfigDir()
	dataDir := paths.UserDataDir()
	stateDir := paths.UserStateDir()
	cacheDir := paths.UserCacheDir()
	addAbsolute := func(dir, reason string) {
		if !filepath.IsAbs(dir) {
			// Without HOME, xdgBaseDir yields relative fallbacks under the CWD;
			// protecting those would mark every project inside that CWD.
			return
		}
		add(dir, reason, SensitiveDirectory)
	}
	addAbsolute(configDir, "launcher config directory")
	addAbsolute(dataDir, "launcher data directory")
	addAbsolute(stateDir, "launcher state directory")
	addAbsolute(cacheDir, "launcher cache directory")
	addAbsolute(filepath.Join(dataDir, "msb"), "microsandbox runtime home")
	addXDGBase := func(dir, reason string) {
		base := filepath.Dir(dir)
		if !filepath.IsAbs(base) {
			return
		}
		base = resolvePath(base)
		if homeErr == nil && within(base, home) {
			// A base that contains home is itself covered by the home rule; adding
			// it would reject every project under home.
			return
		}
		add(base, reason, SensitiveDirectory)
	}
	addXDGBase(configDir, "XDG config base")
	addXDGBase(dataDir, "XDG data base")
	addXDGBase(stateDir, "XDG state base")
	addXDGBase(cacheDir, "XDG cache base")
}

func addCredentialDirectories(
	add addProtectedSource,
	env func(string) string,
	home string,
	homeErr error,
) {
	add(env("XDG_RUNTIME_DIR"), "XDG runtime directory", SensitiveDirectory)
	add(env("GNUPGHOME"), "GnuPG home", SensitiveDirectory)
	add(env("DOCKER_CONFIG"), "Docker config directory", SensitiveDirectory)
	add(env("AZURE_CONFIG_DIR"), "Azure config directory", SensitiveDirectory)
	if homeErr != nil {
		return
	}
	for _, name := range []string{".ssh", ".gnupg", ".aws", ".kube", ".docker", ".password-store"} {
		add(filepath.Join(home, name), "credential directory", SensitiveDirectory)
	}
	if goos == "darwin" {
		add(filepath.Join(home, "Library"), "macOS Library", SensitiveDirectory)
	}
}

func addSensitiveFiles(add addProtectedSource, env func(string) string) {
	add(env("SSH_AUTH_SOCK"), "SSH agent socket", SensitiveFile)
	if dockerHost := env("DOCKER_HOST"); dockerHost != "" {
		if parsed, err := url.Parse(dockerHost); err == nil && parsed.Scheme == "unix" && parsed.Path != "" {
			add(filepath.FromSlash(parsed.Path), "Docker host socket", SensitiveFile)
		}
	}
	for _, kubeconfig := range filepath.SplitList(env("KUBECONFIG")) {
		add(kubeconfig, "Kubernetes config", SensitiveFile)
	}
	add(env("AWS_SHARED_CREDENTIALS_FILE"), "AWS configuration", SensitiveFile)
	add(env("AWS_CONFIG_FILE"), "AWS configuration", SensitiveFile)
	add(env("AWS_WEB_IDENTITY_TOKEN_FILE"), "AWS configuration", SensitiveFile)
	add(env("GOOGLE_APPLICATION_CREDENTIALS"), "Google credentials", SensitiveFile)
	add(env("GIT_CONFIG_GLOBAL"), "git config", SensitiveFile)
}

// resolvePath makes path absolute and resolves symlinks, retaining missing
// target components so a dangling symlink still compares by the path it points
// at and a nonexistent candidate still compares by its physical parent.
func resolvePath(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	volume := filepath.VolumeName(abs)
	resolved := volume + string(filepath.Separator)
	pending := splitPath(abs[len(volume):])
	symlinks := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		candidate := filepath.Join(resolved, part)
		info, lstatErr := os.Lstat(candidate)
		if lstatErr != nil {
			return filepath.Join(append([]string{candidate}, pending...)...)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved = candidate
			continue
		}
		symlinks++
		target, readErr := os.Readlink(candidate)
		if symlinks > 255 || readErr != nil || target == "" {
			return filepath.Join(append([]string{candidate}, pending...)...)
		}
		if filepath.IsAbs(target) {
			resolved = volume + string(filepath.Separator)
			target = target[len(filepath.VolumeName(target)):]
		}
		pending = append(splitPath(target), pending...)
	}
	return filepath.Clean(resolved)
}

func splitPath(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool {
		return r == rune(filepath.Separator)
	})
}

// within reports whether child is parent or under it. Existing components
// compare by filesystem identity so a case-insensitive volume matches .SSH to
// .ssh; unresolved components compare lexically.
func within(parent, child string) bool {
	if !filepath.IsAbs(parent) || !filepath.IsAbs(child) {
		return false
	}
	parentParts := splitPath(filepath.Clean(parent))
	childParts := splitPath(filepath.Clean(child))
	for i, parentPart := range parentParts {
		if i >= len(childParts) {
			return false
		}
		if parentPart == childParts[i] {
			continue
		}
		parentInfo, parentErr := os.Stat(prefixPath(parentParts[:i+1]))
		childInfo, childErr := os.Stat(prefixPath(childParts[:i+1]))
		if parentErr != nil || childErr != nil || !os.SameFile(parentInfo, childInfo) {
			return false
		}
	}
	return true
}

func prefixPath(parts []string) string {
	all := make([]string, 0, len(parts)+1)
	all = append(all, string(filepath.Separator))
	all = append(all, parts...)
	return filepath.Join(all...)
}
