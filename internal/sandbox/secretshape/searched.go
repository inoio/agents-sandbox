package secretshape

import (
	"net/url"
	"slices"
	"strings"
)

// SearchedValues returns the literal secrets a decoded document holds, to be
// searched for in other content: what EntryLeaksValue takes for one, and what
// an argument list, a URL, or a header value carries under a secret's name.
func SearchedValues(node any) []string {
	values := searched(node)
	slices.Sort(values)
	return slices.Compact(values)
}

func searched(node any) []string {
	switch typed := node.(type) {
	case map[string]any:
		var values []string
		for key, child := range typed {
			values = append(values, searchedEntry(key, child)...)
		}
		return values
	case []any:
		values := searchedArguments(typed)
		for _, element := range typed {
			values = append(values, searched(element)...)
		}
		return values
	case string:
		return searchedInURL(typed)
	}
	return nil
}

func searchedEntry(key string, child any) []string {
	if IsSecretTable(key, child) {
		var values []string
		for name, value := range StringKeyedEntries(child) {
			values = append(values, searchedTableEntry(key, name, value)...)
		}
		return values
	}
	values := searched(child)
	// A list under a secret's name holds one secret per element.
	elements, isList := child.([]any)
	if !isList {
		elements = []any{child}
	}
	for _, element := range elements {
		// Another kind is the empty string here, which leaks nothing.
		text, _ := element.(string)
		if EntryLeaksValue(key, text) {
			values = append(values, text)
		}
	}
	return values
}

func searchedTableEntry(table, name string, value any) []string {
	text, isString := value.(string)
	if !isString {
		return literalStrings(value)
	}
	values := searchedInURL(text)
	if TableLeaksValue(table, map[string]any{name: text}) {
		values = append(values, text)
		if keyIsOneOf(table, headerTableKeys) && namesACredential(name) {
			values = append(values, lastWord(text)...)
		}
	}
	return values
}

// literalStrings are all strings at or below node that are no reference.
func literalStrings(node any) []string {
	var values []string
	switch typed := node.(type) {
	case map[string]any:
		for _, child := range typed {
			values = append(values, literalStrings(child)...)
		}
	case []any:
		for _, child := range typed {
			values = append(values, literalStrings(child)...)
		}
	case string:
		values = unreferenced(typed)
	}
	return values
}

// unreferenced is value unless it is empty or an explicit reference, for the
// places where a bare upper-case word is the secret itself.
func unreferenced(value string) []string {
	if value == "" || IsExplicitReference(value) {
		return nil
	}
	return []string{value}
}

// literal is value unless it may name a secret held elsewhere, as the value of
// a flag or an assignment may name a variable.
func literal(value string) []string {
	if IsReferenceValue(value) {
		return nil
	}
	return []string{value}
}

func lastWord(text string) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	return unreferenced(words[len(words)-1])
}

// namesACredential reports whether the name of a flag, header, or query
// parameter says that its value is a secret. "sig" signs an Azure URL.
func namesACredential(name string) bool {
	return looksLikeSecretShapedKey(name) || strings.EqualFold(name, "sig") ||
		slices.ContainsFunc(keySegments(name), func(segment string) bool {
			return slices.Contains(leafSecretKeyMarkers, segment)
		})
}

// searchedArguments returns the secrets of a command line's arguments: the
// value of a flag named after one, of an assignment, and of a header.
func searchedArguments(arguments []any) []string {
	var values []string
	previous := ""
	for _, argument := range arguments {
		text, _ := argument.(string)
		switch {
		case strings.HasPrefix(text, "-"):
			flag, value, _ := strings.Cut(text, "=")
			values = append(values, searchedFlagValue(flag, value)...)
		case strings.HasPrefix(previous, "-") && !strings.Contains(previous, "="):
			values = append(values, searchedFlagValue(previous, text)...)
			values = append(values, searchedPositional(text)...)
		default:
			values = append(values, searchedPositional(text)...)
		}
		previous = text
	}
	return values
}

// searchedFlagValue returns the secrets of the value given to flag.
func searchedFlagValue(flag, value string) []string {
	name := strings.TrimLeft(flag, "-")
	switch {
	case isEnvironmentFlag(name):
		return searchedPositional(value)
	case name == "H" || name == "header":
		header, text, _ := strings.Cut(value, ":")
		if headerEntryIsSafe(header, strings.TrimSpace(text)) {
			return nil
		}
		return lastWord(text)
	case namesACredential(name) && !envEntryIsSafe(name, value):
		return literal(value)
	}
	return searchedInURL(value)
}

// searchedPositional returns the secrets of an argument that states its own
// name, as NAME=value or "Name: value".
func searchedPositional(argument string) []string {
	if match := assignmentPattern.FindStringSubmatch(argument); match != nil {
		if envEntryIsSafe(match[1], match[2]) {
			return nil
		}
		return literal(match[2])
	}
	// Without a colon there is no value to find.
	name, value, _ := strings.Cut(argument, ": ")
	if namesACredential(name) {
		return lastWord(value)
	}
	return nil
}

// searchedInURL returns the password and the secret query values of a URL, and
// the user name of a web URL without a password, which then is a token.
func searchedInURL(text string) []string {
	parsed, err := url.Parse(text)
	if err != nil || parsed.Host == "" {
		return nil
	}
	var values []string
	if password, set := parsed.User.Password(); set {
		values = unreferenced(password)
	} else if parsed.Scheme == "https" || parsed.Scheme == "http" {
		values = unreferenced(parsed.User.Username())
	}
	for name, parameters := range parsed.Query() {
		if namesACredential(name) {
			for _, value := range parameters {
				values = append(values, unreferenced(value)...)
			}
		}
	}
	return values
}
