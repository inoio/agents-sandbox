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

	got, remember, err := resolveImageDisposition(dispositionRequest(staleDispositionPlan(), options.RunOptions{}, &ui))
	if err != nil {
		t.Fatalf("resolveImageDisposition: %v", err)
	}
	if got != imageDispositionNow || remember {
		t.Errorf("resolveImageDisposition = (%v, %v), want (now, false)", got, remember)
	}
}

func TestResolveImageDispositionIneligibleAlwaysNow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cases := []struct {
		name     string
		plan     image.ImagePlan
		opts     options.RunOptions
		eligible bool
		forceNow bool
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
			name:     "forced now disposition",
			plan:     staleDispositionPlan(),
			opts:     options.RunOptions{ImageRebuild: "background"},
			eligible: true,
			forceNow: true,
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
			req.ForceNow = tc.forceNow
			got, remember, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got != imageDispositionNow || remember {
				t.Errorf("resolveImageDisposition = (%v, %v), want (now, false)", got, remember)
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
		got, remember, err := resolveImageDisposition(dispositionRequest(
			staleDispositionPlan(),
			options.RunOptions{ImageRebuild: "now"},
			&ui,
		))
		if err != nil || got != imageDispositionNow || remember {
			t.Errorf("resolveImageDisposition = (%v, %v, %v), want (now, false, nil)", got, remember, err)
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
		got, remember, err := resolveImageDisposition(dispositionRequest(
			staleDispositionPlan(),
			options.RunOptions{ImageRebuild: "background"},
			&ui,
		))
		if err != nil || got != imageDispositionBackground || remember {
			t.Errorf("resolveImageDisposition = (%v, %v, %v), want (background, false, nil)", got, remember, err)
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
			got, remember, err := resolveImageDisposition(
				dispositionRequest(staleDispositionPlan(), options.RunOptions{}, &ui),
			)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got != want {
				t.Errorf("disposition = %v, want %v", got, want)
			}
			wantRemember := want == imageDispositionNow || want == imageDispositionBackground
			if remember != wantRemember {
				t.Errorf("remember = %v, want %v", remember, wantRemember)
			}
			if !strings.Contains(prompt, "project Dockerfile changed") {
				t.Errorf("prompt = %q, want the build reason named", prompt)
			}
			if len(choices) != 3 {
				t.Errorf("choice count = %d, want 3", len(choices))
			}
			if len(ui.ConfirmCalls) != 0 {
				t.Errorf("confirm calls = %d, want 0 before the disposition is settled", len(ui.ConfirmCalls))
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

			req := dispositionRequest(staleDispositionPlan(), options.RunOptions{}, &ui)
			got, remember, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if !remember {
				t.Fatalf("remember = false, want true for answered choice %s", answer)
			}
			offerRememberImageRebuild(req.UI, req.Paths, req.Opts, req.Key, got)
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
			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none for a successful reconcile", ui.WarnCalls)
			}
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

func TestExplicitAgentVersionChanged(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	userKey := state.Key{Slug: "user-widget", Agent: "opencode2"}
	seedAgentState(t, userKey, "1.0.0", state.AgentSourceUser)
	plan := staleDispositionPlan()

	cases := []struct {
		name string
		key  state.Key
		pin  string
		want bool
	}{
		{name: "empty pin", key: key, pin: "", want: false},
		{name: "same version pin", key: key, pin: "1.0.0", want: false},
		{name: "different version pin", key: key, pin: "2.0.0", want: true},
		{name: "user-provided pin ignored", key: userKey, pin: "2.0.0", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := explicitAgentVersionChanged(imageDispositionRequest{
				Plan: plan,
				Opts: options.RunOptions{AgentVersion: tc.pin},
				Key:  tc.key,
			})
			if got != tc.want {
				t.Errorf("explicitAgentVersionChanged(%q) = %v, want %v", tc.pin, got, tc.want)
			}
		})
	}
}

func TestPromptImageDispositionEdgeCases(t *testing.T) {
	t.Run("empty reasons names the fallback", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		var prompt string
		ui.SelectFn = func(got string, _ []termio.Choice, _ string) (string, error) {
			prompt = got
			return "x", nil
		}
		got, answered, err := promptImageDisposition(&ui, nil)
		if err != nil || got != imageDispositionNow || !answered {
			t.Errorf("promptImageDisposition = (%v, %v, %v), want (now, true, nil)", got, answered, err)
		}
		if !strings.Contains(prompt, "runner image inputs changed") {
			t.Errorf("prompt = %q, want fallback reason", prompt)
		}
	})

	t.Run("select error propagates", func(t *testing.T) {
		selectErr := errors.New("no tty")
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", selectErr }
		got, answered, err := promptImageDisposition(&ui, []string{"changed"})
		if !errors.Is(err, selectErr) || got != imageDispositionNow || answered {
			t.Errorf("promptImageDisposition = (%v, %v, %v), want (now, false, %v)", got, answered, err, selectErr)
		}
	})

	t.Run("all choices map exactly", func(t *testing.T) {
		cases := map[string]struct {
			want     imageDisposition
			answered bool
		}{
			"1": {want: imageDispositionNow, answered: true},
			"2": {want: imageDispositionBackground, answered: true},
			"3": {want: imageDispositionKeep, answered: true},
			"z": {want: imageDispositionNow, answered: true},
		}
		for choice, want := range cases {
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return choice, nil }
			got, answered, err := promptImageDisposition(&ui, []string{"reason"})
			if err != nil || got != want.want || answered != want.answered {
				t.Errorf("choice %q = (%v, %v, %v), want (%v, %v, nil)",
					choice, got, answered, err, want.want, want.answered)
			}
		}
	})
}

func TestResolveImageDispositionPromptError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	selectErr := errors.New("prompt failed")
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", selectErr }

	got, remember, err := resolveImageDisposition(dispositionRequest(staleDispositionPlan(), options.RunOptions{}, &ui))
	if !errors.Is(err, selectErr) || got != imageDispositionNow || remember {
		t.Errorf("resolveImageDisposition = (%v, %v, %v), want (now, false, %v)", got, remember, err, selectErr)
	}
}

func TestOfferRememberImageRebuildBranches(t *testing.T) {
	t.Run("skip answer never prompts or writes", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.ConfirmResult = true
		offerRememberImageRebuild(
			&ui,
			configpaths.Get(),
			options.RunOptions{},
			state.Key{Slug: "widget-abc"},
			imageDispositionKeep,
		)
		if len(ui.ConfirmCalls) != 0 {
			t.Errorf("ConfirmCalls = %v, want none for keep", ui.ConfirmCalls)
		}
	})

	t.Run("confirm error does not write", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.ConfirmResult = true
		ui.ConfirmErr = errors.New("confirm failed")
		offerRememberImageRebuild(
			&ui,
			paths,
			options.RunOptions{},
			state.Key{Slug: "widget-abc"},
			imageDispositionNow,
		)
		if len(ui.WarnCalls) != 0 || len(ui.InfoCalls) != 0 {
			t.Errorf("calls = (warn %v, info %v), want none after confirm error", ui.WarnCalls, ui.InfoCalls)
		}
		if _, ok := viperconfig.SettingValue(paths, "widget-abc", viperconfig.KeyImageRebuild); ok {
			t.Error("confirm error wrote the setting")
		}
	})

	t.Run("declined confirm does not write", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.ConfirmResult = false
		offerRememberImageRebuild(&ui, paths, options.RunOptions{}, state.Key{Slug: "widget-abc"}, imageDispositionNow)
		if _, ok := viperconfig.SettingValue(paths, "widget-abc", viperconfig.KeyImageRebuild); ok {
			t.Error("declined confirm wrote the setting")
		}
	})

	t.Run("save error warns and suppresses saved info", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		if err := os.MkdirAll(paths.ProjectConfigDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(paths.ProjectConfigDir(), "config.yaml"),
			[]byte("image:\n  rebuild: ask\n"),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.ConfirmResult = true
		offerRememberImageRebuild(
			&ui,
			paths,
			options.RunOptions{},
			state.Key{Slug: "widget-abc"},
			imageDispositionBackground,
		)
		if len(ui.WarnCalls) == 0 || !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not save") {
			t.Errorf("WarnCalls = %v, want save failure warning", ui.WarnCalls)
		}
		if len(ui.InfoCalls) != 0 {
			t.Errorf("InfoCalls = %v, want no saved line on failure", ui.InfoCalls)
		}
	})

	t.Run("success logs saved location", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		paths := configpaths.Get()
		if err := os.MkdirAll(paths.UserSlugConfigDir("widget-abc"), 0o755); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.ConfirmResult = true
		offerRememberImageRebuild(&ui, paths, options.RunOptions{}, state.Key{Slug: "widget-abc"}, imageDispositionNow)
		joined := strings.Join(ui.InfoCalls, "\n")
		if !strings.Contains(
			joined,
			"saved "+viperconfig.KeyImageRebuild+": now in "+paths.UserSlugConfigDir("widget-abc"),
		) {
			t.Errorf("InfoCalls = %v, want saved location", ui.InfoCalls)
		}
	})

	t.Run("invalid remember answer is rejected", func(t *testing.T) {
		_, err := rememberImageRebuildAnswer(
			configpaths.Get(),
			options.RunOptions{},
			state.Key{Slug: "widget-abc"},
			"keep",
		)
		if err == nil || !strings.Contains(err.Error(), "invalid "+viperconfig.KeyImageRebuild) {
			t.Errorf("rememberImageRebuildAnswer error = %v, want invalid answer error", err)
		}
	})
}

func TestRegisterBackgroundBuildRequiresImageStore(t *testing.T) {
	dockertest.WithNoopDockerMock(t)
	called := false
	opts := options.RunOptions{
		RegisterMaintenance: func(string, func(context.Context, termio.Reporter) error) {
			called = true
		},
	}
	if registerBackgroundBuild(opts, docker.Get(), nil, image.BackgroundJob{}, nil) {
		t.Error("registerBackgroundBuild without image store returned true")
	}
	if called {
		t.Error("registerBackgroundBuild registered a task without an image store")
	}
}

func TestPendingImageMatchesRunTable(t *testing.T) {
	digest := "sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	contentID := strings.TrimPrefix(digest, "sha256:")[:16]
	contentRef := "slug:agent." + contentID
	cases := []struct {
		name    string
		pending state.PendingImage
		info    image.ImageInfo
		want    bool
	}{
		{
			name:    "matching nonempty digests",
			pending: state.PendingImage{Digest: digest},
			info:    image.ImageInfo{Digest: digest},
			want:    true,
		},
		{
			name:    "different digests",
			pending: state.PendingImage{Digest: digest},
			info:    image.ImageInfo{Digest: "sha256:other"},
			want:    false,
		},
		{
			name:    "empty pending digest falls through to refs",
			pending: state.PendingImage{Digest: "", Ref: "slug:agent.old"},
			info:    image.ImageInfo{Digest: digest, Ref: "slug:agent.old"},
			want:    true,
		},
		{
			name:    "empty info digest falls through to refs",
			pending: state.PendingImage{Digest: digest, Ref: "slug:agent.old"},
			info:    image.ImageInfo{Digest: "", Ref: "slug:agent.old"},
			want:    true,
		},
		{
			name:    "empty pending ref does not match",
			pending: state.PendingImage{Ref: ""},
			info:    image.ImageInfo{Ref: "slug:agent.old"},
			want:    false,
		},
		{
			name:    "empty info ref does not match",
			pending: state.PendingImage{Ref: "slug:agent.old"},
			info:    image.ImageInfo{Ref: ""},
			want:    false,
		},
		{
			name:    "exact ref match",
			pending: state.PendingImage{Ref: "slug:agent.old"},
			info:    image.ImageInfo{Ref: "slug:agent.old"},
			want:    true,
		},
		{
			name:    "content id match",
			pending: state.PendingImage{Ref: contentRef},
			info:    image.ImageInfo{Digest: digest, Ref: "slug:agent.different"},
			want:    true,
		},
		{
			name:    "different refs and no content id match",
			pending: state.PendingImage{Ref: "slug:agent.old"},
			info:    image.ImageInfo{Digest: digest, Ref: "slug:agent.new"},
			want:    false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pendingImageMatchesRun(tc.pending, tc.info); got != tc.want {
				t.Errorf("pendingImageMatchesRun(%+v, %+v) = %v, want %v", tc.pending, tc.info, got, tc.want)
			}
		})
	}
}

func TestReconcileSupersededPendingImageErrorPaths(t *testing.T) {
	t.Run("empty desired source leaves marker untouched", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		pending := state.PendingImage{
			Status:          state.PendingImageStatusBuilt,
			SourceSignature: "old",
			CreatedAt:       time.Now(),
		}
		if err := state.WritePendingImage(key, pending); err != nil {
			t.Fatal(err)
		}
		reconcileSupersededPendingImage(key, "", false, &termiotest.Mock{})
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("marker cleared with empty desired source: %v", err)
		}
	})

	t.Run("missing marker is silent", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		ui := termiotest.NewTestMock(t)
		reconcileSupersededPendingImage(key, "new", false, &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none for missing marker", ui.WarnCalls)
		}
	})

	t.Run("built upgrade marker with changed source clears", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilt, Trigger: backgroundTriggerUpgrade,
			SourceSignature: "old", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		reconcileSupersededPendingImage(key, "new", false, &termiotest.Mock{})
		if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want cleared built upgrade marker", err)
		}
	})

	t.Run("empty source signature leaves marker untouched", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{Status: state.PendingImageStatusBuilt}); err != nil {
			t.Fatal(err)
		}
		reconcileSupersededPendingImage(key, "new", false, &termiotest.Mock{})
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("marker cleared with empty source signature: %v", err)
		}
	})

	t.Run("building stale trigger marker clears", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, Trigger: "stale", SourceSignature: "old", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		reconcileSupersededPendingImage(key, "new", false, &termiotest.Mock{})
		if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want cleared", err)
		}
	})

	t.Run("corrupt marker warns and continues", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := os.MkdirAll(state.PendingImagePath(key), 0o700); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		reconcileSupersededPendingImage(key, "new", false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not read pending image marker") {
			t.Errorf("WarnCalls = %v, want read warning", ui.WarnCalls)
		}
	})

	t.Run("clear failure warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilt, SourceSignature: "old", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		removeErr := errors.New("clear boom")
		restore := state.OverridePendingImageRemoveForTest(func(string) error { return removeErr })
		defer restore()
		ui := termiotest.NewTestMock(t)
		reconcileSupersededPendingImage(key, "new", false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not clear stale pending image marker") {
			t.Errorf("WarnCalls = %v, want clear warning", ui.WarnCalls)
		}
	})
}

func TestClearAdoptedPendingImageErrorPaths(t *testing.T) {
	key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	info := image.ImageInfo{Digest: "sha256:target", Ref: "slug:agent.target"}

	t.Run("missing marker is silent", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		clearAdoptedPendingImage(key, info, vm.VMBootCreated, false, &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none for missing marker", ui.WarnCalls)
		}
	})

	t.Run("corrupt marker warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := os.MkdirAll(state.PendingImagePath(key), 0o700); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		clearAdoptedPendingImage(key, info, vm.VMBootCreated, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not read pending image marker") {
			t.Errorf("WarnCalls = %v, want read warning", ui.WarnCalls)
		}
	})

	t.Run("successful clear warns nothing", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusLoaded, Digest: info.Digest, Ref: info.Ref, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		clearAdoptedPendingImage(key, info, vm.VMBootCreated, false, &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none on successful clear", ui.WarnCalls)
		}
	})

	t.Run("clear failure warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusLoaded, Digest: info.Digest, Ref: info.Ref, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		removeErr := errors.New("clear boom")
		restore := state.OverridePendingImageRemoveForTest(func(string) error { return removeErr })
		defer restore()
		ui := termiotest.NewTestMock(t)
		clearAdoptedPendingImage(key, info, vm.VMBootCreated, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not clear pending image marker") {
			t.Errorf("WarnCalls = %v, want clear warning", ui.WarnCalls)
		}
	})
}

func TestReleaseAbortedBackgroundUpgradeBranches(t *testing.T) {
	key := state.Key{Slug: "widget-abc", Agent: "opencode2"}

	t.Run("missing marker still releases offered claim", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		seedAgentState(t, key, "1.0.0", state.AgentSourceTool)
		if err := state.WithHomeState(key, func(hs *state.HomeState, _ bool) (bool, error) {
			hs.OfferedVersions = []string{"2.0.0"}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		releaseAbortedBackgroundUpgrade(key, "2.0.0", &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none for missing marker", ui.WarnCalls)
		}
		hs, err := state.ReadState(key)
		if err != nil {
			t.Fatal(err)
		}
		if hs.Offered("2.0.0") {
			t.Errorf("OfferedVersions = %v, want 2.0.0 released", hs.OfferedVersions)
		}
	})

	t.Run("unrelated marker stays", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		pending := state.PendingImage{
			Status: state.PendingImageStatusBuilding, Trigger: backgroundTriggerStale,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}
		if err := state.WritePendingImage(key, pending); err != nil {
			t.Fatal(err)
		}
		releaseAbortedBackgroundUpgrade(key, "2.0.0", &termiotest.Mock{})
		got, err := state.ReadPendingImage(key)
		if err != nil || !pendingImagesEqualForPrepare(got, pending) {
			t.Errorf("ReadPendingImage = (%+v, %v), want preserved %+v", got, err, pending)
		}
	})

	t.Run("matching marker clears", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, Trigger: backgroundTriggerUpgrade,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		releaseAbortedBackgroundUpgrade(key, "2.0.0", &termiotest.Mock{})
		if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want cleared", err)
		}
	})

	t.Run("corrupt marker warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := os.MkdirAll(state.PendingImagePath(key), 0o700); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		releaseAbortedBackgroundUpgrade(key, "2.0.0", &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not read pending image marker") {
			t.Errorf("WarnCalls = %v, want read warning", ui.WarnCalls)
		}
	})

	t.Run("clear failure warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, Trigger: backgroundTriggerUpgrade,
			AgentVersion: "2.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		removeErr := errors.New("clear boom")
		restore := state.OverridePendingImageRemoveForTest(func(string) error { return removeErr })
		defer restore()
		ui := termiotest.NewTestMock(t)
		releaseAbortedBackgroundUpgrade(key, "2.0.0", &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not clear pending image marker") {
			t.Errorf("WarnCalls = %v, want clear warning", ui.WarnCalls)
		}
	})
}

func pendingImagesEqualForPrepare(a, b state.PendingImage) bool {
	return a.Status == b.Status && a.SourceSignature == b.SourceSignature &&
		a.Trigger == b.Trigger && a.AgentVersion == b.AgentVersion &&
		a.Digest == b.Digest && a.Ref == b.Ref && a.CreatedAt.Equal(b.CreatedAt)
}

func TestImageDispositionString(t *testing.T) {
	cases := map[imageDisposition]string{
		imageDispositionNow:        "now",
		imageDispositionBackground: "background",
		imageDispositionKeep:       "keep",
		imageDisposition(99):       "now",
	}
	for disposition, want := range cases {
		if got := disposition.String(); got != want {
			t.Errorf("imageDisposition(%d).String() = %q, want %q", disposition, got, want)
		}
	}
}
