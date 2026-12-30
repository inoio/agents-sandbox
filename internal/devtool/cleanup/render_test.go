package cleanup

import (
	"testing"
	"time"
)

func renderTestOptions() Options {
	options := testOptions()
	options.DryRun = true
	options.Format = "text"
	options.Color = "never"
	return options
}

func renderTestPlan() Plan {
	day := 24 * time.Hour
	return Plan{
		Targets: []string{"origin/main", "origin/release/1.0"},
		Worktrees: []Entry{
			{
				Kind:   kindWorktree,
				Path:   "/repo/mirror",
				Ref:    "cfg-mirror",
				Branch: "cfg-mirror",
				Reason: "config mirror; protected",
				Stale:  true,
				Age:    30 * day,
			},
			{
				Kind:   kindWorktree,
				Path:   "/repo/oldwork",
				Ref:    "old-work",
				Branch: "old-work",
				Remove: true,
				Stale:  true,
				Age:    20 * day,
			},
			{
				Kind:   kindWorktree,
				Path:   "/repo/main",
				Ref:    "main",
				Branch: "main",
				Reason: "current worktree",
				Age:    2 * time.Hour,
			},
		},
		Local: []Entry{
			{
				Kind:   kindLocal,
				Path:   "main",
				Ref:    "main",
				Branch: "main",
				Reason: "current branch",
				Age:    2 * time.Hour,
			},
			{
				Kind:     kindLocal,
				Path:     "stale-branch",
				Ref:      "stale-branch",
				Branch:   "stale-branch",
				Remove:   true,
				Stale:    true,
				Age:      20 * day,
				ShortSHA: "abc1234",
			},
			{
				Kind:   kindLocal,
				Path:   "feature",
				Ref:    "feature",
				Branch: "feature",
				Reason: "2 commits not in origin/main",
				Stale:  true,
				Age:    20 * day,
			},
			{
				Kind:   kindLocal,
				Path:   "fix",
				Ref:    "fix",
				Branch: "fix",
				Reason: "unmerged",
				Stale:  true,
				Age:    20 * day,
			},
		},
		Remote: []Entry{
			{
				Kind:   kindRemote,
				Path:   "origin/main",
				Ref:    "origin/main",
				Branch: "main",
				Reason: "default branch",
				Age:    time.Hour,
			},
			{
				Kind:   kindRemote,
				Path:   "origin/stale-branch",
				Ref:    "origin/stale-branch",
				Branch: "stale-branch",
				Remove: true,
				Stale:  true,
				Age:    20 * day,
				SHA:    "2222222222222222222222222222222222222222",
			},
			{
				Kind:   kindRemote,
				Path:   "origin/agents-sandbox-config",
				Ref:    "origin/agents-sandbox-config",
				Branch: "agents-sandbox-config",
				Reason: "config mirror; protected",
				Stale:  true,
				Age:    15 * day,
			},
		},
	}
}

func TestRenderText(t *testing.T) {
	plan := renderTestPlan()
	options := renderTestOptions()

	want := `Worktrees to remove:
  /repo/oldwork
Local branches to delete:
  stale-branch (was abc1234)
Origin branches to delete:
  origin/stale-branch

Remaining worktrees:
  /repo/mirror [cfg-mirror] (4w) [config mirror; protected]
  /repo/main [main] (2h) [current worktree]

Remaining local branches:
  feature (2w) [2 commits not in origin/main]
  fix (2w) [unmerged]
  main (2h) [current branch]

Remaining origin branches:
  origin/agents-sandbox-config (2w) [config mirror; protected]
  origin/main (1h) [default branch]

dry run: would remove 1 worktree(s), delete 1 local branch(es), delete 1 origin branch(es)
`
	if got := RenderText(plan, options); got != want {
		t.Fatalf("RenderText() =\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderTextQuiet(t *testing.T) {
	plan := renderTestPlan()
	options := renderTestOptions()
	options.Quiet = true

	want := `Worktrees to remove:
  /repo/oldwork
Local branches to delete:
  stale-branch (was abc1234)
Origin branches to delete:
  origin/stale-branch

dry run: would remove 1 worktree(s), delete 1 local branch(es), delete 1 origin branch(es)
`
	if got := RenderText(plan, options); got != want {
		t.Fatalf("RenderText(quiet) =\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderTextColors(t *testing.T) {
	plan := Plan{
		Worktrees: []Entry{
			{
				Kind:   kindWorktree,
				Path:   "/repo/fresh",
				Branch: "fresh",
				Reason: "fresh session; kept",
				Fresh:  true,
				Age:    time.Hour,
			},
			{
				Kind:   kindWorktree,
				Path:   "/repo/old",
				Branch: "old",
				Reason: "unmerged",
				Stale:  true,
				Age:    20 * 24 * time.Hour,
			},
		},
	}

	t.Run("always", func(t *testing.T) {
		options := renderTestOptions()
		options.Color = "always"
		want := "Remaining worktrees:\n" +
			"  \x1b[33m/repo/old [old]\x1b[0m \x1b[2m(2w)\x1b[0m \x1b[2m[unmerged]\x1b[0m\n" +
			"  \x1b[32m/repo/fresh [fresh]\x1b[0m \x1b[2m(1h)\x1b[0m \x1b[2m[fresh session; kept]\x1b[0m\n" +
			"\ndry run: would remove 0 worktree(s), delete 0 local branch(es), delete 0 origin branch(es)\n"
		if got := RenderText(plan, options); got != want {
			t.Fatalf("RenderText(always) = %q, want %q", got, want)
		}
	})

	t.Run("never", func(t *testing.T) {
		options := renderTestOptions()
		options.Color = "never"
		want := "Remaining worktrees:\n" +
			"  /repo/old [old] (2w) [unmerged]\n" +
			"  /repo/fresh [fresh] (1h) [fresh session; kept]\n" +
			"\ndry run: would remove 0 worktree(s), delete 0 local branch(es), delete 0 origin branch(es)\n"
		if got := RenderText(plan, options); got != want {
			t.Fatalf("RenderText(never) = %q, want %q", got, want)
		}
	})

	t.Run("auto is colorless without a terminal", func(t *testing.T) {
		options := renderTestOptions()
		options.Color = "auto"
		if got := RenderText(plan, options); got != RenderText(plan, renderTestOptions()) {
			t.Fatalf("RenderText(auto) = %q, want colorless output", got)
		}
	})
}

func TestRenderJSON(t *testing.T) {
	plan := renderTestPlan()
	options := renderTestOptions()
	options.Format = "json"

	want := `{
  "dryRun": true,
  "targets": [
    "origin/main",
    "origin/release/1.0"
  ],
  "removed": {
    "worktrees": [
      {
        "path": "/repo/oldwork"
      }
    ],
    "localBranches": [
      {
        "name": "stale-branch",
        "sha": "abc1234"
      }
    ],
    "originBranches": [
      {
        "name": "stale-branch"
      }
    ]
  },
  "skipped": [],
  "remaining": {
    "worktrees": [
      {
        "path": "/repo/mirror",
        "branch": "cfg-mirror",
        "ageSeconds": 2592000,
        "stale": true,
        "note": "config mirror; protected"
      },
      {
        "path": "/repo/main",
        "branch": "main",
        "ageSeconds": 7200,
        "stale": false,
        "note": "current worktree"
      }
    ],
    "localBranches": [
      {
        "name": "feature",
        "ageSeconds": 1728000,
        "stale": true,
        "note": "2 commits not in origin/main"
      },
      {
        "name": "fix",
        "ageSeconds": 1728000,
        "stale": true,
        "note": "unmerged"
      },
      {
        "name": "main",
        "ageSeconds": 7200,
        "stale": false,
        "note": "current branch"
      }
    ],
    "originBranches": [
      {
        "name": "origin/agents-sandbox-config",
        "ageSeconds": 1296000,
        "stale": true,
        "note": "config mirror; protected"
      },
      {
        "name": "origin/main",
        "ageSeconds": 3600,
        "stale": false,
        "note": "default branch"
      }
    ]
  },
  "failures": 0
}
`
	got, err := RenderJSON(plan, options)
	if err != nil {
		t.Fatalf("RenderJSON() error = %v", err)
	}
	if string(got) != want {
		t.Fatalf("RenderJSON() =\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderJSONEmptyPlanUsesEmptyArrays(t *testing.T) {
	options := renderTestOptions()
	options.DryRun = false
	options.Format = "json"
	want := `{
  "dryRun": false,
  "targets": [],
  "removed": {
    "worktrees": [],
    "localBranches": [],
    "originBranches": []
  },
  "skipped": [],
  "remaining": {
    "worktrees": [],
    "localBranches": [],
    "originBranches": []
  },
  "failures": 0
}
`
	got, err := RenderJSON(Plan{}, options)
	if err != nil {
		t.Fatalf("RenderJSON() error = %v", err)
	}
	if string(got) != want {
		t.Fatalf("RenderJSON() =\n%s\nwant:\n%s", got, want)
	}
}
