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

// ScriptSecret is what the secret screen read of a script. A find reports its
// line when a single line holds it; an unsure find also names the key-like
// variable to name the value by.
type ScriptSecret struct {
	// Certainty says how surely the script holds a secret.
	Certainty SecretCertainty
	// Line is the 1-based line of a find on a single line, 0 if none or when
	// only the whole script matches, Text that line as it is on an unsure find,
	// shown only on request, and Variable the key-like variable the value is
	// named by in `env.secret.yaml`.
	Line     int
	Text     string
	Variable string
}

// secretFallback is the fallback of a key-like variable that starts a command
// substitution, quoted or not. Its body is not read.
var secretFallback = regexp.MustCompile(
	`(?i)\$\{([A-Z0-9_]*(?:password|passwd|token|secret|api_?key)[A-Z0-9_]*):?[-=]\s*['"]?\$\(`)

// secretNamedAssignment matches an assignment to a secret-named variable,
// plain or behind export or local.
var secretNamedAssignment = regexp.MustCompile(
	`(?i)(?:^|[^A-Za-z0-9_$])(?:(?:export|local)[ \t]+)?` +
		`[A-Za-z0-9_]*(?:password|passwd|token|secret|api_?key)[A-Za-z0-9_]*=`)

// ScriptSecretOf applies the screen's rules to a script's content. The shell
// rules split the finds by certainty as the issue decided; the code rules find
// what they found before, all of it certain.
func ScriptSecretOf(content []byte, shell bool) ScriptSecret {
	text := string(content)
	if !shell {
		if codeFind(text) != SecretCertain {
			return ScriptSecret{}
		}
		return ScriptSecret{
			Certainty: SecretCertain,
			Line: firstLine(text, func(line string) bool {
				return codeFind(line) == SecretCertain
			}),
			Text:     "",
			Variable: "",
		}
	}
	certainty, variable, offset := shellFind(text)
	if certainty == SecretNothing {
		return ScriptSecret{}
	}
	if certainty == SecretUnsure {
		line, lineText := lineAt(text, offset)
		return ScriptSecret{Certainty: SecretUnsure, Line: line, Text: lineText, Variable: variable}
	}
	return ScriptSecret{
		Certainty: SecretCertain,
		Line: firstLine(text, func(line string) bool {
			lineCertainty, _, _ := shellFind(line)
			return lineCertainty == SecretCertain
		}),
		Text:     "",
		Variable: "",
	}
}

// firstLine is the 1-based line of the first line matches accepts, or 0 if
// none does.
func firstLine(text string, matches func(string) bool) int {
	return slices.IndexFunc(strings.Split(text, "\n"), matches) + 1
}

// lineAt is the 1-based line and its text at offset.
func lineAt(text string, offset int) (int, string) {
	lineStart := strings.LastIndexByte(text[:offset], '\n') + 1
	line, _, _ := strings.Cut(text[lineStart:], "\n")
	return strings.Count(text[:offset], "\n") + 1, line
}

// codeFind is the secret screen of python and node content as a verdict.
func codeFind(text string) SecretCertainty {
	withoutReferences := quotedOrReference.ReplaceAll([]byte(text), []byte("${1}"))
	if secretshape.TextLeaksSecret(withoutReferences) || secretLiteral.MatchString(text) ||
		holdsWebhook(string(withoutReferences)) {
		return SecretCertain
	}
	// gomutants:disable-next-line RETURN_ZERO reason="SecretNothing is the zero value of SecretCertainty"
	return SecretNothing
}

// shellFind classifies the shell screen's finds: a known shape is certain, an
// alternate find's token before the first statement separator is certain, one
// only after it is certain when the rest of the operand assigns to a
// secret-named variable and unsure otherwise; a command-substitution fallback
// of a key-like variable is unsure. An unsure find reports its match offset.
func shellFind(text string) (SecretCertainty, string, int) {
	if secretshape.TextLeaksSecret([]byte(text)) || secretAssignment.MatchString(text) ||
		holdsExpansionSecret(text) || holdsWebhook(text) {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the caller reads the offset only for an unsure find"
		return SecretCertain, "", 0
	}
	certainty, variable := SecretNothing, ""
	var offset int
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any negative limit means all matches"
	for _, match := range secretAlternate.FindAllStringSubmatchIndex(text, -1) {
		operand := text[match[2]:match[3]]
		if !alternateOperandHoldsToken(operand) {
			continue
		}
		cut := statementCut(operand)
		if alternateOperandHoldsToken(operand[:cut]) {
			// gomutants:disable-next-line INTEGER_INCREMENT,RETURN_ZERO reason="the caller reads the offset only for an unsure find"
			return SecretCertain, "", match[0]
		}
		if secretNamedAssignment.MatchString(operand[cut:]) {
			// gomutants:disable-next-line INTEGER_INCREMENT,RETURN_ZERO reason="the caller reads the offset only for an unsure find"
			return SecretCertain, "", match[0]
		}
		if certainty == SecretNothing {
			certainty, variable, offset = SecretUnsure, alternateVariable(text[match[0]:match[2]]), match[0]
		}
	}
	if match := secretFallback.FindStringSubmatchIndex(text); match != nil {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="an alternate and fallback match cannot begin at the same offset"
		if certainty == SecretNothing || match[0] < offset {
			certainty, variable, offset = SecretUnsure, text[match[2]:match[3]], match[0]
		}
	}
	return certainty, variable, offset
}

// statementCut is the offset of the operand's first statement separator, or
// its length if it holds none.
func statementCut(operand string) int {
	if cut := strings.IndexAny(operand, ";|&"); cut >= 0 {
		return cut
	}
	return len(operand)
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

// alternateVariable is the secret-named variable of an alternate find, read
// from the match up to its operand.
func alternateVariable(prefix string) string {
	name, _, _ := strings.Cut(prefix[strings.LastIndex(prefix, "${")+2:], "+")
	return strings.TrimSuffix(name, ":")
}
