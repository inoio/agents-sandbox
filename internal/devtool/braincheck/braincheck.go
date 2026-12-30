package braincheck

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const (
	rootCatalogName     = "catalog.md"
	maxIndexBytes       = 3000
	maxOperatorBytes    = 2400
	maxDescriptionBytes = 200
	maxReadIfBytes      = 320
)

var (
	markdownLinkPattern      = regexp.MustCompile(`\]\([^)]*\)`)
	backtickReferencePattern = regexp.MustCompile("`[^`]*\\.md[^`]*`")
	catalogPathPattern       = regexp.MustCompile("`(specs|guides|plans|index|research|adr)/[^`]*`")
	readIfRestatesPattern    = regexp.MustCompile(`^[[:space:]]*- Read If: (Implementing|Reviewing|Resuming)`)
)

// Check returns every structural violation under root/.operator-shared in
// deterministic check, file, and line order.
func Check(root string) []string {
	brain := filepath.Join(root, ".operator-shared")
	if !isDirectory(brain) {
		return []string{brain + ": no such directory"}
	}
	violations := checkTreeReadErrors(brain)
	violations = append(violations, checkFileReadErrors(brain)...)
	violations = append(violations, checkFrontmatter(brain)...)
	violations = append(violations, checkFrontmatterYAML(brain)...)
	violations = append(violations, checkLinks(brain)...)
	violations = append(violations, checkBrainReferences(root, brain)...)
	violations = append(violations, checkCatalog(brain)...)
	violations = append(violations, checkPlanCitations(brain)...)
	violations = append(violations, checkReadIfStyle(brain)...)
	violations = append(violations, checkPartitionIsolation(brain)...)
	violations = append(violations, checkInjectedBudget(brain)...)
	violations = append(violations, checkCatalogEntryBudget(brain)...)
	return violations
}

func checkTreeReadErrors(brain string) []string {
	var violations []string
	_ = walkDirectory(brain, func(path string, _ fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			violations = append(violations, fmt.Sprintf(
				"%s: %v", relativeToBrain(brain, path), walkErr,
			))
		}
		return nil
	})
	return violations
}

func checkFileReadErrors(brain string) []string {
	var violations []string
	for _, file := range regularFiles(brain) {
		if _, err := readFile(file); err != nil {
			violations = append(violations, fmt.Sprintf(
				"%s: %v", relativeToBrain(brain, file), err,
			))
		}
	}
	return violations
}

func checkFrontmatter(brain string) []string {
	var violations []string
	for _, file := range markdownFiles(filepath.Join(brain, "index"), filepath.Join(brain, "specs")) {
		content, err := readFile(file)
		if err != nil {
			continue
		}
		relative := relativeToBrain(brain, file)
		for _, key := range []string{"description", "read_if"} {
			value := strings.TrimLeftFunc(frontmatterValue(content, key), unicode.IsSpace)
			if value == "" {
				violations = append(violations, relative+": missing "+key)
			}
		}
	}
	return violations
}

func checkFrontmatterYAML(brain string) []string {
	var violations []string
	for _, file := range markdownFiles(brain) {
		content, err := readFile(file)
		if err != nil {
			continue
		}
		relative := relativeToBrain(brain, file)
		for _, problem := range frontmatterKeyProblems(content) {
			violations = append(violations, relative+": "+problem)
		}
	}
	return violations
}

func checkLinks(brain string) []string {
	var violations []string
	for _, file := range markdownFiles(brain) {
		content, err := readFile(file)
		if err != nil {
			continue
		}
		relative := relativeToBrain(brain, file)
		for _, target := range linkTargets(content) {
			if isExternalLink(target) {
				continue
			}
			if !pathExists(filepath.Dir(file) + "/" + target) {
				violations = append(violations, relative+": broken link "+target)
			}
		}
	}
	return violations
}

func linkTargets(content string) []string {
	var targets []string
	for _, line := range splitContentLines(content) {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="FindAllString treats any negative limit as find-all, so -2 behaves like -1"
		for _, match := range markdownLinkPattern.FindAllString(line, -1) {
			target := match[2 : len(match)-1]
			target = strings.TrimPrefix(target, "<")
			target = strings.TrimSuffix(target, ">")
			if fragmentStart := strings.Index(target, "#"); fragmentStart >= 0 {
				target = target[:fragmentStart]
			}
			targets = append(targets, target)
		}
	}
	return targets
}

func isExternalLink(target string) bool {
	return target == "" ||
		strings.HasPrefix(target, "http://") ||
		strings.HasPrefix(target, "https://") ||
		strings.HasPrefix(target, "mailto:")
}

func checkBrainReferences(root, brain string) []string {
	var violations []string
	for _, file := range markdownFiles(brain) {
		relative := relativeToBrain(brain, file)
		if strings.HasPrefix(relative, "plans/") {
			continue
		}
		content, err := readFile(file)
		if err != nil {
			continue
		}
		for _, target := range brainReferenceTargets(content) {
			if !isCheckableBrainReference(target) || brainReferenceExists(root, brain, file, target) {
				continue
			}
			violations = append(violations, relative+": missing reference "+target)
		}
	}
	return violations
}

func brainReferenceTargets(content string) []string {
	var tokens []string
	for _, line := range splitContentLines(content) {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="FindAllString treats any negative limit as find-all, so -2 behaves like -1"
		for _, match := range backtickReferencePattern.FindAllString(line, -1) {
			tokens = append(tokens, strings.ReplaceAll(match, "`", ""))
		}
	}
	sort.Strings(tokens)
	var targets []string
	for index, token := range tokens {
		if index > 0 && token == tokens[index-1] {
			continue
		}
		if fragmentStart := strings.Index(token, "#"); fragmentStart >= 0 {
			token = token[:fragmentStart]
		}
		targets = append(targets, token)
	}
	return targets
}

func isCheckableBrainReference(target string) bool {
	return !strings.ContainsAny(target, "<* ") &&
		hasBrainReferencePrefix(target) &&
		strings.HasSuffix(target, ".md")
}

func brainReferenceExists(root, brain, file, target string) bool {
	for _, base := range []string{filepath.Dir(file), brain, root} {
		if pathExists(base + "/" + target) {
			return true
		}
	}
	return false
}

func hasBrainReferencePrefix(target string) bool {
	for _, prefix := range []string{
		".operator-shared/", "../", "./", "specs/", "guides/", "research/", "adr/", "index/",
	} {
		if strings.HasPrefix(target, prefix) {
			return true
		}
	}
	return false
}

func checkCatalog(brain string) []string {
	var violations []string
	if !isRegularFile(filepath.Join(brain, rootCatalogName)) {
		violations = append(violations, rootCatalogName+": missing root catalog")
	}
	catalogs := catalogFiles(brain)
	catalogued, rootEntries, entryViolations := collectCatalogEntries(brain, catalogs)
	violations = append(violations, entryViolations...)
	for _, catalog := range catalogs {
		relative := relativeToBrain(brain, catalog)
		if relative == rootCatalogName {
			continue
		}
		if _, ok := rootEntries[relative]; !ok {
			violations = append(violations, relative+": not linked from catalog.md")
		}
	}
	for _, file := range markdownFiles(
		filepath.Join(brain, "guides"),
		filepath.Join(brain, "plans"),
		filepath.Join(brain, "research"),
	) {
		relative := relativeToBrain(brain, file)
		if _, ok := catalogued[relative]; !ok {
			violations = append(violations, "catalog.md: "+relative+": no catalog entry")
		}
	}
	for _, subsystem := range catalogSubsystems(brain) {
		if _, ok := catalogued[subsystem]; !ok {
			violations = append(violations, "catalog.md: "+subsystem+": no catalog entry")
		}
	}
	return violations
}

func collectCatalogEntries(
	brain string,
	catalogs []string,
) (map[string]struct{}, map[string]struct{}, []string) {
	catalogued := map[string]struct{}{}
	rootEntries := map[string]struct{}{}
	var violations []string
	for _, catalog := range catalogs {
		relative := relativeToBrain(brain, catalog)
		content, _ := readFile(catalog)
		for _, entry := range catalogEntries(content) {
			catalogued[entry] = struct{}{}
			if relative == rootCatalogName {
				rootEntries[entry] = struct{}{}
			}
			if problem := catalogEntryProblem(brain, entry); problem != "" {
				violations = append(violations, relative+": "+entry+": "+problem)
			}
		}
	}
	return catalogued, rootEntries, violations
}

func catalogEntries(content string) []string {
	var entries []string
	for _, line := range splitContentLines(content) {
		// gomutants:disable-next-line INTEGER_INCREMENT reason="FindAllString treats any negative limit as find-all, so -2 behaves like -1"
		for _, match := range catalogPathPattern.FindAllString(line, -1) {
			entry := strings.ReplaceAll(match, "`", "")
			if strings.ContainsAny(entry, "<>*") {
				continue
			}
			entries = append(entries, entry)
		}
	}
	return entries
}

func catalogEntryProblem(brain, entry string) string {
	if strings.HasSuffix(entry, "/") {
		if !isDirectory(brain + "/" + entry) {
			return "no such directory"
		}
		return ""
	}
	if !pathExists(brain + "/" + entry) {
		return "no such file"
	}
	return ""
}

func catalogSubsystems(brain string) []string {
	specsDirectory := filepath.Join(brain, "specs")
	entries, err := readDirectory(specsDirectory)
	if err != nil {
		return nil
	}
	var subsystems []string
	for _, entry := range entries {
		if entry.IsDir() {
			subsystems = append(
				subsystems,
				relativeToBrain(brain, filepath.Join(specsDirectory, entry.Name()))+"/",
			)
		}
	}
	return subsystems
}

func checkPlanCitations(brain string) []string {
	var violations []string
	for _, file := range regularFiles(filepath.Join(brain, "specs")) {
		content, err := readFile(file)
		if err != nil {
			continue
		}
		relative := relativeToBrain(brain, file)
		for index, line := range splitContentLines(content) {
			if strings.Contains(line, "plans/") {
				violations = append(violations, fmt.Sprintf(
					"%s: cites a plan (%d:%s)", relative, index+1, line,
				))
			}
		}
	}
	return violations
}

func checkReadIfStyle(brain string) []string {
	var violations []string
	for _, catalog := range catalogFiles(brain) {
		content, err := readFile(catalog)
		if err != nil {
			continue
		}
		relative := relativeToBrain(brain, catalog)
		for index, line := range splitContentLines(content) {
			if readIfRestatesPattern.MatchString(line) {
				violations = append(violations, fmt.Sprintf(
					"%s: Read If restates the description (%d: %s)", relative, index+1, line,
				))
			}
		}
	}
	return violations
}

func checkPartitionIsolation(brain string) []string {
	var violations []string
	for _, file := range markdownFiles(brain) {
		if filepath.Base(file) == "operator.md" {
			continue
		}
		content, err := readFile(file)
		if err != nil {
			continue
		}
		relative := relativeToBrain(brain, file)
		for index, line := range splitContentLines(content) {
			if strings.Contains(line, ".operator/") {
				violations = append(violations, fmt.Sprintf(
					"%s: private partition reference (%d:%s)", relative, index+1, line,
				))
			}
		}
	}
	return violations
}

func catalogFiles(brain string) []string {
	return walkRegularFiles([]string{brain}, func(path string) bool {
		return filepath.Base(path) == rootCatalogName
	})
}

func markdownFiles(roots ...string) []string {
	return walkRegularFiles(roots, func(path string) bool {
		return strings.HasSuffix(filepath.Base(path), ".md")
	})
}

func regularFiles(roots ...string) []string {
	return walkRegularFiles(roots, func(string) bool { return true })
}

func walkRegularFiles(roots []string, include func(string) bool) []string {
	var files []string
	for _, root := range roots {
		_ = walkDirectory(root, func(path string, entry fs.DirEntry, walkErr error) error {
			// checkTreeReadErrors reports the failure; continue past it so
			// unreadable directories do not hide sibling files.
			if walkErr != nil {
				return nil //nolint:nilerr // reported by checkTreeReadErrors; continue the walk
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			if include(path) {
				files = append(files, path)
			}
			return nil
		})
	}
	sort.Strings(files)
	return files
}

var readFile = func(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(content), nil
}

var readDirectory = os.ReadDir

var walkDirectory = filepath.WalkDir

func relativeToBrain(brain, path string) string {
	return strings.TrimPrefix(path, brain+string(os.PathSeparator))
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
