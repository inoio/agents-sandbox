package scripts

import (
	"path/filepath"
	"strings"
	"testing"
)

// dryRun prints the commands make would run for a target without running them.
// The recursive deprecated wrappers still recurse under -n, but the child make
// inherits -n and only prints its recipe, so no suite starts.
func dryRunMake(t *testing.T, target string) string {
	t.Helper()
	out, err := checkRunMake(t, "-n", "-C", repositoryRoot(t), target)
	if err != nil {
		t.Fatalf("make -n %s: %v\n%s", target, err, out)
	}
	return string(out)
}

func TestMsbTargets(t *testing.T) {
	const (
		startupPackages = "./test/msb/startup/..."
		sdkPackages     = "./internal/sandbox/msb/..."
		lock            = "scripts/with-msb-lock.sh"
	)

	testCases := []struct {
		target  string
		want    []string
		notWant []string
	}{
		{
			target: "test-msb-startup",
			want:   []string{startupPackages, lock},
			notWant: []string{
				sdkPackages,
				"AGENTS_SANDBOX_MSB_VM_CPUS",
				"AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR",
				"AGENTS_SANDBOX_MSB_DOCKER_READY_TIMEOUT",
				"AGENTS_SANDBOX_MSB_DAEMON_READY_TIMEOUT",
			},
		},
		{
			target:  "test-msb-sdk",
			want:    []string{sdkPackages, lock},
			notWant: []string{startupPackages},
		},
		{
			target: "test-msb",
			want:   []string{startupPackages, sdkPackages, lock, "-p 1"},
		},
		{
			target: "test-msb-cold",
			want:   []string{startupPackages, sdkPackages, lock, "AGENTS_SANDBOX_MSB_ROOT_BASE", "-p 1"},
		},
		{
			target: "test-msb-startup-cold",
			want:   []string{startupPackages, lock, "AGENTS_SANDBOX_MSB_ROOT_BASE"},
		},
		{
			target: "test-msb-journeys",
			want:   []string{"./test/msb/journeys/...", lock},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.target, func(t *testing.T) {
			t.Setenv("MSB_PARALLEL", "")
			output := dryRunMake(t, testCase.target)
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
		t.Setenv("MSB_PARALLEL", "")
		for _, target := range []string{"test-msb-cold", "test-msb-startup-cold"} {
			if output := dryRunMake(t, target); strings.Contains(output, "AGENTS_SANDBOX_MSB_PARALLEL") {
				t.Errorf("%s exports AGENTS_SANDBOX_MSB_PARALLEL with MSB_PARALLEL unset:\n%s", target, output)
			}
		}
	})

	t.Run("an explicit parallel is forwarded", func(t *testing.T) {
		t.Setenv("MSB_PARALLEL", "4")
		if output := dryRunMake(t, "test-msb-startup"); !strings.Contains(output, "AGENTS_SANDBOX_MSB_PARALLEL=4") {
			t.Errorf("test-msb-startup does not forward MSB_PARALLEL=4:\n%s", output)
		}
	})

	t.Run("the in-vm wrapper is deprecated and calls the shared target", func(t *testing.T) {
		t.Setenv("MSB_PARALLEL", "")
		output := dryRunMake(t, "test-msb-in-vm")
		warning := strings.Index(output, "deprecated")
		if warning < 0 {
			t.Fatalf("test-msb-in-vm prints no deprecation warning:\n%s", output)
		}
		after := output[warning:]
		// A complete recursive command line, not the warning's own mention of
		// test-msb: the recipe must actually invoke `make test-msb`.
		recursion := -1
		for offset, line := range strings.Split(after, "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || filepath.Base(fields[0]) != "make" || fields[len(fields)-1] != "test-msb" {
				continue
			}
			// Reject any flag (a dry-run flag would print the recipe, not run it).
			hasFlag := false
			for _, arg := range fields[1 : len(fields)-1] {
				if strings.HasPrefix(arg, "-") {
					hasFlag = true
					break
				}
			}
			if hasFlag {
				continue
			}
			recursion = offset
			break
		}
		if recursion < 0 {
			t.Fatalf("test-msb-in-vm does not run `make test-msb` after the warning:\n%s", output)
		}
		// The recursive make prints its own expanded recipe, which must carry the
		// lock and both suites.
		recipes := strings.Join(strings.Split(after, "\n")[recursion:], "\n")
		for _, want := range []string{startupPackages, sdkPackages, lock} {
			if !strings.Contains(recipes, want) {
				t.Errorf("test-msb-in-vm's recursive recipe does not contain %q:\n%s", want, recipes)
			}
		}
	})
}
