package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseOpencodeV1Event(t *testing.T) {
	sessionDiff := `{"directory":"/workspace","project":"cb78d2f0","payload":{"id":"evt_a","type":"session.diff","properties":{"sessionID":"ses_f987482bcffeiws2F2jQHsI18v","diff":[]}}}`
	sessionIdle := `{"payload":{"id":"evt_b","type":"session.idle","properties":{"sessionID":"ses_f987482bcffeiws2F2jQHsI18v"}}}`
	serverConnected := `{"payload":{"id":"evt_c","type":"server.connected","properties":{}}}`
	childCreated := `{"payload":{"type":"session.created","properties":{"sessionID":"ses_child","info":{"id":"ses_child","parentID":"ses_parent"}}}}`
	topLevelCreated := `{"payload":{"type":"session.created","properties":{"sessionID":"ses_root","info":{"id":"ses_root"}}}}`
	permissionAsked := `{"payload":{"id":"evt_p","type":"permission.asked","properties":{"sessionID":"ses_1","id":"per_1"}}}`

	cases := []struct {
		name string
		in   string
		want StreamEvent
		ok   bool
	}{
		{
			"v1 diff",
			sessionDiff,
			StreamEvent{Type: "session.diff", SessionID: "ses_f987482bcffeiws2F2jQHsI18v", EventID: "evt_a"},
			true,
		},
		{
			"v1 idle",
			sessionIdle,
			StreamEvent{Type: "session.idle", SessionID: "ses_f987482bcffeiws2F2jQHsI18v", EventID: "evt_b"},
			true,
		},
		{
			"v1 permission carries envelope id",
			permissionAsked,
			StreamEvent{Type: "permission.asked", SessionID: "ses_1", EventID: "evt_p"},
			true,
		},
		{"no session id", serverConnected, StreamEvent{Type: "server.connected", EventID: "evt_c"}, true},
		{
			"child parent",
			childCreated,
			StreamEvent{Type: "session.created", SessionID: "ses_child", ParentID: "ses_parent"},
			true,
		},
		{"top-level parent empty", topLevelCreated, StreamEvent{Type: "session.created", SessionID: "ses_root"}, true},
		{"undecodable", `not json`, StreamEvent{}, false},
		{"missing type", `{"payload":{"properties":{"sessionID":"ses_1"}}}`, StreamEvent{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseOpencodeV1Event([]byte(tc.in))
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if ok && got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseOpencodeV1SessionList(t *testing.T) {
	payload := `[
		{"id":"ses_top","parentID":null},
		{"id":"ses_child","parentID":"ses_top"},
		{"id":"ses_bare"},
		{"id":"ses_blank","parentID":""}
	]`
	got := parseOpencodeV1SessionList([]byte(payload))
	want := []SessionRef{
		{ID: "ses_top"},
		{ID: "ses_child", ParentID: "ses_top"},
		{ID: "ses_bare"},
		{ID: "ses_blank"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("parseOpencodeV1SessionList() = %v, want %v", got, want)
	}
	if got := parseOpencodeV1SessionList([]byte("not json")); got != nil {
		t.Errorf("malformed payload = %v, want nil", got)
	}
}

// TestOpencodeReleaseAssetURLNamesOneTagForBothPinForms evaluates the URL as
// the image build's shell does: a pin with and without its v prefix names the
// same release tag.
func TestOpencodeReleaseAssetURLNamesOneTagForBothPinForms(t *testing.T) {
	for _, pin := range []string{"1.19.6", "v1.19.6"} {
		command := exec.Command("sh", "-c", `printf %s "`+opencodeReleaseAssetURL+`"`)
		command.Env = []string{"OPENCODE_VERSION=" + pin, "opencode_asset=opencode-linux-x64"}
		out, err := command.Output()
		if err != nil {
			t.Fatalf("pin %s: %v", pin, err)
		}
		want := "https://github.com/anomalyco/opencode/releases/download/v1.19.6/opencode-linux-x64.tar.gz"
		if string(out) != want {
			t.Errorf("pin %s: URL = %q, want %q", pin, out, want)
		}
	}
}

// TestOpencodeResolveAssetPicksTheBuildForTheCPU runs the asset selection as
// the image build's shell does, with uname and /proc/cpuinfo replaced.
func TestOpencodeResolveAssetPicksTheBuildForTheCPU(t *testing.T) {
	for _, tc := range []struct {
		machine, cpuFlags, want string
		fails                   bool
	}{
		{machine: "x86_64", cpuFlags: "fpu sse4_2 avx avx2 bmi2", want: "opencode-linux-x64"},
		{machine: "amd64", cpuFlags: "fpu sse4_2 avx2", want: "opencode-linux-x64"},
		{machine: "x86_64", cpuFlags: "fpu sse4_2 avx", want: "opencode-linux-x64-baseline"},
		{machine: "aarch64", cpuFlags: "fp asimd", want: "opencode-linux-arm64"},
		{machine: "arm64", cpuFlags: "fp asimd", want: "opencode-linux-arm64"},
		{machine: "riscv64", cpuFlags: "rv64imafdc", fails: true},
	} {
		t.Run(tc.machine+"/"+tc.want, func(t *testing.T) {
			dir := t.TempDir()
			uname := filepath.Join(dir, "uname")
			if err := os.WriteFile(uname, []byte("#!/bin/sh\necho "+tc.machine+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			cpuinfo := filepath.Join(dir, "cpuinfo")
			if err := os.WriteFile(cpuinfo, []byte("flags\t\t: "+tc.cpuFlags+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			resolve := strings.Replace(opencodeResolveAsset, "/proc/cpuinfo", `"$OPENCODE_CPUINFO"`, 1)
			command := exec.Command("sh", "-c", resolve+` && printf %s "$opencode_asset"`)
			// The fake uname comes first; the system dirs supply grep on Linux and macOS.
			command.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "OPENCODE_CPUINFO=" + cpuinfo}
			out, err := command.Output()

			if tc.fails {
				if err == nil {
					t.Fatalf("machine %s: selected %q, want an unsupported-architecture failure", tc.machine, out)
				}
				return
			}
			if err != nil || string(out) != tc.want {
				t.Errorf("machine %s, flags %q: asset = %q, %v, want %q", tc.machine, tc.cpuFlags, out, err, tc.want)
			}
		})
	}
}
