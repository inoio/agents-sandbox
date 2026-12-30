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
	maxCatalogBytes     = 22000
	maxIndexBytes       = 3000
	maxOperatorBytes    = 2400
	maxDescriptionBytes = 200
	maxReadIfBytes      = 320
)

var (
	markdownLinkPattern      = regexp.MustCompile(`\]\([^)]*\)`)
	backtickReferencePattern = regexp.MustCompile("`[^`]*\\.md[^`]*`")
	catalogPathPattern       = regexp.MustCompile("`(specs|guides|plans|index)/[^`]*`")
	readIfRestatesPattern    = regexp.MustCompile(`^[[:space:]]*- Read If: (Implementing|Reviewing|Resuming)`)
)

// Check returns every structural violation under root/.operator-shared in
// deterministic check, file, and line order.
func Check(root string) []string {
	brain := filepath.Join(root, ".operator-shared")
	if !isDirectory(brain) {
		return []string{brain + ": no such directory"}
	}
	violations := checkFrontmatter(brain)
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

func checkFrontmatter(brain string) []string {
	var violations []string
	for _, file := range markdownFiles(filepath.Join(brain, "index"), filepath.Join(brain, "specs")) {
		content, ok := readFile(file)
		if !ok {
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
		content, ok := readFile(file)
		if !ok {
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
		content, ok := readFile(file)
		if !ok {
			continue
		}
		relative := relativeToBrain(brain, file)
		for _, line := range splitContentLines(content) {
			for _, match := range markdownLinkPattern.FindAllString(line, -1) {
				target := match[2 : len(match)-1]
				target = strings.TrimPrefix(target, "<")
				target = strings.TrimSuffix(target, ">")
				if fragmentStart := strings.Index(target, "#"); fragmentStart >= 0 {
					target = target[:fragmentStart]
				}
				if target == "" ||
					strings.HasPrefix(target, "http://") ||
					strings.HasPrefix(target, "https://") ||
					strings.HasPrefix(target, "mailto:") {
					continue
				}
				resolved := filepath.Dir(file) + "/" + target
				if !pathExists(resolved) {
					violations = append(violations, relative+": broken link "+target)
				}
			}
		}
	}
	return violations
}

func checkBrainReferences(root, brain string) []string {
	var violations []string
	for _, file := range markdownFiles(brain) {
		relative := relativeToBrain(brain, file)
		if strings.HasPrefix(relative, "plans/") {
			continue
		}
		content, ok := readFile(file)
		if !ok {
			continue
		}
		var tokens []string
		for _, line := range splitContentLines(content) {
			for _, match := range backtickReferencePattern.FindAllString(line, -1) {
				tokens = append(tokens, strings.ReplaceAll(match, "`", ""))
			}
		}
		sort.Strings(tokens)
		previous := ""
		for index, token := range tokens {
			if index > 0 && token == previous {
				continue
			}
			previous = token
			target := token
			if fragmentStart := strings.Index(target, "#"); fragmentStart >= 0 {
				target = target[:fragmentStart]
			}
			if strings.ContainsAny(target, "<* ") {
				continue
			}
			if !hasBrainReferencePrefix(target) || !strings.HasSuffix(target, ".md") {
				continue
			}
			if pathExists(filepath.Dir(file)+"/"+target) ||
				pathExists(brain+"/"+target) ||
				pathExists(root+"/"+target) {
				continue
			}
			violations = append(violations, relative+": missing reference "+target)
		}
	}
	return violations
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
	content, _ := readFile(filepath.Join(brain, "catalog.md"))
	catalogued := map[string]struct{}{}
	for _, line := range splitContentLines(content) {
		for _, match := range catalogPathPattern.FindAllString(line, -1) {
			entry := strings.ReplaceAll(match, "`", "")
			if strings.ContainsAny(entry, "<>*") {
				continue
			}
			catalogued[entry] = struct{}{}
			if strings.HasSuffix(entry, "/") {
				if !isDirectory(brain + "/" + entry) {
					violations = append(violations, "catalog.md: "+entry+": no such directory")
				}
			} else if !pathExists(brain + "/" + entry) {
				violations = append(violations, "catalog.md: "+entry+": no such file")
			}
		}
	}
	for _, file := range markdownFiles(filepath.Join(brain, "guides"), filepath.Join(brain, "plans")) {
		relative := relativeToBrain(brain, file)
		if _, ok := catalogued[relative]; !ok {
			violations = append(violations, "catalog.md: "+relative+": no catalog entry")
		}
	}
	specsDirectory := filepath.Join(brain, "specs")
	entries, err := os.ReadDir(specsDirectory)
	if err == nil {
		var subsystems []string
		for _, entry := range entries {
			if entry.IsDir() {
				subsystems = append(
					subsystems,
					relativeToBrain(brain, filepath.Join(specsDirectory, entry.Name()))+"/",
				)
			}
		}
		sort.Strings(subsystems)
		for _, subsystem := range subsystems {
			if _, ok := catalogued[subsystem]; !ok {
				violations = append(violations, "catalog.md: "+subsystem+": no catalog entry")
			}
		}
	}
	return violations
}

func checkPlanCitations(brain string) []string {
	var violations []string
	for _, file := range regularFiles(filepath.Join(brain, "specs")) {
		content, ok := readFile(file)
		if !ok {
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
	content, ok := readFile(filepath.Join(brain, "catalog.md"))
	if !ok {
		return nil
	}
	var violations []string
	for index, line := range splitContentLines(content) {
		if readIfRestatesPattern.MatchString(line) {
			violations = append(violations, fmt.Sprintf(
				"catalog.md: Read If restates the description (%d: %s)", index+1, line,
			))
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
		content, ok := readFile(file)
		if !ok {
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
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry == nil || entry.IsDir() || !entry.Type().IsRegular() {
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

func readFile(path string) (string, bool) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(content), true
}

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
