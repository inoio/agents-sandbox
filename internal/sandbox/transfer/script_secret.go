package transfer

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// SecretCertainty is how surely a script holds a secret by the screen's rules.
// Certain and nothing are the screen's decisions; the question about a script
// decides about an unsure find.
type SecretCertainty int

const (
	// SecretNothing holds none of the screen's shapes.
	SecretNothing SecretCertainty = iota
	// SecretUnsure is a word that could be a literal token behind a `${VAR:+…`
	// of a secret-named variable, or a command-substitution fallback of a
	// key-like variable: nothing says what it is, and the question about the
	// script decides it.
	SecretUnsure
	// SecretCertain is a known token shape, a literal that a secret-named name
	// holds, or a webhook URL: the script stays out whichever the user says.
	SecretCertain
)

// ScriptSecret is what the secret screen read of a script. A certain or unsure
// find reports its line; an unsure find also names the key-like variable to
// name the value by.
type ScriptSecret struct {
	// Certainty says how surely the script holds a secret.
	Certainty SecretCertainty
	// Line is the 1-based line of the find, 0 if none, Text that line as it is
	// on an unsure find, shown only on request, and Variable the key-like
	// variable the value is named by in `env.secret.yaml`.
	Line     int
	Text     string
	Variable string
}

// secretFallback is the fallback of a key-like variable that starts a command
// substitution, quoted or not. Its body is not read.
var secretFallback = regexp.MustCompile(
	`(?i)\$\{([A-Z0-9_]*(?:password|passwd|token|secret|api_?key)[A-Z0-9_]*):?[-=]\s*['"]?\$\(`)

// secretAssignmentBefore matches a secret-named assignment ending the text
// before an alternate find, within one statement.
var secretAssignmentBefore = regexp.MustCompile(
	`(?i)(password|passwd|token|secret|api_?key)\w*=[^;&|]*$`)

// ScriptSecretOf applies the screen's rules to a script's content. The shell
// rules split the finds by certainty as the issue decided; the code rules find
// what they found before, all of it certain.
func ScriptSecretOf(content []byte, shell bool) ScriptSecret {
	classify := codeFind
	if shell {
		classify = shellFind
	}
	text := string(content)
	certainty, variable := classify(text)
	if certainty == SecretNothing {
		return ScriptSecret{}
	}
	for number, line := range strings.Split(text, "\n") {
		if lineCertainty, lineVariable := classify(line); lineCertainty == certainty {
			secret := ScriptSecret{Certainty: certainty, Line: number + 1, Text: "", Variable: ""}
			if certainty == SecretUnsure {
				secret.Text, secret.Variable = line, lineVariable
			}
			return secret
		}
	}
	return ScriptSecret{Certainty: certainty, Line: 0, Text: "", Variable: variable}
}

// codeFind is the secret screen of python and node content as a verdict.
func codeFind(text string) (SecretCertainty, string) {
	withoutReferences := quotedOrReference.ReplaceAll([]byte(text), []byte("${1}"))
	if secretshape.TextLeaksSecret(withoutReferences) || secretLiteral.MatchString(text) ||
		holdsWebhook(string(withoutReferences)) {
		return SecretCertain, ""
	}
	// gomutants:disable-next-line RETURN_ZERO reason="SecretNothing is the zero value of SecretCertainty"
	return SecretNothing, ""
}

// shellFind classifies the shell screen's finds: a known shape is certain, and
// each alternate find is certain after a secret-named assignment on its line,
// else unsure; a command-substitution fallback of a key-like variable is
// unsure.
func shellFind(text string) (SecretCertainty, string) {
	if secretshape.TextLeaksSecret([]byte(text)) || secretAssignment.MatchString(text) ||
		holdsExpansionSecret(text) || holdsWebhook(text) {
		return SecretCertain, ""
	}
	unsure, variable := false, ""
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit means all matches"
	for _, match := range secretAlternate.FindAllStringSubmatchIndex(text, -1) {
		if !alternateOperandHoldsToken(text[match[2]:match[3]]) {
			continue
		}
		matchStart := match[0]
		// gomutants:disable-next-line INTEGER_INCREMENT reason="HasPrefix and alternateVariable read the same from the prefix up to the operand"
		matched := text[matchStart:match[1]]
		// gomutants:disable-next-line INTEGER_INCREMENT reason="the whole match lies on one line, so its end finds the same line start"
		lineStart := lineStartAt(text, match[0])
		if !strings.HasPrefix(matched, "${") ||
			secretAssignmentBefore.MatchString(text[lineStart:match[0]]) {
			return SecretCertain, ""
		}
		if !unsure {
			variable = alternateVariable(matched)
		}
		unsure = true
	}
	if unsure {
		return SecretUnsure, variable
	}
	if match := secretFallback.FindStringSubmatch(text); match != nil {
		return SecretUnsure, match[1]
	}
	// gomutants:disable-next-line RETURN_ZERO reason="SecretNothing is the zero value of SecretCertainty"
	return SecretNothing, ""
}

// alternateOperandHoldsToken reports whether an alternate operand holds a word
// of eight or more characters with a letter and a digit.
func alternateOperandHoldsToken(operand string) bool {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit means all matches"
	return slices.ContainsFunc(tokenWord.FindAllStringSubmatch(operand, -1), func(word []string) bool {
		token := word[1]
		return strings.ContainsFunc(token, unicode.IsDigit) && strings.ContainsFunc(token, unicode.IsLetter)
	})
}

// alternateVariable is the secret-named variable of an alternate find.
func alternateVariable(matched string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(matched, "${"), "+")
	return strings.TrimSuffix(name, ":")
}

// lineStartAt is the offset of the line the offset is on.
func lineStartAt(text string, offset int) int {
	return strings.LastIndexByte(text[:offset], '\n') + 1
}
