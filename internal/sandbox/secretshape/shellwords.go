package secretshape

import (
	"regexp"
	"sort"
	"strings"
)

// joinContinuedLines removes each backslash-newline the shell reads as a line
// continuation, so "alice:\<newline>pw" becomes the one word "alice:pw". Only a
// newline after an odd run of backslashes continues: in an even run the
// backslashes escape each other and the line ends.
func joinContinuedLines(text string) string {
	var joined strings.Builder
	escaped := false
	for index := 0; index < len(text); index++ {
		character := text[index]
		if character == '\\' && !escaped {
			if lineBreak := lineBreakAt(text[index+1:]); lineBreak != "" {
				index += len(lineBreak)
				continue
			}
		}
		escaped = character == '\\' && !escaped
		joined.WriteByte(character)
	}
	return joined.String()
}

// lineBreakAt returns the line break text starts with, or "".
func lineBreakAt(text string) string {
	for _, lineBreak := range []string{"\n", "\r\n"} {
		if strings.HasPrefix(text, lineBreak) {
			return lineBreak
		}
	}
	return ""
}

// shellWord is one word of a command as the program receives it: value has
// its quotes and escapes removed, and literal marks, for each byte of value,
// whether a '$' there stays literal (single-quoted, escaped, or passed without
// a shell) rather than expanding.
//
// seams holds the byte offsets where an unquoted run meets a quoted or escaped
// one, an empty quote included, so $KEY"" and $KEY"x" differ from "$KEY".
type shellWord struct {
	value       string
	literal     []bool
	seams       []int
	endsCommand bool
}

// argumentWord is an args-list element: no shell runs it, so every byte is
// literal and nothing in it separates commands.
func argumentWord(argument string) shellWord {
	var builder wordBuilder
	builder.add(argument, true)
	return builder.word(false)
}

// slice is the part of the word from byte offset from up to to, with its
// literal marks and the seams inside it.
func (w shellWord) slice(from, to int) shellWord {
	var seams []int
	for _, seam := range w.seams {
		if seam >= from && seam <= to {
			seams = append(seams, seam-from)
		}
	}
	return shellWord{value: w.value[from:to], literal: w.literal[from:to], seams: seams, endsCommand: w.endsCommand}
}

// suffix is the word's tail from byte offset, with its literal marks.
func (w shellWord) suffix(offset int) shellWord {
	return w.slice(offset, len(w.value))
}

// hasInnerSeam reports whether a quoted or escaped run starts or ends inside
// the word, not at its edges.
func (w shellWord) hasInnerSeam() bool {
	for _, seam := range w.seams {
		if seam > 0 && seam < len(w.value) {
			return true
		}
	}
	return false
}

// wordBuilder accumulates one shell word byte by byte.
type wordBuilder struct {
	value   []byte
	literal []bool
	seams   []int
}

// seam records that a quoted or escaped run starts or ends at the current end
// of the word.
func (b *wordBuilder) seam() {
	b.seams = append(b.seams, len(b.value))
}

// addEscaped appends the character a backslash escaped, as a literal run.
func (b *wordBuilder) addEscaped(character string) {
	b.seam()
	b.add(character, true)
	b.seam()
}

// add appends text to the word with the given literalness.
func (b *wordBuilder) add(text string, literal bool) {
	b.value = append(b.value, text...)
	for range len(text) {
		b.literal = append(b.literal, literal)
	}
}

func (b *wordBuilder) word(endsCommand bool) shellWord {
	return shellWord{value: string(b.value), literal: b.literal, seams: b.seams, endsCommand: endsCommand}
}

// splitCommandLine splits command text into shell words the way a POSIX shell
// does: whitespace outside quotes separates words; single quotes keep their
// content literal; double quotes keep it, with a backslash escaping '"', '\',
// '$' and '`'; a backslash outside quotes escapes the next character; a
// newline, ';', '|', '&&', a lone '&', an unclosed '`', '(' and ')' outside
// quotes end a command; and a '#' opening a word starts a comment to the end of
// its line. A '&' inside a word is data, as in a URL query, and a $(…) or `…`
// substitution is part of its word, as the shell passes its output. A '$' marks literal unless an
// expansion follows it. A quote with no closing partner is an ordinary
// character, so an apostrophe in prose ("Don't") does not swallow the rest.
//
// The second result is the text inside that may hold a command of its
// own: the body of each $(…) or `…` substitution and the comment, which may document
// one.
func splitCommandLine(line string) ([]shellWord, []string) {
	return splitShellCommands(line, false)
}

// splitBackgroundedCommandLine splits line as splitCommandLine does, except
// that every unquoted, unescaped '&' outside a redirection ends a command, as a
// POSIX shell reads one inside a word ("done&curl …").
func splitBackgroundedCommandLine(line string) []shellWord {
	words, _ := splitShellCommands(line, true)
	return words
}

func splitShellCommands(line string, inWordAmpersandEndsCommand bool) ([]shellWord, []string) {
	var words []shellWord
	var embedded []string
	var builder wordBuilder
	scanner := newShellScanner(line)
	inWord := false
	endWord := func(endsCommand bool) {
		if inWord {
			words = append(words, builder.word(endsCommand))
			builder, inWord = wordBuilder{value: nil, literal: nil, seams: nil}, false
		} else if endsCommand && len(words) > 0 {
			words[len(words)-1].endsCommand = true
		}
	}
	for index := 0; index < len(line); index++ {
		character := line[index]
		switch {
		case character == '`' && closingBacktick(line, index) != -1:
			inWord = true
			closing := closingBacktick(line, index)
			builder.add(line[index:closing+1], false)
			embedded = append(embedded, line[index+1:closing])
			index = closing
		case strings.HasPrefix(line[index:], "$(") && scanner.end(index+1) != -1:
			inWord = true
			closing := scanner.end(index + 1)
			builder.add(line[index:closing+1], false)
			embedded = append(embedded, line[index+2:closing])
			index = closing
		case strings.HasPrefix(line[index:], "$'") || strings.HasPrefix(line[index:], `$"`):
			// bash's $'…' and $"…" quote like '…' and "…"; the '$' is not passed.
		case character == '\'' || character == '"':
			inWord = true
			index = builder.addQuoted(scanner, index)
		case character == '\\' && index+1 < len(line):
			inWord = true
			builder.addEscaped(line[index+1 : index+2])
			index++
		case strings.IndexByte(" \t\r", character) >= 0:
			endWord(false)
		case strings.IndexByte("<>", character) >= 0 || strings.HasPrefix(line[index:], "&>"):
			// A redirection (<, >, >>, 2>&1, &>, <<) separates words, not commands.
			endWord(false)
			if strings.HasPrefix(line[index+1:], "&") || strings.HasPrefix(line[index+1:], "|") {
				index++
			}
		case character == '#' && !inWord:
			// A comment runs to the end of its line; no word is open here.
			comment, _, _ := strings.Cut(line[index+1:], "\n")
			embedded = append(embedded, comment)
			index += len(comment)
		case strings.IndexByte(";|`()\n", character) >= 0,
			character == '&' && (!inWord || inWordAmpersandEndsCommand || strings.HasPrefix(line[index+1:], "&")):
			endWord(true)
		default:
			inWord = true
			builder.add(line[index:index+1], dollarStaysLiteral(character, line[index+1:]))
		}
	}
	endWord(false)
	return words, embedded
}

// addQuoted adds the quoted string opening at line[start] to the word and
// returns the index of its closing quote, or adds the quote as an ordinary
// character and returns start when it has no partner.
func (b *wordBuilder) addQuoted(scanner *shellScanner, start int) int {
	closing := scanner.end(start)
	if closing == -1 {
		b.add(scanner.line[start:start+1], true)
		return start
	}
	b.seam()
	b.addQuotedContent(scanner.line[start+1:closing], scanner.line[start] == '\'')
	b.seam()
	return closing
}

// addQuotedContent adds the content of a quoted string: single-quoted content
// is literal as written; double-quoted content expands '$' unless a backslash
// escapes it, and the backslash before '"', '\', '$' or '`' is removed.
func (b *wordBuilder) addQuotedContent(content string, singleQuoted bool) {
	if singleQuoted {
		b.add(content, true)
		return
	}
	for index := 0; index < len(content); index++ {
		// addQuoted skips the character after a backslash, so one never ends content.
		if content[index] == '\\' && strings.IndexByte("\"\\$`", content[index+1]) >= 0 {
			b.add(content[index+1:index+2], true)
			index++
			continue
		}
		b.add(content[index:index+1], dollarStaysLiteral(content[index], content[index+1:]))
	}
}

// expansionStarts holds what may follow a '$' for the shell to expand it: a
// name, a positional or special parameter, ${…}, or $(…).
const expansionStarts = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_0123456789{(?#@*$!-"

// dollarExpands reports whether a '$' followed by rest is an expansion. Any
// other '$' ("$" alone, "$ ", a '$' closing a quoted string) is passed as is.
// The result means something only for a '$'.
func dollarExpands(rest string) bool {
	return rest != "" && strings.IndexByte(expansionStarts, rest[0]) >= 0
}

// dollarStaysLiteral is the literal mark of the byte character followed by
// rest: true only for a '$' that no expansion follows, so a byte that is not a
// '$' (a backtick before a space included) is never marked.
func dollarStaysLiteral(character byte, rest string) bool {
	return character == '$' && !dollarExpands(rest)
}

// nameHasSeam reports whether a quoted or escaped run starts or ends inside
// the variable name after the '$' at word.value[dollar] ($KEY"x" names KEYx).
// The seams ascend, so one binary search finds the only one that can lie there.
func (w shellWord) nameHasSeam(dollar int) bool {
	end := dollar + 1
	for end < len(w.value) && (w.value[end] == '_' || w.value[end] >= '0' && w.value[end] <= '9' ||
		w.value[end] >= 'A' && w.value[end] <= 'Z' || w.value[end] >= 'a' && w.value[end] <= 'z') {
		end++
	}
	first := sort.SearchInts(w.seams, dollar+1)
	return first < len(w.seams) && w.seams[first] < end
}

// expansionEnd returns the index of the last byte of the ${…}, $(…) or `…`
// expansion at word.value[start], start when none begins there, or -1 when it
// never closes.
func expansionEnd(word shellWord, start int) int {
	if word.literal[start] {
		return start
	}
	text := word.value[start:]
	switch {
	case strings.HasPrefix(text, "${"):
		return offsetOrUnclosed(start, strings.IndexByte(text, '}'))
	case strings.HasPrefix(text, "$("):
		return offsetOrUnclosed(start, newShellScanner(text).end(1))
	case text[0] == '`' && closingBacktick(text, 0) != -1:
		return start + closingBacktick(text, 0)
	}
	return start
}

// offsetOrUnclosed shifts an index found in a suffix by the suffix's start,
// keeping -1, which means the opener never closes.
func offsetOrUnclosed(start, index int) int {
	if index == -1 {
		return -1
	}
	return start + index
}

// shellParameter is a whole $NAME, positional, or special parameter.
var shellParameter = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*|[0-9?#@*$!-])$`)

// bracedOperator matches the start of a ${…} expansion: the name and any
// default (-, =), alternative (+), or unset-error (?) operator, with or
// without ':'.
var bracedOperator = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*(?::?[-=+?])?`)

// isWholeExpansion reports whether the word is one expansion the shell
// replaces entirely, with nothing literal in or around it: $NAME, a braced
// reference, or $(…).
func isWholeExpansion(word shellWord) bool {
	switch {
	case word.value == "" || word.literal[0]:
		return false
	case strings.HasPrefix(word.value, "${"):
		return isBracedReference(word)
	case strings.HasPrefix(word.value, "$("), word.value[0] == '`':
		return expansionEnd(word, 0) == len(word.value)-1
	}
	return shellParameter.MatchString(word.value) && !word.hasInnerSeam()
}

// isBracedReference reports whether a ${…} word yields no literal text: a
// plain ${NAME}, one failing with a message when unset (${NAME:?message}), or
// one whose operand is empty or itself a whole expansion (${NAME:-$OTHER},
// ${NAME:-$(pass show api)}). A literal operand (${PASS:-s3cret}) is a
// password written into the command.
func isBracedReference(word shellWord) bool {
	start := bracedOperator.FindString(word.value)
	last := len(word.value) - 1
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="isWholeExpansion passes only a ${ word; without a name the operand check refuses it too"
	if start == "" || word.value[last] != '}' {
		return false
	}
	operand := word.slice(len(start), last)
	operand.endsCommand = false
	if strings.HasSuffix(start, "?") {
		return !strings.Contains(operand.value, "}")
	}
	return operand.value == "" || isWholeExpansion(operand)
}

// shellScanner finds where the quoted strings and $(…) substitutions of one
// command text end, as a POSIX shell reads them: inside a substitution quotes
// and nested substitutions are read in turn, and inside double quotes a
// substitution is read whole, so a quote or parenthesis inside either does not
// end the outer one. It remembers each result, so every opener is read once
// and unclosed openers cost a single pass.
type shellScanner struct {
	line string
	ends map[int]int
}

func newShellScanner(line string) *shellScanner {
	return &shellScanner{line: line, ends: map[int]int{}}
}

// end returns the index of the character closing the quote or substitution
// opening at line[start]: a '\” or '"', or the '(' of "$(". It returns -1
// when the opener never closes.
func (s *shellScanner) end(start int) int {
	// gomutants:disable-next-line BRANCH_IF reason="the remembered result only saves rescanning; a rescan returns the same index"
	if end, known := s.ends[start]; known {
		return end
	}
	end := s.scan(start)
	s.ends[start] = end
	return end
}

func (s *shellScanner) scan(start int) int {
	opener := s.line[start]
	if opener == '\'' {
		closing := strings.IndexByte(s.line[start+1:], '\'')
		if closing == -1 {
			return -1
		}
		return start + 1 + closing
	}
	nesting := 0
	for index := start + 1; index < len(s.line); index++ {
		character := s.line[index]
		switch {
		case character == '\\':
			index++
		case opener == '"' && character == '"':
			return index
		case s.substitutionOpensAt(index):
			if index = s.substitutionEnd(index); index == -1 {
				return -1
			}
		case opener == '(' && (character == '\'' || character == '"'):
			index = max(index, s.end(index))
		case opener == '(' && character == '#' && opensWord(s.line, index):
			// A comment opening a word runs to the end of its line; a ')' in it
			// does not close the substitution.
			if index = s.commentEnd(index); index == -1 {
				return -1
			}
		case character == '(':
			nesting++
		case opener == '(' && character == ')':
			if nesting == 0 {
				return index
			}
			nesting--
		}
	}
	return -1
}

// substitutionOpensAt reports whether a $(…) or a closed `…` substitution
// opens at line[index].
func (s *shellScanner) substitutionOpensAt(index int) bool {
	return strings.HasPrefix(s.line[index:], "$(") ||
		s.line[index] == '`' && closingBacktick(s.line, index) != -1
}

// substitutionEnd returns the index of the last byte of the substitution that
// opens at line[index], or -1 when a $(…) never closes.
func (s *shellScanner) substitutionEnd(index int) int {
	if s.line[index] == '`' {
		return closingBacktick(s.line, index)
	}
	return s.end(index + 1)
}

// commentEnd returns the index of the newline ending the comment that opens at
// line[start], or -1 when the text ends first.
func (s *shellScanner) commentEnd(start int) int {
	newline := strings.IndexByte(s.line[start:], '\n')
	if newline == -1 {
		return -1
	}
	return start + newline
}

// opensWord reports whether line[index] starts a word: the byte before it is
// a blank or an operator that no backslash escapes.
func opensWord(line string, index int) bool {
	operator := index - 1
	if strings.IndexByte(" \t\n;|&(", line[operator]) == -1 {
		return false
	}
	unescaped := strings.TrimRight(line[:operator], "\\")
	backslashes := line[len(unescaped):operator]
	return len(backslashes)%2 == 0
}

// closingBacktick returns the index of the backtick closing the `…`
// substitution that opens at line[start], skipping escaped characters, or -1.
func closingBacktick(line string, start int) int {
	for index := start + 1; index < len(line); index++ {
		switch line[index] {
		case '\\':
			index++
		case '`':
			return index
		}
	}
	return -1
}
