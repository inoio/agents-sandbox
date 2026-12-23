package git

// SetCommand replaces the command seam git invocations run through, returning
// the previous value so a caller can restore it.
//
//deadcode:ignore reason="test seam: only devtool test packages set it"
func SetCommand(
	fn func(repo string, args ...string) (string, error),
) func(repo string, args ...string) (string, error) {
	previous := runCommand
	runCommand = fn
	return previous
}

// SetInputCommand replaces the command seam used for git invocations that read
// stdin, returning the previous value so a caller can restore it.
//
//deadcode:ignore reason="test seam: only devtool test packages set it"
func SetInputCommand(
	fn func(repo string, input string, args ...string) (string, error),
) func(repo string, input string, args ...string) (string, error) {
	previous := runInputCommand
	runInputCommand = fn
	return previous
}
