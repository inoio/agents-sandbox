package prepare

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

func staleDispositionPlan(reasons ...string) image.ImagePlan {
	if len(reasons) == 0 {
		reasons = []string{"project Dockerfile changed"}
	}
	return image.ImagePlan{
		Tag:          "img:tag",
		AgentName:    "opencode2",
		AgentVersion: "1.0.0",
		DockerfileID: "new-dockerfile-id",
		NeedsBuild:   true,
		Reasons:      reasons,
		Current: image.ImageInfo{
			DockerTag:    "img:tag",
			Digest:       "sha256:old",
			AgentVersion: "1.0.0",
		},
		HasCurrent: true,
	}
}

func dispositionRequest(plan image.ImagePlan, opts options.RunOptions, ui termio.UI) imageDispositionRequest {
	return imageDispositionRequest{
		Plan:     plan,
		Opts:     opts,
		Key:      state.Key{Slug: "widget-abc", Agent: "opencode2"},
		Paths:    configpaths.Get(),
		UI:       ui,
		Eligible: true,
	}
}

func TestResolveImageDispositionNonInteractiveAlwaysNow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("a non-interactive ask must not prompt")
		return "", nil
	}

	got, err := resolveImageDisposition(dispositionRequest(staleDispositionPlan(), options.RunOptions{}, &ui))
	if err != nil {
		t.Fatalf("resolveImageDisposition: %v", err)
	}
	if got != imageDispositionNow {
		t.Errorf("disposition = %v, want now", got)
	}
}

func TestResolveImageDispositionIneligibleAlwaysNow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cases := []struct {
		name     string
		plan     image.ImagePlan
		opts     options.RunOptions
		eligible bool
	}{
		{
			name: "no current image",
			plan: image.ImagePlan{
				AgentVersion: "1.0.0",
				NeedsBuild:   true,
				Reasons:      []string{"runner image not present locally"},
				HasCurrent:   false,
			},
			eligible: true,
		},
		{
			name:     "ineligible VM or recreate",
			plan:     staleDispositionPlan(),
			opts:     options.RunOptions{ImageRebuild: "ask"},
			eligible: false,
		},
		{
			name:     "explicit rebuild",
			plan:     staleDispositionPlan(),
			opts:     options.RunOptions{Rebuild: true, ImageRebuild: "ask"},
			eligible: true,
		},
		{
			name: "explicit differing agent version",
			plan: func() image.ImagePlan {
				p := staleDispositionPlan("agent version changed")
				p.AgentVersion = "2.0.0"
				return p
			}(),
			opts:     options.RunOptions{AgentVersion: "2.0.0", ImageRebuild: "ask"},
			eligible: true,
		},
		{
			name: "no rebuild reuses the current image",
			plan: func() image.ImagePlan {
				p := staleDispositionPlan()
				p.NeedsBuild = false
				return p
			}(),
			opts:     options.RunOptions{NoRebuild: true, ImageRebuild: "background"},
			eligible: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Fatal("an ineligible path must not prompt")
				return "", nil
			}
			req := dispositionRequest(tc.plan, tc.opts, &ui)
			req.Eligible = tc.eligible
			got, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got != imageDispositionNow {
				t.Errorf("disposition = %v, want now", got)
			}
		})
	}
}

func TestResolveImageDispositionPolicyNowBackgroundAsk(t *testing.T) {
	t.Run("now never prompts", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("image.rebuild=now must not prompt")
			return "", nil
		}
		got, err := resolveImageDisposition(dispositionRequest(
			staleDispositionPlan(),
			options.RunOptions{ImageRebuild: "now"},
			&ui,
		))
		if err != nil || got != imageDispositionNow {
			t.Errorf("resolveImageDisposition = (%v, %v), want (now, nil)", got, err)
		}
		if !slices.ContainsFunc(ui.InfoCalls, func(line string) bool {
			return strings.Contains(line, viperconfig.KeyImageRebuild) && strings.Contains(line, "now")
		}) {
			t.Errorf("InfoCalls = %v, want an info line naming %s: now",
				ui.InfoCalls, viperconfig.KeyImageRebuild)
		}
	})

	t.Run("background never prompts", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("image.rebuild=background must not prompt")
			return "", nil
		}
		got, err := resolveImageDisposition(dispositionRequest(
			staleDispositionPlan(),
			options.RunOptions{ImageRebuild: "background"},
			&ui,
		))
		if err != nil || got != imageDispositionBackground {
			t.Errorf("resolveImageDisposition = (%v, %v), want (background, nil)", got, err)
		}
		if !slices.ContainsFunc(ui.InfoCalls, func(line string) bool {
			return strings.Contains(line, viperconfig.KeyImageRebuild) && strings.Contains(line, "background")
		}) {
			t.Errorf("InfoCalls = %v, want an info line naming %s: background",
				ui.InfoCalls, viperconfig.KeyImageRebuild)
		}
	})

	for answer, want := range map[string]imageDisposition{
		"1": imageDispositionNow,
		"2": imageDispositionBackground,
		"3": imageDispositionKeep,
	} {
		t.Run("ask maps "+answer, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			var choices []termio.Choice
			var prompt string
			ui.SelectFn = func(gotPrompt string, gotChoices []termio.Choice, _ string) (string, error) {
				prompt = gotPrompt
				choices = gotChoices
				return answer, nil
			}
			got, err := resolveImageDisposition(dispositionRequest(staleDispositionPlan(), options.RunOptions{}, &ui))
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got != want {
				t.Errorf("disposition = %v, want %v", got, want)
			}
			if !strings.Contains(prompt, "project Dockerfile changed") {
				t.Errorf("prompt = %q, want the build reason named", prompt)
			}
			if len(choices) != 3 {
				t.Errorf("choice count = %d, want 3", len(choices))
			}
			wantConfirms := 0
			if want != imageDispositionKeep {
				wantConfirms = 1
			}
			if len(ui.ConfirmCalls) != wantConfirms {
				t.Errorf("confirm calls = %d, want %d", len(ui.ConfirmCalls), wantConfirms)
			}
		})
	}

	for answer, wantValue := range map[string]string{"1": "now", "2": "background"} {
		t.Run("ask remembers choice "+answer+" to user config", func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			if err := os.MkdirAll(paths.UserSlugConfigDir("widget-abc"), 0o755); err != nil {
				t.Fatal(err)
			}
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.ConfirmResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return answer, nil }

			if _, err := resolveImageDisposition(
				dispositionRequest(staleDispositionPlan(), options.RunOptions{}, &ui),
			); err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			value, ok := viperconfig.SettingValue(paths, "widget-abc", viperconfig.KeyImageRebuild)
			if !ok || value != wantValue {
				t.Errorf("%s = %v (found %v), want %q", viperconfig.KeyImageRebuild, value, ok, wantValue)
			}
			if _, err := os.Stat(filepath.Join(paths.ProjectConfigDir(), "config.yaml")); err == nil {
				t.Error("remember wrote a project config file, want only the user layer")
			}
		})
	}
}

func TestDialogueNamesBuildReasons(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	var prompt string
	ui.SelectFn = func(gotPrompt string, _ []termio.Choice, _ string) (string, error) {
		prompt = gotPrompt
		return "1", nil
	}
	reasons := []string{"project Dockerfile changed", "base image updated"}
	if _, _, err := promptImageDisposition(&ui, reasons); err != nil {
		t.Fatalf("promptImageDisposition: %v", err)
	}
	for _, reason := range reasons {
		if !strings.Contains(prompt, reason) {
			t.Errorf("prompt %q lacks build reason %q", prompt, reason)
		}
	}
}

func TestRememberImageRebuildAnswerNeverRewritesTheProjectConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	projectDir := paths.ProjectConfigDir()
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	original := "image:\n  rebuild: ask\n"
	if err := os.WriteFile(filepath.Join(projectDir, "config.yaml"), []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := rememberImageRebuildAnswer(paths, options.RunOptions{}, state.Key{Slug: "widget-abc"}, "background")
	if err == nil || !strings.Contains(err.Error(), "project config") {
		t.Errorf("rememberImageRebuildAnswer = %v, want a refusal naming the project config", err)
	}
	if content, _ := os.ReadFile(filepath.Join(projectDir, "config.yaml")); string(content) != original {
		t.Errorf("project config.yaml = %q, want it untouched", content)
	}
}

func TestRememberImageRebuildAnswerRefusesAnOverridingEnvironmentVariable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_IMAGE_REBUILD", "ask")

	if _, err := rememberImageRebuildAnswer(
		configpaths.Get(),
		options.RunOptions{},
		state.Key{Slug: "widget-abc"},
		"background",
	); err == nil ||
		!strings.Contains(err.Error(), "AGENTS_SANDBOX_IMAGE_REBUILD") {
		t.Errorf("rememberImageRebuildAnswer = %v, want the environment variable named", err)
	}
}

func TestRememberImageRebuildAnswerWritesToUserLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	if err := os.MkdirAll(paths.UserSlugConfigDir("widget-abc"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := rememberImageRebuildAnswer(
		paths,
		options.RunOptions{ConfigSlug: "widget-abc"},
		state.Key{Slug: "other-checkout"},
		"now",
	)
	if err != nil {
		t.Fatalf("rememberImageRebuildAnswer: %v", err)
	}
	if dir != paths.UserSlugConfigDir("widget-abc") {
		t.Errorf("dir = %q, want the per-slug user config", dir)
	}
	value, ok := viperconfig.SettingValue(paths, "widget-abc", viperconfig.KeyImageRebuild)
	if !ok || value != "now" {
		t.Errorf("%s = %v (found %v), want now", viperconfig.KeyImageRebuild, value, ok)
	}
}

func TestReconcileSupersededPendingImage(t *testing.T) {
	cases := []struct {
		name        string
		pending     state.PendingImage
		skipVM      bool
		wantCleared bool
	}{
		{
			name: "superseded built marker clears",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusBuilt,
				SourceSignature: "old-source",
				Digest:          "sha256:old",
				Ref:             "old:ref",
				CreatedAt:       time.Now(),
			},
			wantCleared: true,
		},
		{
			name: "same source stays",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusLoaded,
				SourceSignature: "new-source",
				Digest:          "sha256:old",
				CreatedAt:       time.Now(),
			},
			wantCleared: false,
		},
		{
			name: "building upgrade preserves its fields",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusBuilding,
				SourceSignature: "old-source",
				Trigger:         "upgrade",
				AgentVersion:    "9.9.9",
				CreatedAt:       time.Now(),
			},
			wantCleared: false,
		},
		{
			name: "skip VM leaves marker untouched",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusBuilt,
				SourceSignature: "old-source",
				Digest:          "sha256:old",
				CreatedAt:       time.Now(),
			},
			skipVM:      true,
			wantCleared: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "widget-abc", Agent: "opencode2"}
			if err := state.WritePendingImage(k, tc.pending); err != nil {
				t.Fatalf("WritePendingImage: %v", err)
			}
			ui := termiotest.NewTestMock(t)
			reconcileSupersededPendingImage(k, "new-source", tc.skipVM, &ui)
			got, err := state.ReadPendingImage(k)
			if tc.wantCleared {
				if !errors.Is(err, state.ErrPendingImageNotFound) {
					t.Fatalf("ReadPendingImage = %+v, %v; want cleared", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadPendingImage: %v", err)
			}
			if got.Status != tc.pending.Status ||
				got.SourceSignature != tc.pending.SourceSignature ||
				got.Trigger != tc.pending.Trigger ||
				got.AgentVersion != tc.pending.AgentVersion ||
				got.Digest != tc.pending.Digest ||
				got.Ref != tc.pending.Ref ||
				!got.CreatedAt.Equal(tc.pending.CreatedAt) {
				t.Errorf("pending marker = %+v, want preserved %+v", got, tc.pending)
			}
		})
	}
}

func TestClearAdoptedPendingImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	pending := state.PendingImage{
		Status:    state.PendingImageStatusLoaded,
		Digest:    "sha256:target",
		Ref:       "slug:agent.target",
		CreatedAt: time.Now(),
	}
	info := image.ImageInfo{Digest: "sha256:target", Ref: "slug:agent.target"}
	for _, tc := range []struct {
		name        string
		boot        vm.VMBoot
		skipVM      bool
		info        image.ImageInfo
		wantCleared bool
	}{
		{name: "created on target clears", boot: vm.VMBootCreated, info: info, wantCleared: true},
		{name: "connected keeps", boot: vm.VMBootConnected, info: info, wantCleared: false},
		{name: "started keeps", boot: vm.VMBootStarted, info: info, wantCleared: false},
		{name: "mismatched image keeps", boot: vm.VMBootCreated, info: image.ImageInfo{Digest: "sha256:other", Ref: "slug:agent.other"}, wantCleared: false},
		{name: "skip VM keeps", boot: vm.VMBootCreated, skipVM: true, info: info, wantCleared: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := state.WritePendingImage(k, pending); err != nil {
				t.Fatalf("WritePendingImage: %v", err)
			}
			ui := termiotest.NewTestMock(t)
			clearAdoptedPendingImage(k, tc.info, tc.boot, tc.skipVM, &ui)
			_, err := state.ReadPendingImage(k)
			if tc.wantCleared {
				if !errors.Is(err, state.ErrPendingImageNotFound) {
					t.Errorf("ReadPendingImage = %v, want cleared", err)
				}
				return
			}
			if err != nil {
				t.Errorf("ReadPendingImage = %v, want preserved", err)
			}
		})
	}
}

func TestRegisterBackgroundBuildWithoutRegistrarFallsBack(t *testing.T) {
	if registerBackgroundBuild(options.RunOptions{}, nil, nil, image.BackgroundJob{}, nil) {
		t.Error("registerBackgroundBuild without a registrar returned true")
	}
	called := false
	opts := options.RunOptions{RegisterMaintenance: func(string, func(context.Context, termio.Reporter) error) {
		called = true
	}}
	if registerBackgroundBuild(opts, nil, &msbtest.MockMsbClient{}, image.BackgroundJob{}, nil) {
		t.Error("registerBackgroundBuild without an image store returned true")
	}
	if called {
		t.Error("registerBackgroundBuild registered a task without a background service")
	}
}

func TestRegisterBackgroundBuildInvokesFailureCallback(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		ImageInspectFn: func(context.Context, string, ...client.ImageInspectOption) (client.ImageInspectResult, error) {
			return client.ImageInspectResult{}, errors.New("not present")
		},
	})
	var runner func(context.Context, termio.Reporter) error
	opts := options.RunOptions{
		RegisterMaintenance: func(name string, run func(context.Context, termio.Reporter) error) {
			if name != "image rebuild" {
				t.Errorf("registered task name = %q, want image rebuild", name)
			}
			runner = run
		},
	}
	callbackCalled := false
	var callbackReporter termio.Reporter
	ok := registerBackgroundBuild(
		opts,
		docker.Get(),
		&msbtest.MockMsbClient{},
		image.BackgroundJob{Key: state.Key{Slug: "widget-abc", Agent: "opencode2"}},
		func(_ context.Context, reporter termio.Reporter) {
			callbackCalled = true
			callbackReporter = reporter
		},
	)
	if !ok || runner == nil {
		t.Fatalf("registerBackgroundBuild = (%v, runner present %v), want registered runner", ok, runner != nil)
	}
	taskReporter := &termiotest.Mock{}
	if err := runner(context.Background(), taskReporter); err == nil {
		t.Fatal("background runner succeeded, want build failure")
	}
	if !callbackCalled {
		t.Error("onBuildFailure was not invoked when outcome.Built was false")
	}
	if callbackReporter != taskReporter {
		t.Error("onBuildFailure did not receive the task's reporter")
	}
}
