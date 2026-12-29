package runoptions

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// newRelaunchCommand builds a command with one flag of each kind the run
// command registers, parsed from args.
func newRelaunchCommand(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: "run"}
	cmd.Flags().String(FlagAgent, "opencode2", "agent")
	cmd.Flags().StringP(FlagMemory, "m", "4G", "memory")
	cmd.Flags().BoolP(FlagRebuild, "r", false, "rebuild")
	cmd.Flags().Bool(FlagLearn, false, "learn")
	cmd.Flags().Bool(FlagNestedVirt, false, "nested-virt")
	cmd.Flags().Bool(FlagOpenLinks, true, "open-links")
	cmd.Flags().StringSliceP(FlagPort, "p", nil, "port")
	cmd.Flags().String(FlagAgentVersion, "", "agent-version")
	cmd.Flags().String(FlagProxy, "", "proxy")
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags(%v): %v", args, err)
	}
	return cmd
}

// TestRelaunchFlagsRepeatsTheFlagsTheUserSet pins the flags a host command that
// continues the session repeats: every flag set on the command line, in a form
// the shell reads back to the same value, except --agent, which the caller
// names itself, and --rebuild and --learn, one-time actions.
func TestRelaunchFlagsRepeatsTheFlagsTheUserSet(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"nothing set", nil, nil},
		{"defaults are not repeated", []string{"--memory", "4G"}, []string{"--memory=4G"}},
		{"value flag", []string{"-m", "8G"}, []string{"--memory=8G"}},
		{"true bool", []string{"--nested-virt"}, []string{"--nested-virt"}},
		{"false bool", []string{"--open-links=false"}, []string{"--open-links=false"}},
		{"slice flag", []string{"-p", "3000", "-p", "8080:3000"}, []string{"--port=3000", "--port=8080:3000"}},
		{"explicitly empty slice", []string{"--port="}, []string{"--port="}},
		{"value needing quotes", []string{"--agent-version", "1.0 beta"}, []string{"--agent-version='1.0 beta'"}},
		{
			"proxy credentials replaced",
			[]string{"--proxy", "http-connect://alice:s3cret@proxy.example:3128"},
			[]string{"--proxy='http-connect://<credentials>@proxy.example:3128'"},
		},
		{
			"raw @ and / in the password",
			[]string{"--proxy", "http-connect://alice:p@s/s@proxy.example:3128"},
			[]string{"--proxy='http-connect://<credentials>@proxy.example:3128'"},
		},
		{"proxy without credentials", []string{"--proxy", "socks5://proxy.example:1080"}, []string{"--proxy=socks5://proxy.example:1080"}},
		{"agent, rebuild and learn left out", []string{"--agent", "codex", "--rebuild", "--learn"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := relaunchFlags(newRelaunchCommand(t, tc.args...))
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("relaunchFlags = %q, want %q (-want +got):\n%s", got, tc.want, diff)
			}
		})
	}
}

// TestBuildCarriesRelaunchFlags pins that the run boundary records the flags
// the user set, for the host resume command printed after the session.
func TestBuildCarriesRelaunchFlags(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.ParseFlags([]string{"--memory", "8G", "--setup"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.Setup {
		t.Error("Build dropped the setup request")
	}
	if diff := cmp.Diff([]string{"--memory=8G"}, opts.RelaunchFlags); diff != "" {
		t.Errorf("RelaunchFlags = %q, want %q (-want +got):\n%s", opts.RelaunchFlags, []string{"--memory=8G"}, diff)
	}
}
