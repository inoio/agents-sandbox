package secretshape

import (
	"slices"
	"strings"
)

// ArgumentsLeakValue reports whether a list of command arguments passes a
// literal credential, by the same rule as a command string (commandLeaks). A
// number following a secret-named flag is judged on its raw form, so a native
// numeric token or password is not cleared by the string rule.
func ArgumentsLeakValue(arguments []any) bool {
	words := make([]shellWord, len(arguments))
	for index, argument := range arguments {
		text, isString := argument.(string)
		if !isString && index > 0 && takesSecretValue(arguments[index-1]) && holdsRawSecretString(argument, false) {
			return true
		}
		words[index] = argumentWord(text)
	}
	return commandLeaks(words)
}

// takesSecretValue reports whether an args-list element is a secret-named flag
// whose value is the next element.
func takesSecretValue(element any) bool {
	flag, _ := element.(string)
	name, _, joined := strings.Cut(strings.TrimLeft(flag, "-"), "=")
	return strings.HasPrefix(flag, "-") && !joined && flagNamesASecret(name)
}

// SecretFlagValues are the literal values a command string passes through a
// flag that names a secret, also in a command it quotes or substitutes. They are
// sorted.
func SecretFlagValues(command string) []string {
	values := secretFlagValues(joinContinuedLines(command), quotedCommandDepth)
	slices.Sort(values)
	return slices.Compact(values)
}

func secretFlagValues(text string, depth int) []string {
	words, embedded := splitCommandLine(text)
	var values []string
	for index, word := range words {
		name, value := flagAndValue(word, words[index+1:])
		if strings.HasPrefix(word.value, "-") && flagNamesASecret(name) &&
			literalCredential(value.value) && !readsVariableOrCommand(value) {
			values = append(values, value.value)
		}
	}
	if depth == 0 {
		return values
	}
	for _, word := range words {
		// A word without a space holds no command with a flag and its value.
		if strings.ContainsAny(word.value, " \t\n") {
			embedded = append(embedded, word.value)
		}
	}
	for _, inner := range embedded {
		values = append(values, secretFlagValues(inner, depth-1)...)
	}
	return values
}

// readsVariableOrCommand reports whether a non-empty value is a shell variable,
// which a script may well spell without holding a secret, or begins as a
// command substitution the shell runs.
func readsVariableOrCommand(value shellWord) bool {
	substitutes := strings.HasPrefix(value.value, "$(") || strings.HasPrefix(value.value, "`")
	return bareVariable.MatchString(value.value) || substitutes && !value.literal[0]
}

// commandStringLeaksValue reports whether a command string passes a literal
// credential, by the same rule as an args list (commandLeaks). The string is
// read as a shell reads it, continued lines joined.
func commandStringLeaksValue(value string) bool {
	// Every rule needs a flag or a user:password@host pair, which carry their
	// '-' or '@' in the text as written.
	// gomutants:disable-next-line EXPRESSION_REMOVE,BRANCH_IF reason="only skips work the command scan would do for nothing"
	if !strings.ContainsAny(value, "-@") {
		return false
	}
	return commandTextLeaks(joinContinuedLines(value), quotedCommandDepth)
}

// quotedCommandDepth bounds how deep commandTextLeaks reads commands inside a
// command: sh -c "curl …" is one level, a config value holding it two. Deeper
// nesting is written to hide a command, which the rule does not follow.
//
// gomutants:disable-next-line INTEGER_INCREMENT reason="a deeper bound only reads nesting the tests do not reach"
const quotedCommandDepth = 4

// commandTextLeaks reports whether command text, one line or several, passes a
// literal credential in its own words or in a command inside it: one a word
// quotes (sh -c "tool …"), a $(…) substitution, or a comment. Commands inside
// are read as the shell reads them to depth levels.
func commandTextLeaks(text string, depth int) bool {
	// Every command rule needs a flag ('-') or a user:password@host pair ('@'),
	// so text carrying neither skips the whole command scan.
	// gomutants:disable-next-line EXPRESSION_REMOVE,BRANCH_IF reason="only skips work the command scan would do for nothing"
	if !strings.ContainsAny(text, "-@") {
		return false
	}
	words, embedded := splitCommandLine(text)
	if commandLeaks(words) || backgroundedCommandsLeak(text) {
		return true
	}
	if depth == 0 {
		return false
	}
	for _, word := range words {
		embedded = append(embedded, word.value)
	}
	for _, inner := range embedded {
		if commandTextLeaks(inner, depth-1) {
			return true
		}
	}
	return false
}

// backgroundedCommandsLeak reads text again with every '&' a shell would end a
// command at, inside a word too ("done&curl …"). The main reading keeps such a
// '&' as data, so an unquoted URL query stays one argument of its command;
// whichever reading finds a credential refuses the text.
func backgroundedCommandsLeak(text string) bool {
	// gomutants:disable-next-line BRANCH_IF reason="a fast path: without a '&' the second reading equals the first"
	if !strings.Contains(text, "&") {
		return false
	}
	return commandLeaks(splitBackgroundedCommandLine(text))
}

// commandLeaks reports whether the words of a command pass a literal
// credential: through a flag that names a secret, as one word
// ("--client-secret=abc") or with the next ("--access-token abc"); through an
// environment flag introducing an assignment the env-table rule does not clear
// ("-e API_KEY=abc", "--env=API_KEY=abc"); or as a curl basic-auth pair. A flag
// naming where a secret lives (--token-file, --password-stdin) passes none.
func commandLeaks(words []shellWord) bool {
	for index, word := range words {
		if flagWordLeaks(word, words[index+1:]) || userinfoWordLeaks(word) {
			return true
		}
	}
	return curlCommandLeaks(words)
}

// userinfoWordLeaks reports whether a word holds a user:password@host pair
// whose password is literal. A bare $NAME the shell does not expand
// (single-quoted, escaped, or in an args list) or one a quote or escape cuts
// ($KEY"x") is masked first, so "$s3cr3t" there is no variable reference; a ${NAME} placeholder stays, since the
// launcher substitutes it.
func userinfoWordLeaks(word shellWord) bool {
	// gomutants:disable-next-line BRANCH_IF reason="only skips work the pattern would do for nothing; it requires the '@'"
	if !strings.Contains(word.value, "@") {
		return false
	}
	masked := []byte(word.value)
	for index, character := range masked {
		if character == '$' && (word.literal[index] || word.nameHasSeam(index)) &&
			!strings.HasPrefix(word.value[index:], "${") {
			masked[index] = '_'
		}
	}
	return schemelessUserinfoLeaks(string(masked))
}

// flagWordLeaks reports whether one word is a secret-named or environment flag
// whose value, joined or the next word of the same command, leaks.
func flagWordLeaks(flag shellWord, following []shellWord) bool {
	if !strings.HasPrefix(flag.value, "-") {
		return false
	}
	name, assigned := flagAndValue(flag, following)
	switch {
	case flagNamesASecret(name):
		return literalCredential(assigned.value)
	case isEnvironmentFlag(name):
		return AssignmentLeaksValue(assigned.value)
	}
	return false
}

// flagAndValue is the name of a flag word and the value passed through it: the
// joined one, or else the next word of the same command, or else an empty one.
func flagAndValue(flag shellWord, following []shellWord) (string, shellWord) {
	name, _, joined := strings.Cut(strings.TrimLeft(flag.value, "-"), "=")
	value := flag.suffix(len(flag.value))
	switch {
	case joined:
		value = flag.suffix(strings.IndexByte(flag.value, '=') + 1)
	case !flag.endsCommand && len(following) > 0:
		value = following[0]
	}
	return name, value
}
