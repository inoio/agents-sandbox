package scripts

import (
	"strings"
	"testing"
)

// dryRun prints the commands make would run for a target without running them.
// The recursive deprecated wrappers still recurse under -n, but the child make
// inherits -n and only prints its recipe, so no suite starts.
func dryRunMake(t *testing.T, target string) string {
	t.Helper()
	return dryRunMakeWithEnv(t, nil, target)
}

func dryRunMakeWithEnv(t *testing.T, env map[string]string, target string) string {
	t.Helper()
	out, err := checkRunMakeWithEnv(t, env, "-n", "-C", repositoryRoot(t), target)
	if err != nil {
		t.Fatalf("make -n %s: %v\n%s", target, err, out)
	}
	return string(out)
}

func TestMsbTargets(t *testing.T) {
	t.Parallel()

	const (
		startupPackages = "./test/msb/startup/..."
		sdkPackages     = "./internal/sandbox/msb/..."
		lock            = "scripts/with-run-lock.sh"
	)

	testCases := []struct {
		target  string
		want    []string
		notWant []string
	}{
		{
			target: "test-msb-startup",
			want:   []string{startupPackages, lock, "AGENTS_SANDBOX_MSB_DISK_BUDGET="},
			notWant: []string{
				sdkPackages,
				"AGENTS_SANDBOX_MSB_VM_CPUS",
				"AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR",
				"AGENTS_SANDBOX_MSB_DOCKER_READY_TIMEOUT",
				"AGENTS_SANDBOX_MSB_DAEMON_READY_TIMEOUT",
			},
		},
		{
			target: "test-msb-sdk",
			want:   []string{sdkPackages, lock, "AGENTS_SANDBOX_MSB_DISK_BUDGET="},
			notWant: []string{
				startupPackages,
			},
		},
		{
			target: "test-msb",
			want:   []string{startupPackages, sdkPackages, lock, "-p 1", "AGENTS_SANDBOX_MSB_DISK_BUDGET="},
		},
		{
			target: "test-msb-cold",
			want:   []string{startupPackages, sdkPackages, lock, "AGENTS_SANDBOX_MSB_ROOT_BASE", "-p 1"},
			notWant: []string{
				"AGENTS_SANDBOX_MSB_DISK_BUDGET",
			},
		},
		{
			target: "test-msb-startup-cold",
			want:   []string{startupPackages, lock, "AGENTS_SANDBOX_MSB_ROOT_BASE"},
			notWant: []string{
				"AGENTS_SANDBOX_MSB_DISK_BUDGET",
			},
		},
		{
			target: "test-msb-journeys",
			want:   []string{"./test/msb/journeys/...", lock, "AGENTS_SANDBOX_MSB_DISK_BUDGET="},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.target, func(t *testing.T) {
			t.Parallel()
			output := dryRunMakeWithEnv(t, map[string]string{"MSB_PARALLEL": ""}, testCase.target)
			for _, want := range testCase.want {
				if !strings.Contains(output, want) {
					t.Errorf("%s output does not contain %q:\n%s", testCase.target, want, output)
				}
			}
			for _, notWant := range testCase.notWant {
				if strings.Contains(output, notWant) {
					t.Errorf("%s output unexpectedly contains %q:\n%s", testCase.target, notWant, output)
				}
			}
		})
	}

	t.Run("cold targets export no parallel unless asked", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{"test-msb-cold", "test-msb-startup-cold"} {
			output := dryRunMakeWithEnv(t, map[string]string{"MSB_PARALLEL": ""}, target)
			if strings.Contains(output, "AGENTS_SANDBOX_MSB_PARALLEL") {
				t.Errorf("%s exports AGENTS_SANDBOX_MSB_PARALLEL with MSB_PARALLEL unset:\n%s", target, output)
			}
		}
	})

	// The journeys report (the job summary and its HTML artifact) renders the
	// test2json stream gotestsum writes on request, so the target has to carry
	// the runner and the flag JOURNEYS_JSON selects; without them the CI report
	// silently degrades to "No journeys stream was produced".
	t.Run("test-msb-journeys writes the test2json stream on request", func(t *testing.T) {
		t.Parallel()
		output := dryRunMakeWithEnv(t, map[string]string{
			"MSB_PARALLEL":  "",
			"JOURNEYS_JSON": "journeys-attempt-1.json",
		}, "test-msb-journeys")
		for _, want := range []string{
			"gotest.tools/gotestsum@",
			// Quoted, so a filename with a space stays one argument.
			`--jsonfile "journeys-attempt-1.json"`,
			// A terminal keeps the readable per-test sentences; a capture gets
			// one line per package plus failed test output.
			"-t 1",
			"format=testdox",
			"format=pkgname-and-test-fails",
			`--format "$format"`,
			"-tags msb",
		} {
			if !strings.Contains(output, want) {
				t.Errorf("test-msb-journeys output does not contain %q:\n%s", want, output)
			}
		}
		if strings.Contains(output, startupPackages) {
			t.Errorf("test-msb-journeys drives the startup smoke's packages:\n%s", output)
		}
	})

	t.Run("test-msb-journeys stays readable without a stream", func(t *testing.T) {
		t.Parallel()
		output := dryRunMakeWithEnv(t, map[string]string{
			"MSB_PARALLEL":  "",
			"JOURNEYS_JSON": "",
		}, "test-msb-journeys")
		if strings.Contains(output, "--jsonfile") {
			t.Errorf("test-msb-journeys writes a stream with JOURNEYS_JSON unset:\n%s", output)
		}
	})

	t.Run("the journeys shard is forwarded", func(t *testing.T) {
		t.Parallel()
		output := dryRunMakeWithEnv(t, map[string]string{
			"MSB_PARALLEL": "",
			"SHARD":        "group-a",
		}, "test-msb-journeys")
		if !strings.Contains(output, "AGENTS_SANDBOX_JOURNEYS_SHARD=group-a") {
			t.Errorf("test-msb-journeys does not forward SHARD=group-a:\n%s", output)
		}
	})

	t.Run("an explicit parallel is forwarded", func(t *testing.T) {
		t.Parallel()
		output := dryRunMakeWithEnv(t, map[string]string{"MSB_PARALLEL": "4"}, "test-msb-startup")
		if !strings.Contains(output, "AGENTS_SANDBOX_MSB_PARALLEL=4") {
			t.Errorf("test-msb-startup does not forward MSB_PARALLEL=4:\n%s", output)
		}
	})

	t.Run("an explicit disk budget is forwarded", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{"test-msb-startup", "test-msb-journeys"} {
			output := dryRunMakeWithEnv(t, map[string]string{"MSB_DISK_BUDGET": "12G"}, target)
			if !strings.Contains(output, "AGENTS_SANDBOX_MSB_DISK_BUDGET=12G") {
				t.Errorf("%s does not forward MSB_DISK_BUDGET=12G:\n%s", target, output)
			}
		}
	})

	t.Run("TEST narrows the caching targets to matching tests", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{"test-msb-startup", "test-msb-sdk", "test-msb"} {
			output := dryRunMakeWithEnv(t, map[string]string{
				"MSB_PARALLEL": "",
				"TEST":         "^TestLiveModify$",
			}, target)
			if !strings.Contains(output, "-run '^TestLiveModify$'") {
				t.Errorf("%s does not pass TEST to -run:\n%s", target, output)
			}
		}
	})

	t.Run("TEST preserves anchored alternatives", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{"test-msb-startup", "test-msb-sdk", "test-msb"} {
			output := dryRunMakeWithEnv(t, map[string]string{
				"MSB_PARALLEL": "",
				"TEST":         "^TestA$|^TestB$",
			}, target)
			if !strings.Contains(output, "-run '^TestA$|^TestB$'") {
				t.Errorf("%s corrupted TEST regexp:\n%s", target, output)
			}
		}
	})

	t.Run("unset TEST leaves the targets unfiltered", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{"test-msb-startup", "test-msb-sdk", "test-msb"} {
			output := dryRunMakeWithEnv(t, map[string]string{
				"MSB_PARALLEL": "",
				"TEST":         "",
			}, target)
			if strings.Contains(output, " -run '") {
				t.Errorf("%s passes -run with TEST unset:\n%s", target, output)
			}
		}
	})
}
