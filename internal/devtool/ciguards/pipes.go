package ciguards

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

var earlyExitReaderPipePattern = regexp.MustCompile(
	`(^|[^|])\|(([^|]*[^A-Za-z0-9_])?head([^A-Za-z0-9_]|$)|[^|]*grep[^|]*[[:space:]]-[[:alpha:]]*[qm])`,
)

func (c *checker) refuseEarlyExitReaderPipes(ctx context.Context, runner git.Runner) {
	root, err := git.Toplevel(ctx, runner, c.root)
	if err != nil {
		c.reportf(
			"cannot list the tracked shell scripts under %s (is it a git checkout?)",
			c.root,
		)
		return
	}
	list, err := runner.Run(ctx, root, "ls-files", "-z", "--full-name", "*.sh")
	if err != nil {
		c.reportf("cannot list the tracked shell scripts under %s", root)
		return
	}
	for file := range strings.SplitSeq(list, "\x00") {
		if file == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			c.reportf("cannot read %s: unreadable", file)
			continue
		}
		for index, line := range splitLines(string(data)) {
			if commentOnlyLinePattern.MatchString(line) {
				continue
			}
			if strings.Contains(line, "pipe-guard: ok") {
				continue
			}
			if earlyExitReaderPipePattern.MatchString(line) {
				c.reportf(
					"%s:%d pipes a producer into an early-exit reader (SIGPIPE under pipefail fails the run)",
					file,
					index+1,
				)
			}
		}
	}
}
