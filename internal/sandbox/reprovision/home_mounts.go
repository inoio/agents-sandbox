package reprovision

import (
	"fmt"
	"slices"
	"strings"
)

// mountTablePath lists the VM's mounts, one per line with the target second.
const mountTablePath = "/proc/mounts"

// mountTableEscapes are the characters the mount table writes in octal.
var mountTableEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// readHomeMounts returns the targets of the mounts below the VM home. It asks the
// running VM, which can keep mounts the configuration no longer names.
func readHomeMounts(store mainConfigStore) ([]string, error) {
	table, readable := store.read(mountTablePath)
	if !readable {
		return nil, fmt.Errorf("read the VM's mounts from %s", mountTablePath)
	}
	var targets []string
	for line := range strings.Lines(string(table)) {
		if fields := strings.Fields(line); len(fields) > 1 {
			if target := mountTableEscapes.Replace(fields[1]); isWithin(target, VMHomeDir) {
				targets = append(targets, target)
			}
		}
	}
	return targets, nil
}

// isMounted reports whether path lies in a mount below the VM home, where the
// files are the host's own.
func (cf *ConfigFiles) isMounted(path string) bool {
	return slices.ContainsFunc(cf.homeMounts, func(target string) bool { return isWithin(path, target) })
}
