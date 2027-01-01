package changelog

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/classify"
)

// CheckOptions configures changelog fragment validation.
type CheckOptions struct {
	Root        string
	ChangedFile string
	PullRequest string
	Author      string
}

const (
	changelogDirectoryName = "changelog.d"
	heldDirectoryName      = "held"
)

var (
	ignoredFragmentNames = map[string]struct{}{
		"README.md":  {},
		"README.rst": {},
		"README":     {},
		".gitignore": {},
		".gitkeep":   {},
		".keep":      {},
	}
	fragmentTypeAlternation = func() string {
		names := slices.Sorted(maps.Keys(validTypes))
		return strings.Join(names, "|")
	}()
	fragmentNamePattern = regexp.MustCompile(
		`^[0-9]+\.(` + fragmentTypeAlternation + `)(-[0-9]+)?\.md$`,
	)
	slugPattern = regexp.MustCompile(
		`^([0-9]+)\.(` + fragmentTypeAlternation + `)(-[0-9]+)?\.md$`,
	)
	unknownTypePattern  = regexp.MustCompile(`^[0-9]+\.([a-z]+)(-[0-9]+)?\.md$`)
	changedFragmentPath = regexp.MustCompile(`^changelog\.d/([^/]+)$`)
)

type checkRun struct {
	changelogDirectory string
	violations         []string
}

// Check validates the changelog fragment shape and, when a changed list is
// supplied, fragment presence and pull-request slugs.
func Check(options CheckOptions, stdout, stderr io.Writer) int {
	run := &checkRun{
		changelogDirectory: filepath.Join(options.Root, changelogDirectoryName),
		violations:         nil,
	}
	run.checkShape()
	if options.ChangedFile != "" {
		content, err := os.ReadFile(options.ChangedFile)
		if err != nil {
			fmt.Fprintf(stderr, "changelog: cannot read changed-status file: %v\n", err)
			return 1
		}
		entries := run.parseChangedStatus(content)
		run.checkPresence(entries, options)
		run.checkPullRequestSlug(entries, options)
	}
	for _, violation := range run.violations {
		fmt.Fprintf(stdout, "changelog: %s\n", violation)
	}
	if len(run.violations) > 0 {
		fmt.Fprintf(stdout, "changelog: %d violation(s) found\n", len(run.violations))
		return 1
	}
	return 0
}

func (run *checkRun) report(message string) {
	run.violations = append(run.violations, message)
}

func (run *checkRun) checkShape() {
	info, err := os.Stat(run.changelogDirectory)
	if err != nil || !info.IsDir() {
		return
	}
	for _, entry := range sortedDirectoryEntries(run.changelogDirectory) {
		if entry.IsDir() && entry.Name() != heldDirectoryName {
			run.report(
				fmt.Sprintf(
					"changelog.d/%s/: only %s/ may be a subdirectory",
					entry.Name(),
					heldDirectoryName,
				),
			)
		}
	}
	heldDirectory := filepath.Join(run.changelogDirectory, heldDirectoryName)
	for _, entry := range sortedDirectoryEntries(heldDirectory) {
		if entry.IsDir() {
			run.report(fmt.Sprintf("changelog.d/held/%s/: no subdirectory below held/", entry.Name()))
		}
	}
	run.checkFragmentNames(run.changelogDirectory)
	run.checkFragmentNames(heldDirectory)
}

func (run *checkRun) checkFragmentNames(directory string) {
	if _, err := os.Stat(directory); err != nil {
		return
	}
	for _, entry := range sortedDirectoryEntries(directory) {
		if !entry.Type().IsRegular() {
			continue
		}
		base := entry.Name()
		if _, ignored := ignoredFragmentNames[base]; ignored {
			continue
		}
		relative := base
		if directory != run.changelogDirectory {
			relative = path.Join(path.Base(directory), base)
		}
		firstLine, err := readFirstLine(filepath.Join(directory, base))
		if err != nil {
			run.report(fmt.Sprintf("changelog.d/%s: cannot read fragment: %v", relative, err))
			continue
		}
		if strings.HasPrefix(firstLine, "- ") {
			run.report(fmt.Sprintf(
				"changelog.d/%s: starts with '- '; write the entry text without the list marker",
				relative,
			))
		}
		if !fragmentNamePattern.MatchString(base) {
			if match := unknownTypePattern.FindStringSubmatch(base); match != nil {
				run.report(fmt.Sprintf("changelog.d/%s: unknown type '%s'", relative, match[1]))
			} else {
				run.report(fmt.Sprintf(
					"changelog.d/%s: does not match <slug>.<type>[-<n>].md",
					relative,
				))
			}
		}
	}
}

func sortedDirectoryEntries(directory string) []os.DirEntry {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil
	}
	return entries
}

func readFirstLine(filePath string) (string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	line, err := bufio.NewReader(file).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSuffix(line, "\n"), nil
}

type changedEntry struct {
	status string
	path   string
}

func (run *checkRun) parseChangedStatus(content []byte) []changedEntry {
	lines := classify.Lines(string(content))
	entries := make([]changedEntry, 0, len(lines))
	for _, line := range lines {
		status, changedPath := splitChangedLine(line)
		if status != "" && changedPath == "" {
			run.report(fmt.Sprintf("'%s': changed-list line has no status", status))
		}
		entries = append(entries, changedEntry{status: status, path: changedPath})
	}
	return entries
}

func splitChangedLine(line string) (string, string) {
	trimmed := strings.Trim(line, "\t")
	if trimmed == "" {
		return "", ""
	}
	status, changedPath, found := strings.Cut(trimmed, "\t")
	if !found {
		return status, ""
	}
	changedPath = strings.TrimRight(strings.TrimLeft(changedPath, "\t"), "\t")
	return status, changedPath
}

func (run *checkRun) checkPresence(entries []changedEntry, options CheckOptions) {
	if isDependencyBot(options.Author) {
		return
	}
	codeChanged := false
	fragmentAdded := false
	for _, entry := range entries {
		if entry.path == "" {
			continue
		}
		if !presenceExempt(entry.path) {
			codeChanged = true
		}
		if entry.status != "A" && entry.status != "??" {
			continue
		}
		match := changedFragmentPath.FindStringSubmatch(entry.path)
		if match == nil {
			continue
		}
		base := match[1]
		if _, ignored := ignoredFragmentNames[base]; ignored {
			continue
		}
		if strings.HasSuffix(base, ".md") && run.isRegularFile(filepath.Join(run.changelogDirectory, base)) {
			fragmentAdded = true
		}
	}
	if codeChanged && !fragmentAdded {
		run.report("code changed but no changelog.d/<slug>.<type>.md fragment was added")
	}
}

func presenceExempt(path string) bool {
	return classify.IsInert(path) || strings.HasSuffix(path, "_test.go")
}

func isDependencyBot(author string) bool {
	return author == "dependabot[bot]" || author == "app/dependabot"
}

func (run *checkRun) checkPullRequestSlug(entries []changedEntry, options CheckOptions) {
	if options.PullRequest == "" {
		return
	}
	for _, entry := range entries {
		if entry.status == "M" || entry.status == "T" {
			continue
		}
		match := changedFragmentPath.FindStringSubmatch(entry.path)
		if match == nil {
			continue
		}
		base := match[1]
		if _, ignored := ignoredFragmentNames[base]; ignored {
			continue
		}
		if !run.isRegularFile(filepath.Join(run.changelogDirectory, base)) {
			continue
		}
		slugMatch := slugPattern.FindStringSubmatch(base)
		if slugMatch == nil {
			continue
		}
		if slugMatch[1] != options.PullRequest {
			run.report(fmt.Sprintf(
				"changelog.d/%s: slug '%s' is not the pull-request number '%s'",
				base,
				slugMatch[1],
				options.PullRequest,
			))
		}
	}
}

func (run *checkRun) isRegularFile(filePath string) bool {
	info, err := os.Stat(filePath)
	return err == nil && info.Mode().IsRegular()
}
