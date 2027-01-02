package readback

import (
	"regexp"
	"strings"
)

// PiConfigValue is one pi config value as pi's own parser reads it
// (@earendil-works/pi-coding-agent@1.12.0, dist/core/resolve-config-value.js):
// a leading "!" names a shell command pi runs and caches, everything else is a
// template of literal text and env-var references.
type PiConfigValue struct {
	// Command marks the leading "!": pi runs the value as a shell command, so
	// no part of it is a literal to hold or a reference to declare.
	//exhaustruct:optional
	Command bool
	// Refs are the env-var names pi interpolates, in order. `$NAME` and
	// `${NAME}` interpolate; a dollar sign whose next character is none of
	// `$`, `!`, and a variable name is literal text.
	Refs []string
	// Literals are the text pi keeps, escapes intact: `$$` yields `$` and `$!`
	// yields `!` when pi resolves the template, and PiUnescape turns them.
	Literals []string
}

// piReferenceToken matches pi's interpolation: the "$$" and "$!" escapes, which
// stay literal until PiUnescape resolves them, and the `${NAME}` and `$NAME`
// references. Names of the wrong shape stay in the literal text, as pi's
// resolver keeps them.
var piReferenceToken = regexp.MustCompile(`\$\$|\$!|\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Za-z_][A-Za-z0-9_]*`)

// ParsePiConfigValue lexes value the way pi resolves a config value: leading
// "!" for a shell command, `$$`/`$!` escapes, and `$NAME`/`${NAME}`
// interpolations from the process environment, whose invalid spellings stay
// literal. The order of the fields follows the scan.
func ParsePiConfigValue(value string) PiConfigValue {
	if strings.HasPrefix(value, "!") {
		return PiConfigValue{Command: true, Refs: nil, Literals: nil}
	}
	return ParsePiTemplateText(value)
}

// ParsePiTemplateText lexes text pi holds as one template: a value's leading
// "!" names a shell command, which only the first character of a whole value
// marks, so text that follows a prefix the import keeps has no command to
// name. The `$$`/`$!` escapes and `$NAME`/`${NAME}` interpolations read as
// ParsePiConfigValue's do, with Command always false.
func ParsePiTemplateText(value string) PiConfigValue {
	parsed := PiConfigValue{Command: false, Refs: nil, Literals: nil}
	position := 0
	// gomutants:disable-next-line INTEGER_INCREMENT reason="regexp FindAllStringIndex treats any negative limit as every match"
	for _, match := range piReferenceToken.FindAllStringIndex(value, -1) {
		if match[0] > position {
			parsed.Literals = append(parsed.Literals, value[position:match[0]])
		}
		parsed.addPiToken(value[match[0]:match[1]])
		position = match[1]
	}
	if position < len(value) {
		parsed.Literals = append(parsed.Literals, value[position:])
	}
	return parsed
}

// addPiToken records one match: an escape into the literal text, a reference
// as interpolation.
func (v *PiConfigValue) addPiToken(token string) {
	switch {
	case token == "$$" || token == "$!":
		v.Literals = append(v.Literals, token)
	case strings.HasPrefix(token, "${"):
		v.Refs = append(v.Refs, token[2:len(token)-1])
	default:
		v.Refs = append(v.Refs, token[1:])
	}
}

// PiConfigRefs returns the env-var names of the tokens pi's own resolver
// interpolates in text, escapes kept literal, whatever surrounds them. The
// reference screen of a config file whose references it cannot decode names
// the variable names of its text through here, beside its closed-form scan.
func PiConfigRefs(text string) []string {
	var refs []string
	// gomutants:disable-next-line INTEGER_INCREMENT reason="regexp FindAllString treats any negative limit as every match"
	for _, token := range piReferenceToken.FindAllString(text, -1) {
		switch {
		case token == "$$" || token == "$!":
		case strings.HasPrefix(token, "${"):
			refs = append(refs, token[2:len(token)-1])
		default:
			refs = append(refs, token[1:])
		}
	}
	return refs
}

// PiUnescape resolves pi's $$ and $! escapes in one literal.
func PiUnescape(text string) string { return strings.NewReplacer("$$", "$", "$!", "!").Replace(text) }

// piLiteralPart returns what a pi value holds beside its references. It is
// empty for a "!" command, which pi runs.
func piLiteralPart(value string) string {
	parsed := ParsePiConfigValue(value)
	return strings.TrimSpace(strings.Join(parsed.Literals, ""))
}

// piIsReference reports whether pi reads value without it holding a literal.
func piIsReference(value string) bool {
	return piLiteralPart(value) == ""
}
