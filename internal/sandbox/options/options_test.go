package options

import (
	"testing"
)

func TestParseMemoryGigabytes(t *testing.T) {
	got := ParseMemory("4G")
	if got != 4096 {
		t.Errorf("expected 4096, got %d", got)
	}
}

func TestParseMemoryMegabytes(t *testing.T) {
	got := ParseMemory("512M")
	if got != 512 {
		t.Errorf("expected 512, got %d", got)
	}
}

func TestParseMemoryPlainNumber(t *testing.T) {
	got := ParseMemory("2048")
	if got != 2048 {
		t.Errorf("expected 2048, got %d", got)
	}
}

func TestParseMemoryLowercase(t *testing.T) {
	got := ParseMemory("2g")
	if got != 2048 {
		t.Errorf("expected 2048, got %d", got)
	}
}

func TestResolveTmpSizeDefaultsWhenEmpty(t *testing.T) {
	got := ResolveTmpSizeMiB("", DefaultMemoryMiB)
	if got != DefaultTmpSizeCapMiB {
		t.Errorf("expected default %d, got %d", DefaultTmpSizeCapMiB, got)
	}
}

func TestServeOnlyOptionsSet(t *testing.T) {
	opts := RunOptions{ServeOnly: true}
	if !opts.ServeOnly {
		t.Error("expected ServeOnly=true when explicitly set")
	}
}

func TestResolveTmpSizeParsesSpec(t *testing.T) {
	got := ResolveTmpSizeMiB("4G", DefaultMemoryMiB)
	if got != 4096 {
		t.Errorf("expected 4096, got %d", got)
	}
}

func TestRunOptionsNetworkZeroValueEmpty(t *testing.T) {
	opts := RunOptions{}
	if !opts.Network.Empty() {
		t.Error("zero-value RunOptions.Network should be Empty (unset => secure default)")
	}
}

// TestSetByFlag pins the lookup of the run's explicit limit flags.
func TestSetByFlag(t *testing.T) {
	opts := RunOptions{ExplicitFlags: []string{"memory", "tmp-size"}}
	if !opts.SetByFlag("tmp-size") || opts.SetByFlag("disk-size") {
		t.Errorf(
			"SetByFlag: tmp-size=%v disk-size=%v, want true and false",
			opts.SetByFlag("tmp-size"),
			opts.SetByFlag("disk-size"),
		)
	}
}

func TestProvisionsHostConfig(t *testing.T) {
	enabled, disabled := true, false
	for name, test := range map[string]struct {
		setting *bool
		want    bool
	}{
		"nil enables by default": {setting: nil, want: true},
		"explicit true":          {setting: &enabled, want: true},
		"explicit false":         {setting: &disabled, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			//exhaustruct:ignore // only the switch is read
			got := RunOptions{ProvisionHostConfig: test.setting}.ProvisionsHostConfig()

			if got != test.want {
				t.Errorf("ProvisionsHostConfig() = %v, want %v", got, test.want)
			}
		})
	}
}
