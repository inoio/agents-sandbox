package workspaceguard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func envFrom(m map[string]string) func(string) string {
	return func(key string) string { return m[key] }
}

func hasFinding(a Assessment, pathPart, reasonPart string) bool {
	for _, f := range a.Findings {
		if strings.Contains(f.Path, pathPart) && strings.Contains(f.Reason, reasonPart) {
			return true
		}
	}
	return false
}

func TestAssessHomeAndBroadRoots(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	env := envFrom(map[string]string{})

	if got := Assess(git.Identity{BindRoot: home}, paths, env); !hasFinding(got, home, "home directory") {
		t.Errorf("home bind findings = %+v, want home directory finding", got.Findings)
	}
	project := filepath.Join(home, "project")
	if got := Assess(git.Identity{BindRoot: project}, paths, env); got.Sensitive() {
		t.Errorf("project under home findings = %+v, want none", got.Findings)
	}
	parent := filepath.Dir(home)
	if got := Assess(git.Identity{BindRoot: parent}, paths, env); !hasFinding(got, home, "home directory") {
		t.Errorf("home parent bind findings = %+v, want home directory finding", got.Findings)
	}
	if got := Assess(
		git.Identity{BindRoot: "/", CheckoutRoot: "/"},
		paths,
		env,
	); !hasFinding(
		got,
		"/",
		"filesystem root",
	) {
		t.Errorf("root bind findings = %+v, want filesystem root finding", got.Findings)
	}
	tempRoot := t.TempDir()
	tempEnv := envFrom(map[string]string{"TMPDIR": tempRoot})
	if got := Assess(git.Identity{BindRoot: filepath.Join(tempRoot, "project")}, paths, tempEnv); hasFinding(
		got,
		tempRoot,
		"temporary directory",
	) {
		t.Errorf("project under temp findings = %+v, want no temporary-directory finding", got.Findings)
	}
	if got := Assess(git.Identity{BindRoot: tempRoot}, paths, tempEnv); !hasFinding(
		got,
		tempRoot,
		"temporary directory",
	) {
		t.Errorf("temp root bind findings = %+v, want temporary-directory finding", got.Findings)
	}
}

func TestAssessLauncherAndXDGPaths(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	env := envFrom(map[string]string{})

	for _, tc := range []struct {
		name string
		root string
	}{
		{"config dir", paths.UserConfigDir()},
		{"config base", filepath.Dir(paths.UserConfigDir())},
		{"data dir", paths.UserDataDir()},
		{"state dir", paths.UserStateDir()},
		{"cache dir", paths.UserCacheDir()},
		{"inside data dir", filepath.Join(paths.UserDataDir(), "nested")},
		{"msb home", configpaths.MSBHome()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Assess(git.Identity{BindRoot: tc.root}, paths, env)
			if !got.Sensitive() {
				t.Errorf("bind %q findings = none, want launcher path finding", tc.root)
			}
		})
	}
}

func TestAssessProtectsTheShortRuntimeHome(t *testing.T) {
	configpathstest.WithRealConfigPaths(t)
	longHome := "/" + strings.Repeat("h", 40)
	t.Setenv("HOME", longHome)
	t.Setenv("XDG_DATA_HOME", "")
	shortHome := filepath.Join(longHome, ".asb", "msb")

	got := Assess(
		git.Identity{BindRoot: shortHome, CheckoutRoot: shortHome},
		configpaths.Get(),
		envFrom(map[string]string{}),
	)
	if !hasFinding(got, shortHome, "microsandbox runtime home") {
		t.Errorf("bind %q findings = %+v, want microsandbox runtime home finding", shortHome, got.Findings)
	}
}

func TestAssessCredentialPaths(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	env := envFrom(map[string]string{})

	for _, dir := range []string{".ssh", ".gnupg", ".aws", ".kube", ".docker", ".password-store"} {
		root := filepath.Join(home, dir)
		if got := Assess(git.Identity{BindRoot: root}, paths, env); !got.Sensitive() {
			t.Errorf("bind %q findings = none, want credential finding", root)
		}
	}
	if got := Assess(git.Identity{BindRoot: filepath.Join(home, ".kube", "nested")}, paths, env); !got.Sensitive() {
		t.Errorf("inside credential dir findings = none, want finding")
	}
	customGnuPG := filepath.Join(t.TempDir(), "gnupg")
	if got := Assess(
		git.Identity{BindRoot: customGnuPG},
		paths,
		envFrom(map[string]string{"GNUPGHOME": customGnuPG}),
	); !hasFinding(
		got,
		customGnuPG,
		"GnuPG",
	) {
		t.Errorf("GNUPGHOME findings = %+v, want GnuPG finding", got.Findings)
	}
}

func TestAssessEnvPaths(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	base := t.TempDir()
	kube1 := filepath.Join(base, "one", "config")
	kube2 := filepath.Join(base, "other", "config")

	got := Assess(git.Identity{BindRoot: filepath.Join(base, "one")}, paths, envFrom(map[string]string{
		"KUBECONFIG": kube1 + string(os.PathListSeparator) + kube2,
	}))
	if !hasFinding(got, kube1, "Kubernetes") {
		t.Errorf("KUBECONFIG findings = %+v, want finding for %s", got.Findings, kube1)
	}
	if hasFinding(got, kube2, "Kubernetes") {
		t.Errorf("KUBECONFIG findings = %+v, should not include the outside file %s", got.Findings, kube2)
	}

	dockerRoot := t.TempDir()
	dockerSock := filepath.Join(dockerRoot, "docker.sock")
	got = Assess(
		git.Identity{BindRoot: dockerRoot},
		paths,
		envFrom(map[string]string{"DOCKER_HOST": "tcp://127.0.0.1:2375"}),
	)
	if hasFinding(got, "2375", "Docker host") || len(got.Findings) != 0 {
		t.Errorf("tcp DOCKER_HOST findings = %+v, want none", got.Findings)
	}
	got = Assess(
		git.Identity{BindRoot: dockerRoot},
		paths,
		envFrom(map[string]string{"DOCKER_HOST": "unix://" + dockerSock}),
	)
	if !hasFinding(got, dockerSock, "Docker host") {
		t.Errorf("unix DOCKER_HOST findings = %+v, want socket finding", got.Findings)
	}

	sockDir := filepath.Join(base, "ssh-x")
	sock := filepath.Join(sockDir, "agent")
	got = Assess(git.Identity{BindRoot: sockDir}, paths, envFrom(map[string]string{"SSH_AUTH_SOCK": sock}))
	if !hasFinding(got, sock, "SSH agent") {
		t.Errorf("SSH_AUTH_SOCK findings = %+v, want socket finding", got.Findings)
	}
	missing := filepath.Join(base, "gone", "credential")
	got = Assess(
		git.Identity{BindRoot: filepath.Join(base, "gone")},
		paths,
		envFrom(map[string]string{"AWS_SHARED_CREDENTIALS_FILE": missing}),
	)
	if !hasFinding(got, missing, "AWS") {
		t.Errorf("missing AWS file findings = %+v, want finding", got.Findings)
	}
}

func TestAssessResolvesSymlinks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "home-link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	if got := Assess(
		git.Identity{BindRoot: link},
		paths,
		envFrom(map[string]string{}),
	); !hasFinding(
		got,
		home,
		"home directory",
	) {
		t.Errorf("symlinked bind findings = %+v, want resolved home finding", got.Findings)
	}
}

func TestAssessHomeLookupErrorStillChecksOtherPaths(t *testing.T) {
	configpathstest.WithMockConfigPathsHomeError(t, errors.New("no home"))
	paths := configpaths.Get()
	got := Assess(git.Identity{BindRoot: paths.UserConfigDir()}, paths, envFrom(map[string]string{}))
	if !hasFinding(got, paths.UserConfigDir(), "launcher config") {
		t.Errorf("home-error findings = %+v, want launcher config finding", got.Findings)
	}
	base := t.TempDir()
	sock := filepath.Join(base, "agent.sock")
	got = Assess(git.Identity{BindRoot: base}, paths, envFrom(map[string]string{"SSH_AUTH_SOCK": sock}))
	if !hasFinding(got, sock, "SSH agent") {
		t.Errorf("home-error env findings = %+v, want socket finding", got.Findings)
	}
	probe := t.TempDir()
	got = Assess(git.Identity{BindRoot: probe}, paths, envFrom(map[string]string{}))
	for _, finding := range got.Findings {
		if finding.Reason == "home directory" || finding.Reason == "credential directory" {
			t.Errorf("home-error findings = %+v, want no home-derived entry", got.Findings)
		}
	}
}

func TestAssessCheckoutParentHeuristic(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	env := envFrom(map[string]string{})

	root := t.TempDir()
	repo := filepath.Join(root, "sibling")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := Assess(git.Identity{BindRoot: root}, paths, env)
	if !hasFinding(got, root, "contains other checkouts") {
		t.Errorf("non-repo parent findings = %+v, want checkout-child finding", got.Findings)
	}
	got = Assess(git.Identity{BindRoot: root, CheckoutRoot: root}, paths, env)
	if hasFinding(got, root, "contains other checkouts") {
		t.Errorf("checkout bind findings = %+v, want no checkout-child finding", got.Findings)
	}
	empty := t.TempDir()
	got = Assess(git.Identity{BindRoot: empty}, paths, env)
	if hasFinding(got, empty, "contains other checkouts") {
		t.Errorf("empty dir findings = %+v, want none", got.Findings)
	}
}

func TestAssessNilEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	got := Assess(git.Identity{BindRoot: home}, paths, nil)
	if !hasFinding(got, home, "home directory") {
		t.Errorf("nil-env findings = %+v, want home finding", got.Findings)
	}
}

func TestAssessEmptyBindRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	if got := Assess(git.Identity{}, paths, envFrom(map[string]string{})); got.Sensitive() {
		t.Errorf("empty bind root findings = %+v, want none", got.Findings)
	}
	if got := resolvePath(""); got != "" {
		t.Errorf("resolvePath(\"\") = %q, want empty", got)
	}
}

func TestMatchesUnknownRelationIsNotSensitive(t *testing.T) {
	if matches(protectedSource{path: "/x", relation: Relation(99)}, "/x") {
		t.Error("matches with unknown relation = true, want false")
	}
}

func TestAssessRelativeEnvPaths(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	project := t.TempDir()
	t.Chdir(project)
	got := Assess(git.Identity{BindRoot: project}, paths, envFrom(map[string]string{
		"SSH_AUTH_SOCK": "ssh.sock",
		"KUBECONFIG":    "kube/config",
		"DOCKER_CONFIG": "docker-config",
	}))
	for _, want := range []string{
		filepath.Join(project, "ssh.sock"),
		filepath.Join(project, "kube", "config"),
		filepath.Join(project, "docker-config"),
	} {
		found := false
		for _, finding := range got.Findings {
			if finding.Path == want {
				found = true
			}
		}
		if !found {
			t.Errorf("relative env findings = %+v, want path %s", got.Findings, want)
		}
	}
}

func TestAssessDarwinLibrary(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(home, "Library")
	orig := goos
	t.Cleanup(func() { goos = orig })
	goos = "linux"
	if got := Assess(git.Identity{BindRoot: library}, paths, envFrom(map[string]string{})); got.Sensitive() {
		t.Errorf("linux Library findings = %+v, want none", got.Findings)
	}
	goos = "darwin"
	if got := Assess(
		git.Identity{BindRoot: library},
		paths,
		envFrom(map[string]string{}),
	); !hasFinding(
		got,
		library,
		"macOS Library",
	) {
		t.Errorf("darwin Library findings = %+v, want macOS Library finding", got.Findings)
	}
}

func TestAssessWithoutHomeDoesNotFlagRelativeLauncherDirs(t *testing.T) {
	configpathstest.WithRealConfigPaths(t)
	for _, name := range []string{
		"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR",
	} {
		testutil.UnsetEnv(t, name)
	}
	paths := configpaths.Get()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got := Assess(git.Identity{BindRoot: cwd, CheckoutRoot: cwd}, paths, envFrom(map[string]string{}))
	if got.Sensitive() {
		t.Fatalf("HOME-unset project findings = %+v, want none (relative launcher dirs must be skipped)", got.Findings)
	}
	sock := filepath.Join(cwd, "agent.sock")
	got = Assess(
		git.Identity{BindRoot: cwd, CheckoutRoot: cwd},
		paths,
		envFrom(map[string]string{"SSH_AUTH_SOCK": sock}),
	)
	if !hasFinding(got, sock, "SSH agent") {
		t.Errorf("HOME-unset env findings = %+v, want SSH socket finding", got.Findings)
	}
}

func TestResolvePathWithoutWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if got := resolvePath("relative"); got != "relative" {
		t.Errorf("resolvePath without cwd = %q, want relative", got)
	}
}

func TestWithinRejectsRelativeMix(t *testing.T) {
	if within("relative", "/abs") {
		t.Error("within(relative, /abs) = true, want false")
	}
}

func TestAssessXDGBaseSymlinkToHomeAncestorIsSkipped(t *testing.T) {
	configpathstest.WithRealConfigPaths(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	for _, dir := range []string{home, filepath.Join(root, "project")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	xdgLink := filepath.Join(root, "xdg-link")
	if err := os.Symlink(root, xdgLink); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgLink)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	project := filepath.Join(root, "project")
	got := Assess(
		git.Identity{BindRoot: project, CheckoutRoot: project},
		configpaths.Get(),
		envFrom(map[string]string{}),
	)
	if got.Sensitive() {
		t.Errorf("project beside home findings = %+v, want none (symlinked XDG base contains home)", got.Findings)
	}
}

func TestAssessDanglingSymlinkCredentialPathResolvesTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	base := t.TempDir()
	bind := filepath.Join(base, "workspace")
	if err := os.MkdirAll(bind, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(bind, "missing-dir", "creds.json")
	linkDir := filepath.Join(base, "links")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, "creds.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	got := Assess(
		git.Identity{BindRoot: bind, CheckoutRoot: bind},
		paths,
		envFrom(map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": link}),
	)
	if !hasFinding(got, target, "Google") {
		t.Errorf("dangling symlink findings = %+v, want resolved target %s", got.Findings, target)
	}
}

func TestResolvePathFollowsRelativeSymlinkDotSegments(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "target")
	linkDir := filepath.Join(base, "links")
	for _, dir := range []string{target, linkDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(linkDir, "relative")
	if err := os.Symlink("./../target", link); err != nil {
		t.Fatal(err)
	}
	if got := resolvePath(link); got != target {
		t.Errorf("resolvePath(relative symlink) = %q, want %q", got, target)
	}
}

func TestResolvePathFollowsSymlinkedDirectoryBeforeDotDot(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realChild := filepath.Join(base, "work", "repo", "child")
	target := filepath.Join(base, "work", "repo", "credentials.json")
	if err := os.MkdirAll(realChild, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	aliases := filepath.Join(base, "aliases")
	if err := os.MkdirAll(aliases, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(aliases, "link")
	if err := os.Symlink(realChild, link); err != nil {
		t.Fatal(err)
	}
	absolute := link + string(filepath.Separator) + ".." + string(filepath.Separator) + "credentials.json"
	if got := resolvePath(absolute); got != target {
		t.Errorf("resolvePath(absolute link/../credentials.json) = %q, want %q", got, target)
	}
	t.Chdir(base)
	relative := "aliases" + string(filepath.Separator) + "link" + string(filepath.Separator) + ".." +
		string(filepath.Separator) + "credentials.json"
	if got := resolvePath(relative); got != target {
		t.Errorf("resolvePath(relative link/../credentials.json) = %q, want %q", got, target)
	}
}

func TestResolvePathTerminatesOnSymlinkLoop(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(base, "a")
	b := filepath.Join(base, "b")
	if err := os.Symlink(b, a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatal(err)
	}
	got := resolvePath(a)
	if got != a && got != b {
		t.Errorf("resolvePath(symlink loop) = %q, want %q or %q", got, a, b)
	}
}

func TestWithinComparesExistingComponentsByFilesystemIdentity(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(base, "Upper")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(realDir, alias); err != nil {
		t.Fatal(err)
	}
	if !within(realDir, filepath.Join(alias, "missing", "file")) {
		t.Error("within(realdir, alias/missing/file) = false, want true by filesystem identity")
	}
	if !within(alias, realDir) {
		t.Error("within(alias, realdir) = false, want true by filesystem identity")
	}
	if within(filepath.Join(base, "Missing"), filepath.Join(base, "missing", "child")) {
		t.Error("within(Missing, missing/child) = true, want lexically distinct unresolved paths rejected")
	}
	if !within(filepath.Join(base, "Missing"), filepath.Join(base, "Missing", "child")) {
		t.Error("within(Missing, Missing/child) = false, want lexical descendant match")
	}
}
