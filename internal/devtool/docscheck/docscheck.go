// Package docscheck validates internal documentation links, heading
// fragments, and terminology in the repository documentation.
package docscheck

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/docslink"
)

// Violation is one documentation problem found by Check. Line is 1-based.
type Violation struct {
	Path    string
	Line    int
	Message string
}

// String formats the violation as path:line: message.
func (v Violation) String() string {
	return fmt.Sprintf("%s:%d: %s", v.Path, v.Line, v.Message)
}

// Check scans the documentation and Go sources under root and returns every
// violation in stable order.
func Check(root string) ([]Violation, error) {
	rootFiles, err := rootMarkdownFiles(root)
	if err != nil {
		return nil, err
	}
	docsFiles, err := docsMarkdownFiles(root)
	if err != nil {
		return nil, err
	}
	checker := &checker{
		root:    root,
		docsDir: filepath.Join(root, "docs"),
		pages:   map[string]parsedMarkdown{},
	}
	var violations []Violation
	for _, rel := range rootFiles {
		content, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return nil, err
		}
		parsed := parseMarkdown(string(content))
		violations = append(violations, checker.checkLinks(rel, "root", parsed)...)
	}
	for _, rel := range docsFiles {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		parsed := parseMarkdown(string(content))
		checker.pages[rel] = parsed
		violations = append(violations, checker.checkLinks(rel, "docs", parsed)...)
	}
	goFiles, err := goSourceFiles(root)
	if err != nil {
		return nil, err
	}
	for _, rel := range goFiles {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		targets, err := parseGoDocTargets(rel, string(content))
		if err != nil {
			return nil, err
		}
		for _, target := range targets {
			violations = append(violations, checker.checkGoTarget(rel, target)...)
		}
	}
	for _, rel := range docsFiles {
		violations = append(violations, checkTerminology(rel, checker.pages[rel].VisibleLines)...)
	}
	if checker.err != nil {
		return nil, checker.err
	}
	return violations, nil
}

type checker struct {
	root    string
	docsDir string
	pages   map[string]parsedMarkdown
	err     error
}

func (c *checker) checkLinks(rel, mode string, parsed parsedMarkdown) []Violation {
	var violations []Violation
	for _, link := range parsed.Links {
		if isExternalTarget(link.Target) {
			continue
		}
		violations = append(violations, c.handleTarget(mode, rel, link.Line, link.Target)...)
	}
	return violations
}

func (c *checker) handleTarget(mode, rel string, line int, target string) []Violation {
	if mode == "root" {
		return c.handleRootTarget(rel, line, target)
	}
	return c.handleDocsTarget(rel, line, target)
}

func (c *checker) handleRootTarget(rel string, line int, target string) []Violation {
	switch {
	case strings.HasPrefix(target, "#"):
		return nil
	case isSiteLink(target):
		return c.checkRenderedSiteLink(rel, line, target)
	case strings.Contains(target, "{% link"):
		return violation(rel, line, "{% link %} tags only work under docs/; use a rendered docs html link")
	case target == "docs", strings.HasPrefix(target, "docs/"),
		target == "/docs", strings.HasPrefix(target, "/docs/"):
		return violation(rel, line, fmt.Sprintf(
			"docs link '%s' must be a rendered html link (%s/...)",
			target,
			docslink.BaseURL,
		))
	case strings.HasPrefix(target, "/"):
		return violation(rel, line, fmt.Sprintf("internal link '%s' must be relative (no leading slash)", target))
	default:
		path := beforeFragment(target)
		if !pathExists(filepath.Join(c.root, filepath.FromSlash(path))) {
			return violation(rel, line, fmt.Sprintf("link target '%s' does not exist", path))
		}
		return nil
	}
}

func (c *checker) handleDocsTarget(rel string, line int, target string) []Violation {
	switch {
	case isSiteLink(target):
		return c.checkRenderedSiteLink(rel, line, target)
	case strings.Contains(target, "{% link"):
		return c.checkJekyllLink(rel, line, target)
	case strings.HasPrefix(target, "#"):
		return c.checkFragment(rel, line, rel, strings.TrimPrefix(target, "#"), rel)
	default:
		return violation(rel, line, fmt.Sprintf("internal link '%s' must use a Jekyll {%% link %%} tag", target))
	}
}

func (c *checker) checkJekyllLink(rel string, line int, target string) []Violation {
	path, fragment := extractJekyllTarget(target)
	if strings.HasPrefix(path, "/") {
		return violation(rel, line, fmt.Sprintf("{%% link %%} path '%s' must be relative (no leading slash)", path))
	}
	if strings.HasPrefix(path, "diagrams/") && strings.HasSuffix(path, ".svg") {
		path = strings.TrimSuffix(path, ".svg") + ".puml"
	}
	if !pathExists(filepath.Join(c.docsDir, filepath.FromSlash(path))) {
		return violation(rel, line, fmt.Sprintf("{%% link %%} target '%s' does not exist", path))
	}
	if !strings.HasSuffix(path, ".md") {
		return nil
	}
	pageRel := "docs/" + path
	return c.checkFragment(rel, line, pageRel, fragment, pageRel)
}

func (c *checker) checkRenderedSiteLink(rel string, line int, target string) []Violation {
	path := strings.TrimPrefix(target, docslink.BaseURL+"/")
	fragment := ""
	if fragmentStart := strings.Index(path, "#"); fragmentStart >= 0 {
		fragment = path[fragmentStart+1:]
		path = path[:fragmentStart]
	}
	if path == "" {
		const pageRel = "docs/index.md"
		if !isRegularFile(filepath.Join(c.root, filepath.FromSlash(pageRel))) {
			return violation(rel, line, fmt.Sprintf("docs html link '%s' has no source index page", target))
		}
		return c.checkFragment(rel, line, pageRel, fragment, pageRel)
	}
	if strings.HasSuffix(path, "/") {
		pageRel := "docs/" + path + "index.md"
		if !isRegularFile(filepath.Join(c.root, filepath.FromSlash(pageRel))) {
			return violation(rel, line, fmt.Sprintf("docs html link '%s' has no source index page", path))
		}
		return c.checkFragment(rel, line, pageRel, fragment, pageRel)
	}
	mapped := strings.TrimSuffix(path, ".html") + ".md"
	pageRel := "docs/" + mapped
	if !isRegularFile(filepath.Join(c.root, filepath.FromSlash(pageRel))) {
		return violation(rel, line, fmt.Sprintf("docs html link '%s' does not exist", mapped))
	}
	return c.checkFragment(rel, line, pageRel, fragment, pageRel)
}

func (c *checker) checkFragment(rel string, line int, pageRel, anchor, label string) []Violation {
	if anchor == "" {
		return nil
	}
	page, err := c.page(pageRel)
	if err != nil {
		c.err = err
		return nil
	}
	if _, exists := page.Anchors[anchor]; exists {
		return nil
	}
	return violation(rel, line, fmt.Sprintf("fragment '%s' matches no heading in %s", anchor, label))
}

func (c *checker) page(rel string) (parsedMarkdown, error) {
	if parsed, cached := c.pages[rel]; cached {
		return parsed, nil
	}
	content, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(rel)))
	if err != nil {
		return parsedMarkdown{}, err
	}
	parsed := parseMarkdown(string(content))
	c.pages[rel] = parsed
	return parsed, nil
}

func violation(rel string, line int, message string) []Violation {
	return []Violation{{Path: rel, Line: line, Message: message}}
}

func isSiteLink(target string) bool {
	return strings.HasPrefix(target, docslink.BaseURL+"/")
}

func isExternalTarget(target string) bool {
	if isSiteLink(target) {
		return false
	}
	for _, prefix := range []string{"http://", "https://", "mailto:", "tel:", "ftp://"} {
		if strings.HasPrefix(target, prefix) {
			return true
		}
	}
	return false
}

func beforeFragment(target string) string {
	if fragmentStart := strings.Index(target, "#"); fragmentStart >= 0 {
		return target[:fragmentStart]
	}
	return target
}

func extractJekyllTarget(target string) (path, fragment string) {
	path = strings.TrimPrefix(target, "{% link ")
	if end := strings.Index(path, "%}"); end >= 0 {
		path = path[:end]
	}
	path = strings.TrimSuffix(path, " ")
	if end := strings.Index(target, "%}"); end >= 0 {
		fragment = strings.TrimPrefix(target[end+2:], "#")
	}
	return path, fragment
}

func rootMarkdownFiles(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".md") {
			files = append(files, entry.Name())
		}
	}
	slices.Sort(files)
	return files, nil
}

func docsMarkdownFiles(root string) ([]string, error) {
	docsDir := filepath.Join(root, "docs")
	info, err := os.Stat(docsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, nil
	}
	var files []string
	err = filepath.WalkDir(docsDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(docsDir, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			if relative == "superpowers" || relative == "_site" || relative == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".md") {
			files = append(files, "docs/"+relative)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(files)
	return files, nil
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
