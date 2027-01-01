package deadcodecheck

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/basefetch"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	exitClean     = 0
	exitDiagnosis = 1
	exitError     = 2
)

// Options configures one dead-code gate run.
type Options struct {
	// Repo is the module root the analysis and source scan run in.
	Repo string
	// Version is the pinned golang.org/x/tools release for the deadcode tool.
	Version string
	// Package is the package pattern to analyse (default ./...).
	Package string
	// Tags overrides the build-tag matrix with one configuration when non-nil;
	// an empty value selects the untagged configuration named no-tags.
	Tags *string
}

type configuration struct {
	tags string
	name string
}

var matrixTags = []string{
	"microsandbox_ffi_path",
	"integration microsandbox_ffi_path",
	"msb microsandbox_ffi_path",
	"integration msb microsandbox_ffi_path",
}

func configurations(tags *string) []configuration {
	tagValues := matrixTags
	if tags != nil {
		tagValues = []string{*tags}
	}
	configs := make([]configuration, 0, len(tagValues))
	for _, value := range tagValues {
		configs = append(configs, configuration{tags: value, name: configurationName(value)})
	}
	return configs
}

func configurationName(tags string) string {
	if tags == "" {
		return "no-tags"
	}
	return strings.ReplaceAll(tags, " ", "+")
}

// Run analyses the requested build-tag configurations and decides the
// dead-code gate, returning its process exit status.
func Run(
	ctx context.Context,
	runner proc.Runner,
	options Options,
	stdout, stderr io.Writer,
) int {
	environment := basefetch.Environment(map[string]string{"CGO_ENABLED": "1"})
	findings, ok := analyze(ctx, runner, options, environment, stderr)
	if !ok {
		return exitError
	}
	checkStale := true
	if options.Package != "./..." {
		checkStale = false
		fmt.Fprintf(
			stdout,
			"deadcode: PKG=%s covers only part of the module; skipping the stale-marker pass\n",
			options.Package,
		)
	}
	paths, ok := listSources(ctx, runner, options.Repo, environment, stderr)
	if !ok {
		return exitError
	}
	markers, unusable, ok := scanSources(options.Repo, paths, stderr)
	if !ok {
		return exitError
	}
	diagnosis := Check(findings, markers, checkStale)
	diagnosis.Unusable = unusable
	if diagnosis.Empty() {
		return exitClean
	}
	fmt.Fprintln(stdout, diagnosis.Report())
	return exitDiagnosis
}

func analyze(
	ctx context.Context,
	runner proc.Runner,
	options Options,
	environment []string,
	stderr io.Writer,
) ([]Finding, bool) {
	var findings []Finding
	for _, config := range configurations(options.Tags) {
		output, err := runner.Run(
			ctx,
			[]string{
				"go",
				"run",
				"golang.org/x/tools/cmd/deadcode@" + options.Version,
				"-json",
				"-tags",
				config.tags,
				options.Package,
			},
			proc.Options{
				Dir:         options.Repo,
				Env:         environment,
				Stdin:       nil,
				Grace:       0,
				Interactive: false,
			},
		)
		fmt.Fprint(stderr, output.Stderr)
		if err != nil {
			fmt.Fprintf(stderr, "deadcode: the analysis failed for tags=%s\n", config.tags)
			return nil, false
		}
		parsed, parseErr := ParseReport([]byte(output.Stdout))
		if parseErr != nil {
			fmt.Fprintf(stderr, "deadcodecheck: report %s.json: %v\n", config.name, parseErr)
			return nil, false
		}
		for _, finding := range parsed {
			finding.Source = config.name
			findings = append(findings, finding)
		}
	}
	return findings, true
}

func listSources(
	ctx context.Context,
	runner proc.Runner,
	repo string,
	environment []string,
	stderr io.Writer,
) ([]string, bool) {
	output, err := runner.Run(
		ctx,
		[]string{"git", "ls-files", "*.go"},
		proc.Options{
			Dir:         repo,
			Env:         environment,
			Stdin:       nil,
			Grace:       0,
			Interactive: false,
		},
	)
	if err != nil {
		fmt.Fprint(stderr, output.Stderr)
		fmt.Fprintln(stderr, "deadcodecheck: git ls-files '*.go' failed")
		return nil, false
	}
	var paths []string
	for line := range strings.SplitSeq(output.Stdout, "\n") {
		if path := strings.TrimSpace(line); path != "" {
			paths = append(paths, path)
		}
	}
	return paths, true
}

func scanSources(
	repo string,
	paths []string,
	stderr io.Writer,
) ([]Marker, []string, bool) {
	var markers []Marker
	var unusable []string
	for _, path := range paths {
		if isTestSource(path) {
			continue
		}
		sourcePath := path
		if !filepath.IsAbs(sourcePath) {
			sourcePath = filepath.Join(repo, sourcePath)
		}
		src, err := os.ReadFile(sourcePath)
		if err != nil {
			fmt.Fprintf(stderr, "deadcodecheck: %v\n", err)
			return nil, nil, false
		}
		found, err := ScanMarkers(path, src)
		if err != nil {
			unusable = append(unusable, err.Error())
			continue
		}
		markers = append(markers, found...)
	}
	return markers, unusable, true
}
