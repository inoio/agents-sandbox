package prepare

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
			DockerTag:            "img:tag",
			Digest:               "sha256:old",
			AgentVersion:         "1.0.0",
			GuestHelperSupported: true,
		},
		HasCurrent: true,
	}
}

func currentDispositionPlan() image.ImagePlan {
	plan := staleDispositionPlan()
	plan.NeedsBuild = false
	plan.Reasons = nil
	return plan
}

func dispositionRequest(plan image.ImagePlan, opts options.RunOptions, ui termio.UI) imageDispositionRequest {
	return imageDispositionRequest{
		Plan:      plan,
		Upgrade:   nil,
		AgentName: "opencode2",
		Opts:      opts,
		Key:       state.Key{Slug: "widget-abc", Agent: "opencode2"},
		UI:        ui,
		Eligible:  true,
	}
}

func TestResolveImageDispositionNonInteractiveAskAlwaysNow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("a non-interactive ask must not prompt")
		return "", nil
	}

	got, err := resolveImageDisposition(dispositionRequest(
		staleDispositionPlan(), options.RunOptions{ImageRebuild: "ask"}, &ui,
	))
	if err != nil {
		t.Fatalf("resolveImageDisposition: %v", err)
	}
	if got.disposition != imageDispositionNow || got.remember {
		t.Errorf("resolveImageDisposition = %+v, want now with no remember", got)
	}
}

func TestResolveImageDispositionUnsetDefaultsToNowWithoutPromptOrInfo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("the unset default now must not prompt")
		return "", nil
	}
	got, err := resolveImageDisposition(dispositionRequest(
		staleDispositionPlan(), options.RunOptions{}, &ui,
	))
	if err != nil || got.disposition != imageDispositionNow || got.remember {
		t.Errorf("resolveImageDisposition = (%+v, %v), want now without remember", got, err)
	}
	if len(ui.InfoCalls) != 0 {
		t.Errorf("InfoCalls = %v, want no configured-answer line for an unset default", ui.InfoCalls)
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
			opts:     options.RunOptions{ImageRebuild: "background"},
			eligible: true,
		},
		{
			name:     "background ineligible",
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
			if got.disposition != imageDispositionNow || got.remember {
				t.Errorf("resolveImageDisposition = %+v, want now without remember", got)
			}
		})
	}
}

func TestResolveImageDispositionForcesRebuildForPreHelperImage(t *testing.T) {
	preHelperPlan := func() image.ImagePlan {
		plan := staleDispositionPlan()
		plan.Current.GuestHelperSupported = false
		return plan
	}

	t.Run("background policy rebuilds now", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("pre-helper rebuild must not prompt")
			return "", nil
		}
		got, err := resolveImageDisposition(dispositionRequest(
			preHelperPlan(), options.RunOptions{ImageRebuild: "background"}, &ui,
		))
		if err != nil {
			t.Fatalf("resolveImageDisposition: %v", err)
		}
		if got.disposition != imageDispositionNow || got.prompted || got.remember {
			t.Errorf("decision = %+v, want now without prompt or remember", got)
		}
	})

	t.Run("ask rebuilds now without offering skip", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("a plan that cannot be kept must not prompt")
			return "", nil
		}
		got, err := resolveImageDisposition(dispositionRequest(
			preHelperPlan(), options.RunOptions{ImageRebuild: "ask"}, &ui,
		))
		if err != nil {
			t.Fatalf("resolveImageDisposition: %v", err)
		}
		if got.disposition != imageDispositionNow || got.prompted {
			t.Errorf("decision = %+v, want now without prompt", got)
		}
	})

	t.Run("upgrade prompt offers only rebuild now", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		var choices []termio.Choice
		ui.SelectFn = func(_ string, gotChoices []termio.Choice, _ string) (string, error) {
			choices = gotChoices
			return "1", nil
		}
		req := dispositionRequest(preHelperPlan(), options.RunOptions{ImageRebuild: "ask"}, &ui)
		req.Upgrade = &agentUpgrade{current: "1.0.0", target: "2.0.0"}
		got, err := resolveImageDisposition(req)
		if err != nil {
			t.Fatalf("resolveImageDisposition: %v", err)
		}
		if got.disposition != imageDispositionNow || !got.useUpgrade || !got.prompted {
			t.Errorf("decision = %+v, want now using the upgrade", got)
		}
		if len(choices) != 2 {
			t.Fatalf("choices = %+v, want two rebuild-now choices", choices)
		}
		for _, choice := range choices {
			if strings.Contains(strings.ToLower(choice.Label), "background") ||
				strings.Contains(strings.ToLower(choice.Label), "skip") {
				t.Errorf("choice %q offers deferral for a pre-helper image", choice.Label)
			}
		}
	})
}

func TestRejectGuestHelperlessNoRebuild(t *testing.T) {
	preHelper := currentDispositionPlan()
	preHelper.Current.GuestHelperSupported = false
	helperImage := currentDispositionPlan()
	absent := image.ImagePlan{}

	for _, tc := range []struct {
		name    string
		plan    image.ImagePlan
		opts    options.RunOptions
		wantErr bool
	}{
		{
			name:    "no-rebuild rejects pre-helper current image",
			plan:    preHelper,
			opts:    options.RunOptions{NoRebuild: true},
			wantErr: true,
		},
		{
			name: "supported image passes",
			plan: helperImage,
			opts: options.RunOptions{NoRebuild: true},
		},
		{
			name: "without no-rebuild the rebuild disposition handles it",
			plan: preHelper,
			opts: options.RunOptions{},
		},
		{
			name: "absent image will be built",
			plan: absent,
			opts: options.RunOptions{NoRebuild: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := rejectGuestHelperlessNoRebuild(tc.plan, tc.opts)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "--no-rebuild") ||
					!strings.Contains(err.Error(), "guest helper") {
					t.Fatalf("rejectGuestHelperlessNoRebuild = %v, want rebuild guidance", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("rejectGuestHelperlessNoRebuild = %v, want nil", err)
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
		if err != nil || got.disposition != imageDispositionNow || got.remember {
			t.Errorf("resolveImageDisposition = (%+v, %v), want now without remember", got, err)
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
		if err != nil || got.disposition != imageDispositionBackground || got.remember {
			t.Errorf("resolveImageDisposition = (%+v, %v), want background without remember", got, err)
		}
	})

	t.Run("unknown policy falls back to now without prompting", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
			t.Fatal("an unknown image.rebuild value must not prompt")
			return "", nil
		}
		got, err := resolveImageDisposition(dispositionRequest(
			staleDispositionPlan(),
			options.RunOptions{ImageRebuild: "unexpected"},
			&ui,
		))
		if err != nil || got.disposition != imageDispositionNow || got.remember {
			t.Errorf("resolveImageDisposition = (%+v, %v), want now without remember", got, err)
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
			got, err := resolveImageDisposition(
				dispositionRequest(staleDispositionPlan(), options.RunOptions{ImageRebuild: "ask"}, &ui),
			)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got.disposition != want {
				t.Errorf("disposition = %v, want %v", got.disposition, want)
			}
			wantRemember := want == imageDispositionNow || want == imageDispositionBackground
			if got.remember != wantRemember {
				t.Errorf("remember = %v, want %v", got.remember, wantRemember)
			}
			if !got.prompted {
				t.Error("prompted = false, want true")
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
			t.Setenv("AGENTS_SANDBOX_IMAGE_REBUILD", "")
			paths := configpaths.Get()
			if err := os.MkdirAll(paths.UserSlugConfigDir("widget-abc"), 0o755); err != nil {
				t.Fatal(err)
			}
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.ConfirmResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return answer, nil }

			req := dispositionRequest(staleDispositionPlan(), options.RunOptions{ImageRebuild: "ask"}, &ui)
			got, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if !got.remember {
				t.Fatalf("remember = false, want true for answered choice %s", answer)
			}
			offerRememberImageRebuild(req.UI, paths, req.Opts, req.Key, got.disposition)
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

func TestReportConfiguredImageRebuild(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cases := []struct {
		name        string
		opts        options.RunOptions
		plan        image.ImagePlan
		disposition imageDisposition
		want        string
	}{
		{
			name:        "configured now reports now",
			opts:        options.RunOptions{ImageRebuild: "now"},
			plan:        staleDispositionPlan(),
			disposition: imageDispositionNow,
			want:        viperconfig.KeyImageRebuild + ": now",
		},
		{
			name:        "configured background fallback reports final now",
			opts:        options.RunOptions{ImageRebuild: "background"},
			plan:        staleDispositionPlan(),
			disposition: imageDispositionNow,
			want:        viperconfig.KeyImageRebuild + ": now",
		},
		{
			name:        "configured background reports background",
			opts:        options.RunOptions{ImageRebuild: "background"},
			plan:        staleDispositionPlan(),
			disposition: imageDispositionBackground,
			want:        viperconfig.KeyImageRebuild + ": background",
		},
		{
			name:        "configured now with kept disposition reports nothing",
			opts:        options.RunOptions{ImageRebuild: "now"},
			plan:        staleDispositionPlan(),
			disposition: imageDispositionKeep,
			want:        "",
		},
		{
			name:        "configured background with kept disposition reports nothing",
			opts:        options.RunOptions{ImageRebuild: "background"},
			plan:        staleDispositionPlan(),
			disposition: imageDispositionKeep,
			want:        "",
		},
		{
			name:        "unset default reports nothing",
			opts:        options.RunOptions{},
			plan:        staleDispositionPlan(),
			disposition: imageDispositionNow,
			want:        "",
		},
		{
			name:        "ask reports nothing",
			opts:        options.RunOptions{ImageRebuild: "ask"},
			plan:        staleDispositionPlan(),
			disposition: imageDispositionNow,
			want:        "",
		},
		{
			name:        "fresh plan reports nothing",
			opts:        options.RunOptions{ImageRebuild: "background"},
			plan:        image.ImagePlan{HasCurrent: true, NeedsBuild: false},
			disposition: imageDispositionNow,
			want:        "",
		},
		{
			name:        "plan without current image reports nothing even for background",
			opts:        options.RunOptions{ImageRebuild: "background"},
			plan:        image.ImagePlan{HasCurrent: false, NeedsBuild: true},
			disposition: imageDispositionBackground,
			want:        "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			reportConfiguredImageRebuild(&ui, tc.opts, tc.plan, tc.disposition)
			if tc.want == "" {
				if len(ui.InfoCalls) != 0 {
					t.Errorf("InfoCalls = %v, want none", ui.InfoCalls)
				}
				return
			}
			if len(ui.InfoCalls) != 1 || !strings.Contains(ui.InfoCalls[0], tc.want) {
				t.Errorf("InfoCalls = %v, want one line containing %q", ui.InfoCalls, tc.want)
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
	if _, err := promptImageRebuild(&ui, rebuildPromptOptions{
		reasons:         reasons,
		agentName:       "opencode2",
		allowBackground: true,
		allowSkip:       true,
	}); err != nil {
		t.Fatalf("promptImageRebuild: %v", err)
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
	t.Setenv("AGENTS_SANDBOX_IMAGE_REBUILD", "")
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
		current     image.ImageInfo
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
			name: "superseded marker matching published image stays",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusBuilt,
				SourceSignature: "old-source",
				Digest:          "sha256:published",
				Ref:             "content:ref",
				CreatedAt:       time.Now(),
			},
			current:     image.ImageInfo{Digest: "sha256:published", Ref: "content:ref"},
			wantCleared: false,
		},
		{
			name: "building upgrade marker with changed source clears",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusBuilding,
				SourceSignature: "old-source",
				AgentVersion:    "9.9.9",
				CreatedAt:       time.Now(),
			},
			wantCleared: true,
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
			reconcileSupersededPendingImage(k, "new-source", tc.current, tc.skipVM, &ui)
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

func TestRegisterBackgroundBuildRunsMaterializer(t *testing.T) {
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
	ok := registerBackgroundBuild(
		opts,
		docker.Get(),
		&msbtest.MockMsbClient{},
		image.BackgroundJob{Key: state.Key{Slug: "widget-abc", Agent: "opencode2"}},
		func() {},
	)
	if !ok || runner == nil {
		t.Fatalf("registerBackgroundBuild = (%v, runner present %v), want registered runner", ok, runner != nil)
	}
	if err := runner(context.Background(), &termiotest.Mock{}); err == nil {
		t.Fatal("background runner succeeded, want build failure")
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

func TestPromptImageRebuildEdgeCases(t *testing.T) {
	t.Run("empty reasons names the fallback", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		ui.IsInteractiveResult = true
		var prompt string
		ui.SelectFn = func(got string, _ []termio.Choice, _ string) (string, error) {
			prompt = got
			return "x", nil
		}
		got, err := promptImageRebuild(&ui, rebuildPromptOptions{
			agentName:       "opencode2",
			allowBackground: true,
			allowSkip:       true,
		})
		if err != nil || got.disposition != imageDispositionNow {
			t.Errorf("promptImageRebuild = (%+v, %v), want now", got, err)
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
		got, err := promptImageRebuild(&ui, rebuildPromptOptions{
			reasons:         []string{"changed"},
			agentName:       "opencode2",
			allowBackground: true,
			allowSkip:       true,
		})
		if !errors.Is(err, selectErr) || got != (rebuildPromptAnswer{}) {
			t.Errorf("promptImageRebuild = (%+v, %v), want zero answer and %v", got, err, selectErr)
		}
	})
}

func TestResolveImageDispositionPromptError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	selectErr := errors.New("prompt failed")
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", selectErr }

	got, err := resolveImageDisposition(dispositionRequest(
		staleDispositionPlan(), options.RunOptions{ImageRebuild: "ask"}, &ui,
	))
	if !errors.Is(err, selectErr) || got != (imageDispositionDecision{}) {
		t.Errorf("resolveImageDisposition = (%+v, %v), want zero decision and %v", got, err, selectErr)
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
		t.Setenv("AGENTS_SANDBOX_IMAGE_REBUILD", "")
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
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Digest: digest},
			info:    image.ImageInfo{Digest: digest},
			want:    true,
		},
		{
			name:    "loaded status matches digest",
			pending: state.PendingImage{Status: state.PendingImageStatusLoaded, Digest: digest},
			info:    image.ImageInfo{Digest: digest},
			want:    true,
		},
		{
			name:    "building status is not adoption evidence",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilding, Digest: digest},
			info:    image.ImageInfo{Digest: digest},
			want:    false,
		},
		{
			name:    "empty status is not adoption evidence",
			pending: state.PendingImage{Digest: digest},
			info:    image.ImageInfo{Digest: digest},
			want:    false,
		},
		{
			name:    "different digests",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Digest: digest},
			info:    image.ImageInfo{Digest: "sha256:other"},
			want:    false,
		},
		{
			name:    "empty pending digest falls through to refs",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Digest: "", Ref: "slug:agent.old"},
			info:    image.ImageInfo{Digest: digest, Ref: "slug:agent.old"},
			want:    true,
		},
		{
			name:    "empty info digest falls through to refs",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Digest: digest, Ref: "slug:agent.old"},
			info:    image.ImageInfo{Digest: "", Ref: "slug:agent.old"},
			want:    true,
		},
		{
			name:    "empty pending ref does not match",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Ref: ""},
			info:    image.ImageInfo{Ref: "slug:agent.old"},
			want:    false,
		},
		{
			name:    "empty info ref does not match",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Ref: "slug:agent.old"},
			info:    image.ImageInfo{Ref: ""},
			want:    false,
		},
		{
			name:    "exact ref match",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Ref: "slug:agent.old"},
			info:    image.ImageInfo{Ref: "slug:agent.old"},
			want:    true,
		},
		{
			name:    "content id match",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Ref: contentRef},
			info:    image.ImageInfo{Digest: digest, Ref: "slug:agent.different"},
			want:    true,
		},
		{
			name:    "different refs and no content id match",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Ref: "slug:agent.old"},
			info:    image.ImageInfo{Digest: digest, Ref: "slug:agent.new"},
			want:    false,
		},
		{
			name:    "content ref with empty info ref does not match",
			pending: state.PendingImage{Status: state.PendingImageStatusBuilt, Ref: contentRef},
			info:    image.ImageInfo{Digest: digest, Ref: ""},
			want:    false,
		},
		{
			name: "nonempty digest blocks signature fallback",
			pending: state.PendingImage{
				Status: state.PendingImageStatusBuilt, Digest: "sha256:different",
				SourceSignature: "sig",
			},
			info: image.ImageInfo{Digest: "sha256:other", DockerfileID: "sig"},
			want: false,
		},
		{
			name: "nonempty digest and ref block signature fallback",
			pending: state.PendingImage{
				Status: state.PendingImageStatusBuilt, Digest: "sha256:dddddddddddddddddddddddddddddddd",
				Ref: "slug:agent.aaaaaaaaaaaaaaaa", SourceSignature: "sig",
			},
			info: image.ImageInfo{
				Digest: "sha256:ffffffffffffffffffffffffffffffff",
				Ref:    "slug:agent.bbbbbbbbbbbbbbbb", DockerfileID: "sig",
			},
			want: false,
		},
		{
			name: "nonempty ref blocks signature fallback",
			pending: state.PendingImage{
				Status: state.PendingImageStatusBuilt, Ref: "slug:agent.aaaaaaaaaaaaaaaa",
				SourceSignature: "sig",
			},
			info: image.ImageInfo{
				Digest: "sha256:ffffffffffffffffffffffffffffffff",
				Ref:    "slug:agent.bbbbbbbbbbbbbbbb", DockerfileID: "sig",
			},
			want: false,
		},
		{
			name: "empty digest and ref match source signature",
			pending: state.PendingImage{
				Status: state.PendingImageStatusBuilt, SourceSignature: "sig",
			},
			info: image.ImageInfo{DockerfileID: "sig"},
			want: true,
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

func TestPendingImageMatchesMissingCorruptAndValid(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	ui := termiotest.NewTestMock(t)
	acceptAll := func(state.PendingImage) bool { return true }
	if pendingImageMatches(k, acceptAll, &ui) {
		t.Error("pendingImageMatches(missing) = true, want false")
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none for a missing marker", ui.WarnCalls)
	}
	if err := os.MkdirAll(state.KeyDir(k), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.PendingImagePath(k), []byte("schema: 1\nstatus: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pendingImageMatches(k, acceptAll, &ui) {
		t.Error("pendingImageMatches(corrupt) = true, want false")
	}
	if len(ui.WarnCalls) != 1 {
		t.Errorf("WarnCalls = %v, want one read warning for a corrupt marker", ui.WarnCalls)
	}
	if err := os.Remove(state.PendingImagePath(k)); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePendingImage(k, state.PendingImage{Status: state.PendingImageStatusBuilt}); err != nil {
		t.Fatal(err)
	}
	if !pendingImageMatches(k, acceptAll, &ui) {
		t.Error("pendingImageMatches(valid) = false, want the predicate's result")
	}
}

func TestClearPendingImageWhenJobIdleMismatchedMarkerSkipsLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	if err := state.WritePendingImage(k, state.PendingImage{
		Status: state.PendingImageStatusBuilt, SourceSignature: "new", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	originalAcquire := tryAcquirePendingImageJobLock
	calls := 0
	tryAcquirePendingImageJobLock = func(k state.Key) (func(), bool, error) {
		calls++
		return originalAcquire(k)
	}
	t.Cleanup(func() { tryAcquirePendingImageJobLock = originalAcquire })
	ui := termiotest.NewTestMock(t)
	clearPendingImageWhenJobIdle(k, func(state.PendingImage) bool { return false }, "clear failed", &ui)
	if calls != 0 {
		t.Errorf("job lock acquire calls = %d, want 0 for a mismatched marker", calls)
	}
	if _, err := state.ReadPendingImage(k); err != nil {
		t.Errorf("ReadPendingImage = %v, want mismatched marker preserved", err)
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
		reconcileSupersededPendingImage(key, "", image.ImageInfo{}, false, &termiotest.Mock{})
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("marker cleared with empty desired source: %v", err)
		}
	})

	t.Run("missing marker is silent", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		ui := termiotest.NewTestMock(t)
		reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none for missing marker", ui.WarnCalls)
		}
	})

	t.Run("built marker with changed source clears", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status:          state.PendingImageStatusBuilt,
			SourceSignature: "old", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &termiotest.Mock{})
		if _, err := state.ReadPendingImage(key); !errors.Is(err, state.ErrPendingImageNotFound) {
			t.Errorf("ReadPendingImage = %v, want cleared built marker", err)
		}
	})

	t.Run("empty source signature leaves marker untouched", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{Status: state.PendingImageStatusBuilt}); err != nil {
			t.Fatal(err)
		}
		reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &termiotest.Mock{})
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("marker cleared with empty source signature: %v", err)
		}
	})

	t.Run("building marker with changed source clears", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, SourceSignature: "old", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &termiotest.Mock{})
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
		reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &ui)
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
		reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not clear stale pending image marker") {
			t.Errorf("WarnCalls = %v, want clear warning", ui.WarnCalls)
		}
	})
}

func TestReconcileSupersededPendingImagePreservesLiveJob(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pending state.PendingImage
	}{
		{
			name: "live building marker",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusBuilding,
				SourceSignature: "old", CreatedAt: time.Now(),
			},
		},
		{
			name: "live built marker",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusBuilt,
				SourceSignature: "old", CreatedAt: time.Now(),
			},
		},
		{
			name: "live loaded marker",
			pending: state.PendingImage{
				Status:          state.PendingImageStatusLoaded,
				SourceSignature: "old", CreatedAt: time.Now(),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
			if err := state.WritePendingImage(key, tc.pending); err != nil {
				t.Fatalf("WritePendingImage: %v", err)
			}
			release, acquired, err := state.TryAcquirePendingImageJobLock(key)
			if err != nil || !acquired {
				t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
			}
			defer release()
			ui := termiotest.NewTestMock(t)
			reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &ui)
			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
			}
			if _, err := state.ReadPendingImage(key); err != nil {
				t.Errorf("ReadPendingImage = %v, want live job marker preserved", err)
			}
		})
	}
}

func TestReconcileSupersededPendingImageRecheckPreservesReplacedMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	if err := state.WritePendingImage(key, state.PendingImage{
		Status: state.PendingImageStatusBuilt, SourceSignature: "old", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	replacement := state.PendingImage{
		Status: state.PendingImageStatusBuilt, SourceSignature: "new", CreatedAt: time.Now(),
	}
	originalAcquire := tryAcquirePendingImageJobLock
	var replaceErr error
	tryAcquirePendingImageJobLock = func(k state.Key) (func(), bool, error) {
		release, acquired, err := originalAcquire(k)
		if err == nil && acquired {
			replaceErr = state.WritePendingImage(k, replacement)
		}
		return release, acquired, err
	}
	t.Cleanup(func() { tryAcquirePendingImageJobLock = originalAcquire })

	ui := termiotest.NewTestMock(t)
	reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &ui)
	if replaceErr != nil {
		t.Fatalf("replace marker under lock: %v", replaceErr)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
	got, err := state.ReadPendingImage(key)
	if err != nil || !pendingImagesEqualForPrepare(got, replacement) {
		t.Errorf("ReadPendingImage = (%+v, %v), want replaced marker preserved %+v", got, err, replacement)
	}
	release, acquired, err := state.TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock after reconcile = (acquired %v, %v), want released", acquired, err)
	}
	release()
}

func TestReconcileSupersededPendingImageJobLockErrorWarns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	if err := state.WritePendingImage(key, state.PendingImage{
		Status: state.PendingImageStatusBuilt, SourceSignature: "old", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	lockDir := state.ProjectVMLockDir(key)
	if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
		t.Fatalf("mkdir lock parent: %v", err)
	}
	if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write lock dir file: %v", err)
	}
	ui := termiotest.NewTestMock(t)
	reconcileSupersededPendingImage(key, "new", image.ImageInfo{}, false, &ui)
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not check background image job liveness") {
		t.Errorf("WarnCalls = %v, want job liveness warning", ui.WarnCalls)
	}
	if _, err := state.ReadPendingImage(key); err != nil {
		t.Errorf("ReadPendingImage = %v, want marker preserved on lock error", err)
	}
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

func TestClearAdoptedPendingImagePreservesLiveJobAndBuilding(t *testing.T) {
	key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	info := image.ImageInfo{Digest: "sha256:target", Ref: "slug:agent.target"}
	t.Run("live job marker is preserved", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusLoaded, Digest: info.Digest, Ref: info.Ref, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		release, acquired, err := state.TryAcquirePendingImageJobLock(key)
		if err != nil || !acquired {
			t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
		}
		defer release()
		ui := termiotest.NewTestMock(t)
		clearAdoptedPendingImage(key, info, vm.VMBootCreated, false, &ui)
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("ReadPendingImage = %v, want live job marker preserved", err)
		}
	})

	t.Run("building marker is not cleared", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, Digest: info.Digest, Ref: info.Ref, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		ui := termiotest.NewTestMock(t)
		clearAdoptedPendingImage(key, info, vm.VMBootCreated, false, &ui)
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("ReadPendingImage = %v, want building marker preserved", err)
		}
	})

	t.Run("job lock error warns and preserves marker", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusLoaded, Digest: info.Digest, Ref: info.Ref, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		lockDir := state.ProjectVMLockDir(key)
		if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
			t.Fatalf("mkdir lock parent: %v", err)
		}
		if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write lock dir file: %v", err)
		}
		ui := termiotest.NewTestMock(t)
		clearAdoptedPendingImage(key, info, vm.VMBootCreated, false, &ui)
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not check background image job liveness") {
			t.Errorf("WarnCalls = %v, want job liveness warning", ui.WarnCalls)
		}
		if _, err := state.ReadPendingImage(key); err != nil {
			t.Errorf("ReadPendingImage = %v, want marker preserved on lock error", err)
		}
	})
}

func TestClearAdoptedPendingImageRecheckPreservesReplacedMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
	info := image.ImageInfo{Digest: "sha256:target", Ref: "slug:agent.target"}
	if err := state.WritePendingImage(key, state.PendingImage{
		Status: state.PendingImageStatusLoaded, Digest: info.Digest, Ref: info.Ref, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("WritePendingImage: %v", err)
	}
	replacement := state.PendingImage{
		Status: state.PendingImageStatusLoaded, Digest: "sha256:other", Ref: "slug:agent.other",
		CreatedAt: time.Now(),
	}
	originalAcquire := tryAcquirePendingImageJobLock
	var replaceErr error
	tryAcquirePendingImageJobLock = func(k state.Key) (func(), bool, error) {
		release, acquired, err := originalAcquire(k)
		if err == nil && acquired {
			replaceErr = state.WritePendingImage(k, replacement)
		}
		return release, acquired, err
	}
	t.Cleanup(func() { tryAcquirePendingImageJobLock = originalAcquire })

	ui := termiotest.NewTestMock(t)
	clearAdoptedPendingImage(key, info, vm.VMBootCreated, false, &ui)
	if replaceErr != nil {
		t.Fatalf("replace marker under lock: %v", replaceErr)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
	got, err := state.ReadPendingImage(key)
	if err != nil || !pendingImagesEqualForPrepare(got, replacement) {
		t.Errorf("ReadPendingImage = (%+v, %v), want replaced marker preserved %+v", got, err, replacement)
	}
	release, acquired, err := state.TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock after clear = (acquired %v, %v), want released", acquired, err)
	}
	release()
}

func pendingImagesEqualForPrepare(a, b state.PendingImage) bool {
	return a.Status == b.Status && a.SourceSignature == b.SourceSignature &&
		a.AgentVersion == b.AgentVersion &&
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

func TestPendingImageTargetsUpgrade(t *testing.T) {
	current := image.ImageInfo{
		Digest: "sha256:target", Ref: "content-ref", DockerfileID: "source-id",
	}
	cases := []struct {
		name    string
		write   bool
		pending state.PendingImage
		target  string
		current image.ImageInfo
		want    bool
	}{
		{
			name:    "missing marker",
			target:  "2.0.0",
			current: current,
			want:    false,
		},
		{
			name:  "built matching target and image",
			write: true, pending: state.PendingImage{
				Status: state.PendingImageStatusBuilt, AgentVersion: "2.0.0",
				Digest: "sha256:target", Ref: "content-ref",
			},
			target: "2.0.0", current: current, want: true,
		},
		{
			name:  "loaded matching target and image",
			write: true, pending: state.PendingImage{
				Status: state.PendingImageStatusLoaded, AgentVersion: "2.0.0",
				Digest: "sha256:target", Ref: "reused-ref",
			},
			target: "2.0.0", current: current, want: true,
		},
		{
			name:  "loaded matching target by source signature",
			write: true, pending: state.PendingImage{
				Status: state.PendingImageStatusLoaded, AgentVersion: "2.0.0",
				SourceSignature: "source-id",
			},
			target: "2.0.0", current: current, want: true,
		},
		{
			name:  "built matching target no longer published image",
			write: true, pending: state.PendingImage{
				Status: state.PendingImageStatusBuilt, AgentVersion: "2.0.0",
				Digest: "sha256:restored-old", Ref: "old-ref",
			},
			target: "2.0.0", current: current, want: false,
		},
		{
			name:  "loaded matching target different source signature",
			write: true, pending: state.PendingImage{
				Status: state.PendingImageStatusLoaded, AgentVersion: "2.0.0",
				SourceSignature: "other-source",
			},
			target: "2.0.0", current: current, want: false,
		},
		{
			name:  "built different target",
			write: true, pending: state.PendingImage{
				Status: state.PendingImageStatusBuilt, AgentVersion: "1.5.0",
				Digest: "sha256:target",
			},
			target: "2.0.0", current: current, want: false,
		},
		{
			name:  "other status matching target",
			write: true, pending: state.PendingImage{
				Status: "unknown", AgentVersion: "2.0.0",
			},
			target: "2.0.0", current: current, want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
			if tc.write {
				if err := state.WritePendingImage(key, tc.pending); err != nil {
					t.Fatalf("WritePendingImage: %v", err)
				}
			}
			ui := termiotest.NewTestMock(t)
			if got := pendingImageTargetsUpgrade(key, tc.target, tc.current, &ui); got != tc.want {
				t.Errorf("pendingImageTargetsUpgrade = %v, want %v", got, tc.want)
			}
			if len(ui.WarnCalls) != 0 {
				t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
			}
		})
	}

	t.Run("building matching target with held job lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, AgentVersion: "2.0.0",
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		release, acquired, err := state.TryAcquirePendingImageJobLock(key)
		if err != nil || !acquired {
			t.Fatalf("AcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
		}
		defer release()
		ui := termiotest.NewTestMock(t)
		if !pendingImageTargetsUpgrade(key, "2.0.0", current, &ui) {
			t.Error("pendingImageTargetsUpgrade = false, want true for a live building job")
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
	})

	t.Run("building matching target with free job lock", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, AgentVersion: "2.0.0",
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		ui := termiotest.NewTestMock(t)
		if pendingImageTargetsUpgrade(key, "2.0.0", current, &ui) {
			t.Error("pendingImageTargetsUpgrade = true, want false for a dead building marker")
		}
		release, acquired, err := state.TryAcquirePendingImageJobLock(key)
		if err != nil || !acquired {
			t.Fatalf("TryAcquirePendingImageJobLock after probe = (acquired %v, %v), want released", acquired, err)
		}
		release()
		if len(ui.WarnCalls) != 0 {
			t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
		}
	})

	t.Run("building matching target lock error warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := state.WritePendingImage(key, state.PendingImage{
			Status: state.PendingImageStatusBuilding, AgentVersion: "2.0.0",
		}); err != nil {
			t.Fatalf("WritePendingImage: %v", err)
		}
		originalAcquire := tryAcquirePendingImageJobLock
		tryAcquirePendingImageJobLock = func(state.Key) (func(), bool, error) {
			return nil, false, errors.New("lock boom")
		}
		t.Cleanup(func() { tryAcquirePendingImageJobLock = originalAcquire })
		ui := termiotest.NewTestMock(t)
		if pendingImageTargetsUpgrade(key, "2.0.0", current, &ui) {
			t.Error("pendingImageTargetsUpgrade = true, want false on a job-lock error")
		}
		if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not check background image job liveness") {
			t.Errorf("WarnCalls = %v, want the job-liveness warning", ui.WarnCalls)
		}
	})

	t.Run("unreadable marker warns", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := state.Key{Slug: "widget-abc", Agent: "opencode2"}
		if err := os.MkdirAll(filepath.Dir(state.PendingImagePath(key)), 0o700); err != nil {
			t.Fatalf("mkdir pending image dir: %v", err)
		}
		if err := os.WriteFile(state.PendingImagePath(key), []byte("schema: 1\n{ corrupt"), 0o600); err != nil {
			t.Fatalf("write corrupt marker: %v", err)
		}
		ui := termiotest.NewTestMock(t)
		if pendingImageTargetsUpgrade(key, "2.0.0", current, &ui) {
			t.Error("pendingImageTargetsUpgrade = true, want false for an unreadable marker")
		}
		if len(ui.WarnCalls) != 1 {
			t.Errorf("WarnCalls = %v, want one read warning", ui.WarnCalls)
		}
	})
}

func TestPendingImageMatchesRunSourceFallback(t *testing.T) {
	pending := state.PendingImage{Status: state.PendingImageStatusBuilt, SourceSignature: "source-id"}
	want := image.ImageInfo{DockerfileID: "source-id"}
	if !pendingImageMatchesRun(pending, want) {
		t.Error("pendingImageMatchesRun without digest/ref = false, want source signature match")
	}
	other := image.ImageInfo{DockerfileID: "other-id"}
	if pendingImageMatchesRun(pending, other) {
		t.Error("pendingImageMatchesRun matched a different source signature")
	}
	building := state.PendingImage{
		Status: state.PendingImageStatusBuilding, SourceSignature: "source-id",
	}
	if pendingImageMatchesRun(building, want) {
		t.Error("pendingImageMatchesRun matched a building marker by source signature")
	}
}

func TestResolveImageDispositionUnifiesStaleAndUpgradeCauses(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	ui.IsInteractiveResult = true
	selectCalls := 0
	var prompt string
	ui.SelectFn = func(gotPrompt string, _ []termio.Choice, _ string) (string, error) {
		selectCalls++
		prompt = gotPrompt
		return "1", nil
	}

	req := dispositionRequest(
		staleDispositionPlan("project Dockerfile changed"),
		options.RunOptions{ImageRebuild: "now"},
		&ui,
	)
	req.Upgrade = &agentUpgrade{current: "1.0.0", target: "2.0.0"}
	got, err := resolveImageDisposition(req)
	if err != nil {
		t.Fatalf("resolveImageDisposition: %v", err)
	}
	if selectCalls != 1 {
		t.Fatalf("select calls = %d, want one unified dialog", selectCalls)
	}
	for _, want := range []string{"project Dockerfile changed", "agent 1.0.0 → 2.0.0"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want %q named", prompt, want)
		}
	}
	if got.disposition != imageDispositionNow || !got.useUpgrade || got.markOffered != "" || !got.prompted {
		t.Errorf("decision = %+v, want now using the upgrade with no offered mark", got)
	}
}

func TestImageRebuildDialogChoices(t *testing.T) {
	upgrade := &agentUpgrade{current: "1.0.0", target: "2.0.0"}
	cases := []struct {
		name       string
		opts       rebuildPromptOptions
		wantKeys   []string
		wantByKey  map[string]rebuildPromptAnswer
		wantPrompt []string
	}{
		{
			name: "stale only offers now background and skip",
			opts: rebuildPromptOptions{
				reasons:         []string{"project Dockerfile changed"},
				agentName:       "opencode2",
				allowBackground: true,
				allowSkip:       true,
			},
			wantKeys: []string{"1", "2", "3"},
			wantByKey: map[string]rebuildPromptAnswer{
				"1": {disposition: imageDispositionNow, markOffered: false},
				"2": {disposition: imageDispositionBackground, markOffered: false},
				"3": {disposition: imageDispositionKeep, markOffered: false},
			},
		},
		{
			name: "upgrade offers background skip and dont offer",
			opts: rebuildPromptOptions{
				reasons:         []string{"project Dockerfile changed"},
				upgrade:         upgrade,
				agentName:       "opencode2",
				allowBackground: true,
				allowSkip:       true,
			},
			wantKeys: []string{"1", "2", "3", "4"},
			wantByKey: map[string]rebuildPromptAnswer{
				"1": {disposition: imageDispositionNow, markOffered: false},
				"2": {disposition: imageDispositionBackground, markOffered: false},
				"3": {disposition: imageDispositionKeep, markOffered: false},
				"4": {disposition: imageDispositionKeep, markOffered: true},
			},
			wantPrompt: []string{"project Dockerfile changed", "agent 1.0.0 → 2.0.0"},
		},
		{
			name: "upgrade without background omits background choice",
			opts: rebuildPromptOptions{
				upgrade:         upgrade,
				agentName:       "opencode2",
				allowBackground: false,
				allowSkip:       true,
			},
			wantKeys: []string{"1", "2", "3"},
			wantByKey: map[string]rebuildPromptAnswer{
				"1": {disposition: imageDispositionNow, markOffered: false},
				"2": {disposition: imageDispositionKeep, markOffered: false},
				"3": {disposition: imageDispositionKeep, markOffered: true},
			},
		},
		{
			name: "forced rebuild with upgrade offers target or current dont offer",
			opts: rebuildPromptOptions{
				upgrade:         upgrade,
				agentName:       "opencode2",
				allowBackground: false,
				allowSkip:       false,
			},
			wantKeys: []string{"1", "2"},
			wantByKey: map[string]rebuildPromptAnswer{
				"1": {disposition: imageDispositionNow, markOffered: false},
				"2": {disposition: imageDispositionNow, markOffered: true},
			},
		},
		{
			name: "forced rebuild without upgrade offers rebuild now only",
			opts: rebuildPromptOptions{
				agentName:       "opencode2",
				allowBackground: false,
				allowSkip:       false,
			},
			wantKeys: []string{"1"},
			wantByKey: map[string]rebuildPromptAnswer{
				"1": {disposition: imageDispositionNow, markOffered: false},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			var prompt string
			var choices []termio.Choice
			ui.SelectFn = func(gotPrompt string, gotChoices []termio.Choice, _ string) (string, error) {
				prompt, choices = gotPrompt, gotChoices
				return "1", nil
			}
			if _, err := promptImageRebuild(&ui, tc.opts); err != nil {
				t.Fatalf("promptImageRebuild: %v", err)
			}
			for _, want := range tc.wantPrompt {
				if !strings.Contains(prompt, want) {
					t.Errorf("prompt = %q, want %q", prompt, want)
				}
			}
			var keys []string
			for _, c := range choices {
				keys = append(keys, c.Key)
			}
			if strings.Join(keys, ",") != strings.Join(tc.wantKeys, ",") {
				t.Errorf("choice keys = %v, want %v", keys, tc.wantKeys)
			}
			for answer, want := range tc.wantByKey {
				answerUI := termiotest.NewTestMock(t)
				answerUI.IsInteractiveResult = true
				answerUI.SelectFn = func(string, []termio.Choice, string) (string, error) {
					return answer, nil
				}
				got, err := promptImageRebuild(&answerUI, tc.opts)
				if err != nil {
					t.Fatalf("promptImageRebuild(%q): %v", answer, err)
				}
				if got != want {
					t.Errorf("promptImageRebuild(%q) = %+v, want %+v", answer, got, want)
				}
			}
		})
	}
}

func TestResolveImageDispositionUpgradeCausePromptsDespitePolicy(t *testing.T) {
	for _, policy := range []string{"", "now", "background"} {
		t.Run("upgrade policy "+policy, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			selectCalls := 0
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				selectCalls++
				return "1", nil
			}
			req := dispositionRequest(currentDispositionPlan(), options.RunOptions{ImageRebuild: policy}, &ui)
			req.Upgrade = &agentUpgrade{current: "1.0.0", target: "2.0.0"}
			got, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if selectCalls != 1 {
				t.Errorf("select calls = %d, want 1 for an upgrade cause", selectCalls)
			}
			if got.disposition != imageDispositionNow || !got.useUpgrade || !got.prompted {
				t.Errorf("decision = %+v, want now using the upgrade after one prompt", got)
			}
		})
	}
	for _, policy := range []string{"", "now", "background"} {
		t.Run("stale only policy "+policy+" does not prompt", func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Fatal("stale-only now/background policy must not prompt")
				return "", nil
			}
			got, err := resolveImageDisposition(
				dispositionRequest(staleDispositionPlan(), options.RunOptions{ImageRebuild: policy}, &ui),
			)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got.prompted {
				t.Errorf("decision = %+v, want no prompt", got)
			}
		})
	}
}

func TestResolveImageDispositionSkipIsPerRunAndDontOfferMarksVersion(t *testing.T) {
	for answer, want := range map[string]imageDispositionDecision{
		"3": {
			disposition: imageDispositionKeep,
			remember:    false,
			markOffered: "",
			prompted:    true,
			useUpgrade:  false,
		},
		"4": {
			disposition: imageDispositionKeep,
			remember:    false,
			markOffered: "2.0.0",
			prompted:    true,
			useUpgrade:  false,
		},
	} {
		t.Run("answer "+answer, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return answer, nil }
			req := dispositionRequest(staleDispositionPlan(), options.RunOptions{}, &ui)
			req.Upgrade = &agentUpgrade{current: "1.0.0", target: "2.0.0"}
			got, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got != want {
				t.Errorf("decision = %+v, want %+v", got, want)
			}
		})
	}
}

func TestResolveImageDispositionNonInteractiveUpgradeKeepsCurrentAndLogsInfo(t *testing.T) {
	upgrade := &agentUpgrade{current: "1.0.0", target: "2.0.0"}
	cases := []struct {
		name            string
		plan            image.ImagePlan
		opts            options.RunOptions
		upgrade         *agentUpgrade
		eligible        bool
		wantDisposition imageDisposition
	}{
		{
			name:            "upgrade only under background policy keeps current",
			plan:            currentDispositionPlan(),
			opts:            options.RunOptions{ImageRebuild: "background"},
			upgrade:         upgrade,
			eligible:        true,
			wantDisposition: imageDispositionNow,
		},
		{
			name:            "upgrade only under ask keeps current",
			plan:            currentDispositionPlan(),
			opts:            options.RunOptions{ImageRebuild: "ask"},
			upgrade:         upgrade,
			eligible:        true,
			wantDisposition: imageDispositionNow,
		},
		{
			name:            "upgrade and stale follows eligible background policy",
			plan:            staleDispositionPlan(),
			opts:            options.RunOptions{ImageRebuild: "background"},
			upgrade:         upgrade,
			eligible:        true,
			wantDisposition: imageDispositionBackground,
		},
		{
			name:            "upgrade and stale ineligible background policy builds now",
			plan:            staleDispositionPlan(),
			opts:            options.RunOptions{ImageRebuild: "background"},
			upgrade:         upgrade,
			eligible:        false,
			wantDisposition: imageDispositionNow,
		},
		{
			name:            "upgrade and stale default policy builds now",
			plan:            staleDispositionPlan(),
			opts:            options.RunOptions{},
			upgrade:         upgrade,
			eligible:        true,
			wantDisposition: imageDispositionNow,
		},
		{
			name:            "upgrade and stale ask policy builds now non-interactively",
			plan:            staleDispositionPlan(),
			opts:            options.RunOptions{ImageRebuild: "ask"},
			upgrade:         upgrade,
			eligible:        true,
			wantDisposition: imageDispositionNow,
		},
		{
			name:            "stale only background defers",
			plan:            staleDispositionPlan(),
			opts:            options.RunOptions{ImageRebuild: "background"},
			eligible:        true,
			wantDisposition: imageDispositionBackground,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = false
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Fatal("non-interactive disposition must not select")
				return "", nil
			}
			req := dispositionRequest(tc.plan, tc.opts, &ui)
			req.Eligible = tc.eligible
			req.Upgrade = tc.upgrade
			got, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got.disposition != tc.wantDisposition {
				t.Errorf("disposition = %v, want %v", got.disposition, tc.wantDisposition)
			}
			if got.markOffered != "" || got.useUpgrade || got.prompted {
				t.Errorf("decision = %+v, want no mark, no upgrade target, and no prompt", got)
			}
			if tc.upgrade != nil {
				wantInfo := "opencode2 2.0.0 available (image has 1.0.0)"
				if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), wantInfo) {
					t.Errorf("InfoCalls = %v, want %q", ui.InfoCalls, wantInfo)
				}
			}
		})
	}
}

func TestResolveImageDispositionForcedRebuildWithUpgrade(t *testing.T) {
	cases := map[string]imageDispositionDecision{
		"1": {
			disposition: imageDispositionNow,
			remember:    false,
			markOffered: "",
			prompted:    true,
			useUpgrade:  true,
		},
		"2": {
			disposition: imageDispositionNow,
			remember:    false,
			markOffered: "2.0.0",
			prompted:    true,
			useUpgrade:  false,
		},
	}
	for answer, want := range cases {
		t.Run("answer "+answer, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			var keys []string
			ui.SelectFn = func(_ string, choices []termio.Choice, _ string) (string, error) {
				for _, c := range choices {
					keys = append(keys, c.Key)
				}
				return answer, nil
			}
			req := dispositionRequest(staleDispositionPlan(), options.RunOptions{Rebuild: true}, &ui)
			req.Upgrade = &agentUpgrade{current: "1.0.0", target: "2.0.0"}
			got, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got != want {
				t.Errorf("decision = %+v, want %+v", got, want)
			}
			if strings.Join(keys, ",") != "1,2" {
				t.Errorf("choice keys = %v, want forced rebuild choices 1,2", keys)
			}
		})
	}
}

func TestResolveImageDispositionConfiguredAskUpgradeRememberContract(t *testing.T) {
	cases := map[string]imageDispositionDecision{
		"1": {
			disposition: imageDispositionNow,
			remember:    true,
			markOffered: "",
			prompted:    true,
			useUpgrade:  true,
		},
		"2": {
			disposition: imageDispositionBackground,
			remember:    true,
			markOffered: "",
			prompted:    true,
			useUpgrade:  true,
		},
		"3": {
			disposition: imageDispositionKeep,
			remember:    false,
			markOffered: "",
			prompted:    true,
			useUpgrade:  false,
		},
		"4": {
			disposition: imageDispositionKeep,
			remember:    false,
			markOffered: "2.0.0",
			prompted:    true,
			useUpgrade:  false,
		},
	}
	for answer, want := range cases {
		t.Run("answer "+answer, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return answer, nil }
			req := dispositionRequest(staleDispositionPlan(), options.RunOptions{ImageRebuild: "ask"}, &ui)
			req.Upgrade = &agentUpgrade{current: "1.0.0", target: "2.0.0"}
			got, err := resolveImageDisposition(req)
			if err != nil {
				t.Fatalf("resolveImageDisposition: %v", err)
			}
			if got != want {
				t.Errorf("decision = %+v, want %+v", got, want)
			}
		})
	}
}
