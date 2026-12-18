package readback

import (
	"regexp"
	"strings"
)

// curlUserFlag matches curl's basic-auth flags: -u/--user for the server and
// -U/--proxy-user for the proxy, as a long flag or a short one, after a cluster
// of curl's argument-free short flags (-su, -4u, -LOu, -sualice:pass) and with
// its value separate or joined (-ualice:pass), which may span lines when
// quoted. A flag that takes an argument ends a cluster, so -HUser-Agent:x is a
// header, not a user.
var curlUserFlag = regexp.MustCompile(
	`(?s)^(?:--(?:user|proxy-user)(?:=(.*))?|-[0-46aBfgGIijJklLMNnOpqRsSvVZ#:]*[uU](.*))$`,
)

// quotedCommandDepth bounds how deep curlTextLeaks reads commands quoted inside
// a command: sh -c "curl …" is one level, a config value holding it two.
//
// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="the bound only limits how much nesting is read; any small depth reads the realistic cases"
const quotedCommandDepth = 2

// curlTextLeaks reports whether command text, one line or several, passes a
// literal curl password,
// in its own words or in a command inside it: one a word quotes (sh -c
// "curl …"), a $(…) substitution, or a comment. Commands inside are read to
// depth levels.
func curlTextLeaks(line string, depth int) bool {
	words, embedded := splitCommandLine(line)
	if curlCommandLeaks(words) {
		return true
	}
	if depth == 0 {
		return false
	}
	for _, word := range words {
		embedded = append(embedded, word.value)
	}
	for _, text := range embedded {
		if curlTextLeaks(text, depth-1) {
			return true
		}
	}
	return false
}

// curlCommandLeaks reports whether the words of one command pass a literal
// user:password pair to a curl basic-auth flag. The flags mean a user name only
// to curl (docker's -u 1000:1000 is a uid and gid), so a flag counts only after
// a word naming curl and up to the end of that command.
func curlCommandLeaks(words []shellWord) bool {
	inCurl := false
	for index, word := range words {
		if inCurl && curlFlagLeaks(word, words[index+1:]) {
			return true
		}
		inCurl = (inCurl || namesCurl(word.value)) && !word.endsCommand
	}
	return false
}

// curlFlagLeaks reports whether one word of a curl command is a basic-auth flag
// with a literal password, joined or in the next word of the same command.
func curlFlagLeaks(flag shellWord, following []shellWord) bool {
	match := curlUserFlag.FindStringSubmatch(flag.value)
	if match == nil {
		return false
	}
	joined := match[1] + match[2]
	// --user= passes an empty value; only a flag without one takes the next word.
	if joined != "" || strings.Contains(flag.value, "=") {
		return basicAuthPairLeaks(flag.suffix(len(flag.value) - len(joined)))
	}
	return !flag.endsCommand && len(following) > 0 && basicAuthPairLeaks(following[0])
}

// namesCurl reports whether a command word runs curl, by name or by path
// ("curl", "/usr/bin/curl"). A Windows path loses its backslashes to the
// shell's escaping ("C:toolscurl.exe"), so any word ending in curl.exe counts.
func namesCurl(word string) bool {
	return word[strings.LastIndex(word, "/")+1:] == "curl" || strings.HasSuffix(word, "curl.exe")
}

// basicAuthPairLeaks reports whether a user:password word carries a literal
// password: any that is not empty and not a placeholder, nor one expansion the
// shell replaces as a whole ($PASS, "${PASS}", $(pass show api)). A word without a colon names a user only. A password may look
// like a flag or a path: after -u it is still the password.
func basicAuthPairLeaks(pair shellWord) bool {
	colon := pairColon(pair)
	if colon == -1 {
		return false
	}
	password := pair.value[colon+1:]
	switch {
	case password == "" || wholePlaceholder.MatchString(password) || documentationPlaceholder.MatchString(password):
		return false
	case isWholeExpansion(pair.suffix(colon + 1)):
		return false
	}
	return true
}

// wholePlaceholder matches a password that is one config placeholder, which the
// launcher or the agent substitutes before the command runs: ${NAME},
// {env:NAME}, or {file:path}.
var wholePlaceholder = regexp.MustCompile(`^(?:\$\{[A-Za-z_][A-Za-z0-9_]*\}|\{(?:env|file):[^{}]+\})$`)

// documentationPlaceholder matches a password that only stands for one in
// documentation: <password>, ***, ..., xxx, or a Windows %VARIABLE%.
var documentationPlaceholder = regexp.MustCompile(`^(?:<[^<>]*>|[*.]+|[xX]+|%[A-Za-z_][A-Za-z0-9_]*%)$`)

// pairColon returns the index of the colon separating user and password, or
// -1. A colon inside a ${…} or $(…) expansion the shell runs belongs to the
// expansion (${USER:-admin}, $(op read op://…)), not to the pair.
func pairColon(pair shellWord) int {
	for index := 0; index < len(pair.value); index++ {
		switch end := expansionEnd(pair, index); {
		case end != index:
			if end == -1 {
				return -1
			}
			index = end
		case pair.value[index] == ':':
			return index
		}
	}
	return -1
}
