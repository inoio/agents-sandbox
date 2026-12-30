package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// copyOffWrite captures what the gate asked its write seam to put where,
// reporting a call count and a configurable failure.
type copyOffWrite struct {
	key     string
	value   any
	options learnapply.LauncherKeyOptions
	calls   int
	err     error
}

// stubCopyOffWrite replaces the gate's write seam with the capture, and
// restores it when the test ends.
func stubCopyOffWrite(t *testing.T, failure error) *copyOffWrite {
	t.Helper()
	captured := &copyOffWrite{err: failure}
	original := writeHostCopyOff
	writeHostCopyOff = func(key string, value any, opts learnapply.LauncherKeyOptions) error {
		captured.key = key
		captured.value = value
		captured.options = opts
		captured.calls++
		return captured.err
	}
	t.Cleanup(func() { writeHostCopyOff = original })
	return captured
}

// testCopySlug is the repo slug the gate tests run the per-slug write against.
const testCopySlug = "widget-copy-off"

// copyOnOptions returns the gate's trigger: learning is requested while the
// resolved provision-host-config is on.
func copyOnOptions() *options.RunOptions {
	return &options.RunOptions{Learn: true, Agent: defaultAgentName}
}

// TestLearningRequiresHostCopyOffSkipsTheCopyAlreadyOff pins that a run whose
// copy is resolved off — the launcher's default, an explicit config false, or
// an explicit refusal this run carries, which Build materializes as the
// pointer — passes the gate without any question or write.
func TestLearningRequiresHostCopyOffSkipsTheCopyAlreadyOff(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	writes := stubCopyOffWrite(t, nil)

	starts := learningRequiresHostCopyOff(ui, copyOffPointerRunOptions(t), testCopySlug, defaultAgentName)

	require.True(t, starts)
	require.Zero(t, writes.calls)
	require.Nil(t, ui.ConfirmCalls)
}

// copyOffPointerRunOptions carries the run-level refusal the manual setup
// choice sets, so the resolved copy is off for this run. runoptions.Build
// materializes the resolved config value the same way.
func copyOffPointerRunOptions(t *testing.T) *options.RunOptions {
	t.Helper()
	off := false
	return &options.RunOptions{Learn: true, ProvisionHostConfig: &off}
}

// TestLearningRequiresHostCopyOffRefusesWhileTheProjectOwnsTheCopy pins that a
// project-owned copy refuses the ask before it happens and names the layer,
// because the after-yes write would refuse too.
func TestLearningRequiresHostCopyOffRefusesWhileTheProjectOwnsTheCopy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	testutil.WriteFile(t, paths.ProjectConfigDir(), "config.yaml", "provision-host-config: true\n")
	ui := &termiotest.Mock{}
	writes := stubCopyOffWrite(t, nil)

	starts := learningRequiresHostCopyOff(ui, copyOnOptions(), testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Zero(t, writes.calls)
	require.Empty(t, ui.ConfirmCalls)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "provision-host-config is set in the project config")
	require.Contains(t, ui.WarnCalls[0], "config harden")
}

// TestLearningRequiresHostCopyOffRefusesWhileTheEnvSetsTheCopy pins that an
// environment variable that sets the key refuses the ask the same way,
// pointing at unsetting it — even when the project layer also sets the copy,
// because the variable overrides every file layer.
func TestLearningRequiresHostCopyOffRefusesWhileTheEnvSetsTheCopy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", "true")
	ui := &termiotest.Mock{}
	writes := stubCopyOffWrite(t, nil)

	starts := learningRequiresHostCopyOff(ui, copyOnOptions(), testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Zero(t, writes.calls)
	require.Empty(t, ui.ConfirmCalls)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "AGENTS_SANDBOX_PROVISION_HOST_CONFIG environment variable")
}

// TestLearningRequiresHostCopyOffIsNotAskedNonInteractively pins that a
// terminal that cannot answer, --yes included, takes the no answer without
// asking, and carries the same pointer an explicit no carries next to its own
// reason: the setup answer, its review-first variant while a session is
// pending.
func TestLearningRequiresHostCopyOffIsNotAskedNonInteractively(t *testing.T) {
	for name, test := range map[string]struct {
		pendingSession bool
	}{
		"setup answer":         {},
		"review while pending": {pendingSession: true},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			if test.pendingSession {
				key := state.Key{Slug: mustIdentity(t, ".").CheckoutSlug, Agent: defaultAgentName}
				seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-noninteractive"})
			}
			ui := &termiotest.Mock{HasTerminalResult: false}
			writes := stubCopyOffWrite(t, nil)

			starts := learningRequiresHostCopyOff(ui, copyOnOptions(), testCopySlug, defaultAgentName)

			require.False(t, starts)
			require.Zero(t, writes.calls)
			require.Empty(t, ui.ConfirmCalls)
			require.Len(t, ui.WarnCalls, 2)
			require.Contains(t, ui.WarnCalls[0], "cannot be asked")
			pointer := ui.WarnCalls[1]
			require.Contains(t, pointer, "provision-host-config stays on deliberately")
			require.Contains(t, pointer, "agents-sandbox run --agent "+defaultAgentName+" --setup")
			review := learn.ReviewCommand(defaultAgentName)
			if test.pendingSession {
				require.Contains(t, pointer, review)
			} else {
				require.NotContains(t, pointer, review,
					"without a pending session the pointer keeps its setup answer")
			}
		})
	}
}

// TestLearningRequiresHostCopyOffWritesThePerSlugSettingOnAYes pins the yes
// outcome: one question defaulting to no, the per-slug write of
// provision-host-config, and the run-level refusal that turns the raw copy
// off for this run.
func TestLearningRequiresHostCopyOffWritesThePerSlugSettingOnAYes(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.ConfirmFn = func(prompt string) bool {
		require.Contains(t, prompt, "Set provision-host-config: false in the per-repository agents-sandbox config?")
		return true
	}
	writes := stubCopyOffWrite(t, nil)
	opts := copyOnOptions()

	starts := learningRequiresHostCopyOff(ui, opts, testCopySlug, defaultAgentName)

	require.True(t, starts)
	require.Equal(t, 1, writes.calls)
	require.Equal(t, "provision-host-config", writes.key)
	require.Equal(t, false, writes.value)
	require.Equal(t, testCopySlug, writes.options.Slug)
	require.Equal(t, paths, writes.options.Paths)
	require.NotNil(t, writes.options.SetByFlag, "the gate threads the run's flag set through the write")
	require.NotNil(t, opts.ProvisionHostConfig)
	require.False(t, *opts.ProvisionHostConfig)
	require.Len(t, ui.ConfirmCalls, 1)
	wantWritten := "Wrote provision-host-config: false to " +
		filepath.Join(paths.UserSlugConfigDir(testCopySlug), "config.yaml")
	require.Contains(t, ui.InfoCalls[0], wantWritten)
	require.Contains(t, ui.InfoCalls[0], "off for this run")
}

// TestLearningRequiresHostCopyOffStaysOffOnANo pins that a no writes nothing,
// keeps the copy on, and names the manual setup choice as the way to configure
// the checkout without the raw copy.
func TestLearningRequiresHostCopyOffStaysOffOnANo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false}
	writes := stubCopyOffWrite(t, nil)
	opts := copyOnOptions()

	starts := learningRequiresHostCopyOff(ui, opts, testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Zero(t, writes.calls)
	require.Len(t, ui.ConfirmCalls, 1)
	require.Nil(t, opts.ProvisionHostConfig)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "provision-host-config stays on deliberately")
	require.Contains(t, ui.WarnCalls[0], "agents-sandbox run --agent "+defaultAgentName+" --setup")
	require.NotContains(t, ui.WarnCalls[0], learn.ReviewCommand(defaultAgentName),
		"without a pending session the pointer keeps its setup answer")
}

// TestLearningRequiresHostCopyOffPointsAtTheReviewWhileASessionIsPending pins
// that a checkout still holding the learning-session record is pointed at its
// review first, since a pending record keeps --setup from reopening.
func TestLearningRequiresHostCopyOffPointsAtTheReviewWhileASessionIsPending(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	identity := mustIdentity(t, ".")
	key := state.Key{Slug: identity.CheckoutSlug, Agent: defaultAgentName}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-pending"})
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.ConfirmResult = false
	writes := stubCopyOffWrite(t, nil)

	starts := learningRequiresHostCopyOff(ui, copyOnOptions(), testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Zero(t, writes.calls)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], learn.ReviewCommand(defaultAgentName))
}

// TestLearningRequiresHostCopyOffSurfacesAWriteFailure pins that a refused or
// failed write keeps learning off and does not pretend the copy is off now.
func TestLearningRequiresHostCopyOffSurfacesAWriteFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeFailure := errors.New("refused by the plan")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.ConfirmResult = true
	writes := stubCopyOffWrite(t, writeFailure)
	opts := copyOnOptions()

	starts := learningRequiresHostCopyOff(ui, opts, testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Equal(t, 1, writes.calls)
	require.Nil(t, opts.ProvisionHostConfig)
	require.False(t, opts.Learn, "the failed write keeps learning off")
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "Learning stays off")
	require.Contains(t, ui.WarnCalls[0], writeFailure.Error())
}

// TestLearningRequiresHostCopyOffKeepsLearningOffWhenTheAnswerDrops pins that
// a question the terminal could not answer keeps learning off, without writing
// anything, and carries the same pointer an explicit no carries next to the
// reason the answer dropped.
func TestLearningRequiresHostCopyOffKeepsLearningOffWhenTheAnswerDrops(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmErr: errors.New("input closed")}
	writes := stubCopyOffWrite(t, nil)

	opts := copyOnOptions()
	starts := learningRequiresHostCopyOff(ui, opts, testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Zero(t, writes.calls)
	require.Len(t, ui.WarnCalls, 2)
	require.Contains(t, ui.WarnCalls[0], "could not be answered")
	require.Contains(t, ui.WarnCalls[0], "input closed")
	pointer := ui.WarnCalls[1]
	require.Contains(t, pointer, "provision-host-config stays on deliberately")
	require.Contains(t, pointer, "agents-sandbox run --agent "+defaultAgentName+" --setup")
	require.NotContains(t, pointer, learn.ReviewCommand(defaultAgentName),
		"without a pending session the pointer keeps its setup answer")
	require.False(t, opts.Learn, "the dropped answer keeps learning off")
}

// TestLearningRequiresHostCopyOffKeepsTheSetupPointerWithAnUnreadableSession
// pins the pointer is best effort: a session state the launcher cannot read,
// or an identity it cannot resolve, keeps the setup answer instead of the
// review pointer.
func TestLearningRequiresHostCopyOffKeepsTheSetupPointerWithAnUnreadableSession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	identity := mustIdentity(t, ".")
	key := state.Key{Slug: identity.CheckoutSlug, Agent: defaultAgentName}
	require.NoError(t, os.MkdirAll(filepath.Join(state.KeyDir(key), "state.yaml"), 0o700))

	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.ConfirmResult = false

	starts := learningRequiresHostCopyOff(ui, copyOnOptions(), testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Len(t, ui.WarnCalls, 1)
	require.NotContains(t, ui.WarnCalls[0], learn.ReviewCommand(defaultAgentName))
	require.Contains(t, ui.WarnCalls[0], "agents-sandbox run --agent "+defaultAgentName+" --setup")

	original := resolveIdentity
	resolveIdentity = func(string) (git.Identity, error) { return git.Identity{}, errors.New("no identity") }
	t.Cleanup(func() { resolveIdentity = original })
	ui2 := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false}

	starts = learningRequiresHostCopyOff(ui2, copyOnOptions(), testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Len(t, ui2.WarnCalls, 1)
	require.NotContains(t, ui2.WarnCalls[0], learn.ReviewCommand(defaultAgentName))
}

// TestLearningRequiresHostCopyOffNamesTheEnvOverTheProjectLayer pins the
// precedence the refusal follows: when both layers own the copy, the line
// names the environment variable, since unsetting it is the first step back.
func TestLearningRequiresHostCopyOffNamesTheEnvOverTheProjectLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	testutil.WriteFile(t, paths.ProjectConfigDir(), "config.yaml", "provision-host-config: true\n")
	t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", "true")
	ui := &termiotest.Mock{}
	writes := stubCopyOffWrite(t, nil)

	starts := learningRequiresHostCopyOff(ui, copyOnOptions(), testCopySlug, defaultAgentName)

	require.False(t, starts)
	require.Zero(t, writes.calls)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "AGENTS_SANDBOX_PROVISION_HOST_CONFIG environment variable")
}

// TestLearningSessionPendingWithoutAnIdentity pins that a checkout whose
// identity does not resolve keeps the setup pointer: the state body of the
// slug the launcher could not resolve is never read as a pending session.
func TestLearningSessionPendingWithoutAnIdentity(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	seedLearnState(t, state.Key{Slug: "", Agent: defaultAgentName}, state.LearnSession{HomeVolume: "vol-rootless"})
	original := resolveIdentity
	resolveIdentity = func(string) (git.Identity, error) { return git.Identity{}, errors.New("no identity") }
	t.Cleanup(func() { resolveIdentity = original })

	require.False(t, learningSessionPending(defaultAgentName))
}

// TestLearningLayerRefusalNeedsAnOwnedLayer pins that the refusal names a
// layer only when the layer resolver owns one: with nothing set at all, and a
// resolver whose project layer is absent, the empty owner never reads as
// project-owned, and a copy the generic user layer owns stays with the ask.
func TestLearningLayerRefusalNeedsAnOwnedLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	layerlessPaths := configpaths.WithoutProjectLayer(configpaths.Get())

	require.Empty(t, learningCopyLayerRefusal(layerlessPaths, testCopySlug))

	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: true\n")

	require.Empty(t, learningCopyLayerRefusal(layerlessPaths, testCopySlug))
}
