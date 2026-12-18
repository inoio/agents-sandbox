package readback

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBasicAuthPairLeaks(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		word shellWord
		want bool
	}{
		"literal password":                      {wordsOf("alice:pw")[0], true},
		"user only":                             {wordsOf("alice")[0], false},
		"empty user":                            {wordsOf(":pw")[0], true},
		"dollar alone":                          {wordsOf("alice:$")[0], true},
		"dollar closing a quote":                {wordsOf(`alice:"$"hunter2`)[0], true},
		"dollar before a space in quotes":       {wordsOf(`"alice:$ x"`)[0], true},
		"positional parameter":                  {wordsOf("alice:$1")[0], false},
		"ansi-c quoted password":                {wordsOf(`alice:$'hunter2'`)[0], true},
		"expansion with a colon in the user":    {wordsOf(`"${API_USER:-admin}:$API_PW"`)[0], false},
		"command substitution with a colon":     {wordsOf(`"$(op read op://v/i/pw)"`)[0], false},
		"literal substitution before the colon": {wordsOf(`'$('alice:pw`)[0], true},
		"angle placeholder":                     {wordsOf("alice:<password>")[0], false},
		"stars":                                 {wordsOf("alice:***")[0], false},
		"dots":                                  {wordsOf("alice:...")[0], false},
		"xs":                                    {wordsOf("alice:xxx")[0], false},
		"windows variable":                      {wordsOf("alice:%PASSWORD%")[0], false},
		"real password with xs":                 {wordsOf("alice:x1x")[0], true},
		"empty password":                        {wordsOf("alice:")[0], false},
		"placeholder":                           {argumentWord("alice:${PASS}"), false},
		"env reference":                         {argumentWord("alice:{env:PASS}"), false},
		"placeholder with a suffix":             {argumentWord("alice:${PASS}-hunter2"), true},
		"env reference with a suffix":           {argumentWord("alice:{env:PASS}x"), true},
		"file reference":                        {argumentWord("alice:{file:/run/pw}"), false},
		"shell variable":                        {wordsOf("alice:$PASS")[0], false},
		"single-quoted variable":                {wordsOf("'alice:$PASS'")[0], true},
		"single-quoted password":                {wordsOf("alice:'$PASS'")[0], true},
		"mixed quoting":                         {wordsOf(`"alice:"'$PASS'`)[0], true},
		"escaped dollar":                        {wordsOf(`alice:\$PASS`)[0], true},
		"dollar password without a shell":       {argumentWord("alice:$PASS"), true},
		"double-quoted variable":                {wordsOf(`alice:"$PASS"`)[0], false},
	} {
		require.Equal(t, test.want, basicAuthPairLeaks(test.word), name)
	}
}

func TestPairColon(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		word shellWord
		want int
	}{
		"plain pair":                           {argumentWord("alice:pw"), 5},
		"no colon":                             {argumentWord("alice"), -1},
		"trailing dollar":                      {wordsOf("alice$")[0], -1},
		"default expansion in the user":        {wordsOf(`"${U:-a}:$P"`)[0], 7},
		"command substitution in the user":     {wordsOf(`"$(op read op://x):$P"`)[0], 17},
		"quoted parenthesis in a substitution": {wordsOf(`"$(echo 'a)'):$P"`)[0], 12},
		"unclosed brace in the user":           {wordsOf(`"${A:x"`)[0], -1},
		"unclosed brace after a user":          {wordsOf(`"u${A:x"`)[0], -1},
		"unclosed substitution after a user":   {wordsOf(`"u$(a:x"`)[0], -1},
		"substitution after a user":            {wordsOf(`"u$(a:b)c:pw"`)[0], 8},
		"unclosed substitution in the user":    {wordsOf(`"$(a:x"`)[0], -1},
		"two expansions in the user":           {wordsOf(`"${A:-x}${B:-y}:pw"`)[0], 14},
		"literal braces in the user":           {wordsOf(`'${U:-a}':pw`)[0], 3},
		"brace without a dollar":               {wordsOf("a{b:c")[0], 3},
		"dollar without a brace":               {wordsOf(`"$x:pw"`)[0], 2},
		"closing brace outside":                {argumentWord("}:pw"), 1},
	} {
		require.Equal(t, test.want, pairColon(test.word), name)
	}
}

func TestCurlTextLeaksReadsQuotedCommandsToTheGivenDepth(t *testing.T) {
	t.Parallel()
	const quoted = `sh -c "curl -u alice:pw x"`

	require.True(t, curlTextLeaks(quoted, 1))
	require.False(t, curlTextLeaks(quoted, 0))
}
