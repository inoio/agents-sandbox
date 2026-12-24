package prreview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

// ClassifyChanges runs the repository's single change classifier over paths
// and returns its `code=` result. It requires DEVTOOL_REPO_ROOT (or Deps.RepoRoot)
// to locate the trusted checkout holding ci/classify-changes.sh.
func ClassifyChanges(ctx context.Context, deps Deps, paths []string) (bool, error) {
	if deps.RepoRoot == "" {
		return false, errors.New("DEVTOOL_REPO_ROOT is not set, so ci/classify-changes.sh cannot be located")
	}
	classifier := filepath.Join(deps.RepoRoot, "ci", "classify-changes.sh")
	if _, err := os.Stat(classifier); err != nil {
		return false, fmt.Errorf("cannot read classifier %s: %w", classifier, err)
	}
	file, err := os.CreateTemp("", "devtool-changed-files-*")
	if err != nil {
		return false, fmt.Errorf("could not create a changed-files list: %w", err)
	}
	defer os.Remove(file.Name())
	content := strings.Join(paths, "\n")
	if content != "" {
		content += "\n"
	}
	if _, writeErr := file.WriteString(content); writeErr != nil {
		return false, fmt.Errorf("could not write a changed-files list: %w", errors.Join(writeErr, file.Close()))
	}
	if closeErr := file.Close(); closeErr != nil {
		return false, fmt.Errorf("could not write a changed-files list: %w", closeErr)
	}
	output, err := proc.Run(ctx, []string{classifier, file.Name()}, proc.Options{
		Dir:   "",
		Env:   nil,
		Stdin: nil,
		Grace: 0,
	})
	if err != nil {
		detail := strings.TrimSpace(proc.Stderr(err))
		if detail == "" {
			detail = err.Error()
		}
		line, _, _ := strings.Cut(detail, "\n")
		return false, errors.New(line)
	}
	for line := range strings.SplitSeq(output.Stdout, "\n") {
		if value, ok := strings.CutPrefix(line, "code="); ok {
			switch value {
			case "false":
				return false, nil
			case "true":
				return true, nil
			default:
				return false, fmt.Errorf("ci/classify-changes.sh printed an unexpected code= value: %s", value)
			}
		}
	}
	return false, errors.New("ci/classify-changes.sh printed no code= line")
}
