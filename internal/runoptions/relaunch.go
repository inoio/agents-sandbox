package runoptions

import (
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// relaunchFlags spells the flags set on cmd's command line so that a later run
// started with them gets the same VM and image: without them, a value applied
// at VM creation would read as a change. --agent is left out because the
// caller names the agent itself, and --rebuild, --learn and --setup because each is a
// one-time action for the run that set it.
func relaunchFlags(cmd *cobra.Command) []string {
	var flags []string
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		if flag.Name == FlagAgent || flag.Name == FlagRebuild || flag.Name == FlagLearn || flag.Name == FlagSetup {
			return
		}
		flags = append(flags, spellFlag(flag)...)
	})
	return flags
}

// spellFlag spells one set flag: a true bool by its name alone, a slice as one
// flag per element (an explicitly emptied slice as --name=, which overrides the
// configured list), and any other value as --name=value, with the credentials
// of a URL value replaced by a placeholder.
func spellFlag(flag *pflag.Flag) []string {
	if flag.Value.Type() == "bool" && flag.Value.String() == "true" {
		return []string{"--" + flag.Name}
	}
	values := []string{flag.Value.String()}
	if slice, ok := flag.Value.(pflag.SliceValue); ok {
		values = slice.GetSlice()
		if len(values) == 0 {
			return []string{"--" + flag.Name + "="}
		}
	}
	spelled := make([]string, 0, len(values))
	for _, value := range values {
		spelled = append(spelled, "--"+flag.Name+"="+shellWord(withoutURLCredentials(value)))
	}
	return spelled
}

// urlCredentials matches everything between a URL value's scheme and its last
// '@', such as a proxy URL's user:password@. Matching up to the last '@' keeps a
// password with a raw '@' or '/' out entirely; an '@' later in the URL makes it
// replace too much, never too little.
var urlCredentials = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*://).*@`)

// credentialsPlaceholder stands in for URL credentials in a printed command:
// the printed line must never carry a secret, so the user fills it in again.
const credentialsPlaceholder = "<credentials>"

// withoutURLCredentials replaces the credentials of a URL value with a
// placeholder and returns any other value unchanged.
func withoutURLCredentials(value string) string {
	return urlCredentials.ReplaceAllString(value, "${1}"+credentialsPlaceholder+"@")
}

// plainShellWord matches a value a POSIX shell reads back unchanged.
var plainShellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellWord single-quotes value unless the shell reads it back unchanged as is.
func shellWord(value string) string {
	if plainShellWord.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
