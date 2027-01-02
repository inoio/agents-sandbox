package transfer

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

const (
	// maxShownRunes bounds the value on a summary line.
	maxShownRunes = 200
	// maxValueBytes bounds the value shown on request for import and inline on
	// save selection.
	maxValueBytes = 4096
	// maxWriteBackValueBytes bounds a save value shown whole when switched on.
	maxWriteBackValueBytes = 64 << 10
	hiddenValue            = "(hidden)"
	valueTooLong           = "(too long to show)"
)

// lineTexts words the settings of a unit for their summary lines.
type lineTexts struct {
	// files are the unit's files, for the line numbers.
	files map[string][]byte
	// secrets are the values that may be credentials, of every setting of the
	// unit, so that one is hidden also where its own setting is left out.
	secrets []string
	// shortSecrets are possible credentials below minSecretLength, hidden only
	// where they stand as a whole scalar or member name.
	shortSecrets []string
	// stored are the paths, per file, whose value becomes a secret.
	stored map[string][]HeaderSecret
	// unnamed counts the path segments too unsafe to print.
	unnamed int
}

func (u *importUnit) lineTexts(walk UnitWalk) *lineTexts {
	return newLineTexts(u.settings, u.request.Files, walk, u.request.Policy)
}

func newLineTexts(settings []unitSetting, files []UnitFile, walk UnitWalk, policy TransferPolicy) *lineTexts {
	texts := &lineTexts{
		files:        map[string][]byte{},
		secrets:      nil,
		shortSecrets: nil,
		stored:       map[string][]HeaderSecret{},
		unnamed:      0,
	}
	for _, file := range files {
		texts.files[file.Path] = file.Content
	}
	paths := map[string][][]string{}
	documents := map[string]*configdecode.TransferDocument{}
	for _, setting := range settings {
		paths[setting.file] = append(paths[setting.file], setting.part.paths...)
		documents[setting.file] = setting.document
	}
	for file, document := range documents {
		texts.addLocated(withoutProviderNameCredentials(locatedCredentialsAt(document, paths[file]), policy))
	}
	texts.addLocated(withoutProviderNameCredentials(walk.checkedOnlyLocatedCredentials(), policy))
	for _, member := range walk.Copied() {
		texts.stored[member.File.Path] = member.Result.stored
		// An empty value would hide every text.
		texts.secrets = append(texts.secrets, slices.DeleteFunc(
			slices.Clone(member.Result.storedValues), func(value string) bool { return value == "" })...)
		texts.addLocated(withoutProviderNameCredentials(member.Result.removedCredentials, policy))
	}
	return texts
}

// withoutProviderNameCredentials drops the possible credentials that are a
// provider's own name: pi's Ollama dummy beside its entry, and every literal a
// provider's credential field spells that equals the provider's id, stay in
// the copy in plain text outside the credential field (providerNameValues), so
// the entry's paths, its display name, and the selectors naming it print it.
// A value that became a secret stays in the stored list, which this drops
// nothing of, and keeps hiding it.
func withoutProviderNameCredentials(credentials []locatedCredential, policy TransferPolicy) []locatedCredential {
	return slices.DeleteFunc(slices.Clone(credentials), func(credential locatedCredential) bool {
		return isProviderNameCredential(policy, credential)
	})
}

// isProviderNameCredential reports whether a possible credential is the
// provider's own name: its value equals the id of the provider entry its
// location lies in.
func isProviderNameCredential(policy TransferPolicy, credential locatedCredential) bool {
	provider := credential.provider
	if provider == "" {
		provider = providerOfPath(policy, credential.path)
	}
	return provider != "" && credential.value == provider
}

func (t *lineTexts) addLocated(found []locatedCredential) {
	for _, credential := range found {
		if credential.short {
			t.shortSecrets = append(t.shortSecrets, credential.value)
			continue
		}
		t.secrets = append(t.secrets, credential.value)
	}
}

func writeBackSettingLines(
	policy WriteBackPolicy,
	document *configdecode.TransferDocument,
	walk UnitWalk,
	files []UnitFile,
	parts []settingPart,
	changes [][]string,
) []ImportSetting {
	unitSettings := make([]unitSetting, 0, len(parts))
	for _, part := range parts {
		unitSettings = append(unitSettings,
			unitSetting{file: policy.ManagedFile(), document: document, part: part})
	}
	texts := newLineTexts(unitSettings, files, walk, policy)
	var settings []ImportSetting
	for _, setting := range unitSettings {
		if !slices.ContainsFunc(changes, setting.part.containsChange) {
			continue
		}
		narrowed := narrowWriteBackPart(setting.part, changes)
		narrowedSetting := setting
		narrowedSetting.part = narrowed
		line := ImportSetting{
			File: setting.file, Paths: narrowed.paths,
			Name: "", Line: 0, Shown: "", Value: "", Selectable: false, Large: false, TooLarge: false,
			Asked: false, ConsentDescription: "",
			Commands: nil, CopiesScript: false, CommandHidden: false,
			Secrets: nil, Consent: nil, Advice: AdviseNothing, Effect: EffectUndecided,
			Default: "", Reason: "", Warning: "", LeftOutWarning: "", MentionedBy: nil,
			Refusal: nil, Missing: nil, Invalid: nil, Needs: nil,
		}
		texts.describeWriteBack(&line, narrowedSetting)
		line.Effect = narrowed.effect.kind
		if narrowed.unreviewed {
			line.Unreviewed = true
			line.Asked = true
			line.ConsentDescription = "the agent wrote it"
			line.Shown = settingTypeText(narrowedSetting)
		}
		settings = append(settings, line)
	}
	return settings
}

// narrowWriteBackPart keeps part's paths, nodes, and effects that a change covers,
// and each node's branches that lead to a change; its caller offers only a part
// that holds a change.
func narrowWriteBackPart(part settingPart, changes [][]string) settingPart {
	var narrowed settingPart
	for index, path := range part.paths {
		if !slices.ContainsFunc(changes, func(change []string) bool { return PathWithin(change, path) }) {
			continue
		}
		narrowed.paths = append(narrowed.paths, path)
		narrowed.nodes = append(narrowed.nodes, narrowWriteBackNode(part.nodes[index], path, changes))
		narrowed.effects = append(narrowed.effects, part.effects[index])
	}
	narrowed.effect = strongestEffect(narrowed.effects)
	narrowed.unreviewed = part.unreviewed
	return narrowed
}

// narrowWriteBackNode keeps the object branches that lead to a change; a value
// at a changed path is kept whole.
func narrowWriteBackNode(
	node *configdecode.TransferValue, keyPath []string, changes [][]string,
) *configdecode.TransferValue {
	if slices.ContainsFunc(changes, func(change []string) bool { return slices.Equal(change, keyPath) }) {
		return node
	}
	narrowed := *node
	narrowed.Members = nil
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		if !slices.ContainsFunc(changes, func(change []string) bool { return PathWithin(change, memberPath) }) {
			continue
		}
		narrowed.Members = append(narrowed.Members, configdecode.TransferMember{
			Key: member.Key, KeyOffset: member.KeyOffset,
			Value: narrowWriteBackNode(member.Value, memberPath, changes),
		})
	}
	return &narrowed
}

// describe fills in what the summary shows of setting. A refused setting shows
// no value.
func (t *lineTexts) describe(line *ImportSetting, setting unitSetting) {
	t.describeSetting(line, setting, true)
}

func (t *lineTexts) describeWriteBack(line *ImportSetting, setting unitSetting) {
	names := t.describeSetting(line, setting, false)
	if line.Refusal != nil {
		return
	}
	for index := range line.Secrets {
		if !t.showable(line.Secrets[index].Host) {
			line.Secrets[index].Host = ""
		}
	}
	whole := t.wholeValue(setting, names)
	switch {
	case len(whole) > maxWriteBackValueBytes:
		line.Value = valueTooLong
		line.TooLarge = true
		return
	case len(whole) > maxValueBytes:
		// Nesting indents every line, so the printed value has its own bound.
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT,INTEGER_INCREMENT reason="a safety margin against pathological nesting; its exact value is no contract"
		if line.Value = t.expandedValue(setting, names); len(line.Value) > 2*maxWriteBackValueBytes {
			line.Value = valueTooLong
			line.TooLarge = true
			return
		}
		line.Large = true
		line.Shown = t.size(setting, names)
	default:
		line.Value = whole
	}
	line.Selectable = t.selectable(setting)
}

func (t *lineTexts) describeSetting(
	line *ImportSetting, setting unitSetting, includeSourceDetails bool,
) []string {
	names := make([]string, 0, len(setting.part.paths))
	for _, path := range setting.part.paths {
		names = append(names, t.name(path))
	}
	line.Name = strings.Join(names, ", ")
	if includeSourceDetails {
		line.Line = t.line(setting)
	}
	if line.Refusal != nil {
		return nil
	}
	for _, secret := range t.stored[setting.file] {
		if overlaps(secret.Path, setting.part.paths) {
			line.Secrets = append(line.Secrets, secret)
		}
	}
	line.Shown = t.shown(setting, len(line.Consent) == 0)
	line.Commands, line.CommandHidden = t.commands(setting)
	line.CopiesScript = setting.part.effect.copiesScript
	if includeSourceDetails {
		line.Value = t.value(setting, names)
	}
	return names
}

func (t *lineTexts) selectable(setting unitSetting) bool {
	for index, path := range setting.part.paths {
		if !t.showableName(path) || !t.selectableValue(setting.file, path, setting.part.nodes[index]) {
			return false
		}
	}
	return len(setting.part.paths) > 0
}

// showableName reports whether name prints path's whole name: every segment a
// plain name or $schema, and the joined name unhidden. A segment hidden by the
// secret list passes PrintableName yet hides the joined name with it.
func (t *lineTexts) showableName(path []string) bool {
	for _, segment := range path {
		if segment != keySchema && !PrintableName(segment) {
			return false
		}
	}
	return !t.hides(strings.Join(path, "."))
}

func (t *lineTexts) selectableValue(file string, path []string, node *configdecode.TransferValue) bool {
	if node == nil {
		return false
	}
	if t.isStored(file, path) && node.Kind != configdecode.TransferObject && node.Kind != configdecode.TransferArray {
		return true
	}
	switch node.Kind {
	case configdecode.TransferObject:
		for _, member := range node.Members {
			memberPath := append(slices.Clone(path), member.Key)
			if t.hides(member.Key) ||
				!t.selectableValue(file, memberPath, member.Value) {
				return false
			}
		}
		return true
	case configdecode.TransferArray:
		for _, element := range node.Elements {
			if !t.selectableValue(file, path, element) {
				return false
			}
		}
		return true
	case configdecode.TransferString, configdecode.TransferNumber, configdecode.TransferBool,
		configdecode.TransferNull:
		return !t.hides(node.Scalar)
	default:
		return false
	}
}

// name is path as a line prints it: a segment that is no plain name shows as
// "entry N".
func (t *lineTexts) name(path []string) string {
	segments := make([]string, 0, len(path))
	for _, segment := range path {
		if segment != keySchema && (!PrintableName(segment) || t.hides(segment)) {
			t.unnamed++
			segment = "entry " + strconv.Itoa(t.unnamed)
		}
		segments = append(segments, segment)
	}
	name := strings.Join(segments, ".")
	if t.hides(name) {
		t.unnamed++
		return "entry " + strconv.Itoa(t.unnamed)
	}
	return name
}

// line is the line the setting starts on, or 0 for TOML, whose parse gives no
// position.
func (t *lineTexts) line(setting unitSetting) int {
	if setting.document.Format == configdecode.FormatTOML {
		return 0
	}
	path := setting.part.paths[0]
	table := lookupMember(setting.document, path[:len(path)-1]...)
	index := slices.IndexFunc(table.Members, func(member configdecode.TransferMember) bool {
		return member.Key == path[len(path)-1]
	})
	return 1 + bytes.Count(t.files[setting.file][:table.Members[index].KeyOffset], []byte("\n"))
}

// shown is the value on the setting's line: a command whole, a reviewed value,
// and otherwise only the type.
func (t *lineTexts) shown(setting unitSetting, reviewed bool) string {
	texts := make([]string, 0, len(setting.part.nodes))
	for index, node := range setting.part.nodes {
		var text string
		var whole bool
		switch {
		case setting.part.effect.withholdsValue || t.isStored(setting.file, setting.part.paths[index]):
			continue
		case setting.part.effect.kind == EffectRunsProgram:
			text, whole, _ = t.command(node, setting.part.effect.shellCommand)
			if detail := localMCPServerDisplayDetail(node); whole && detail != "" {
				text += " (" + detail + ")"
				whole = t.showable(text)
			}
		case setting.part.mcpServer != "" && isClaudeMCPDocument(setting.file) &&
			lookupChild(node, keyURL) != nil:
			if address := lookupChild(node, keyURL); address.Kind == configdecode.TransferString {
				text, whole = address.Scalar, t.showable(address.Scalar)
			}
		case reviewed:
			text, whole = t.plain(node)
		}
		if !whole {
			text = t.shownType(node)
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, ", ")
}

func (t *lineTexts) isStored(file string, path []string) bool {
	return slices.ContainsFunc(t.stored[file], func(secret HeaderSecret) bool {
		return slices.Equal(secret.Path, path)
	})
}

// hides reports whether text is, or holds, what may be a credential.
func (t *lineTexts) hides(text string) bool {
	return secretshape.LooksLikeSecretValue(text) || slices.Contains(t.shortSecrets, text) ||
		slices.ContainsFunc(t.secrets, func(secret string) bool {
			return strings.Contains(text, secret)
		})
}

// reason is what effect says of its setting, with the config text it names
// hidden where that may be a credential.
func (t *lineTexts) reason(effect settingEffect) string {
	if effect.quoted == "" || !t.hides(effect.quoted) {
		return effect.reason
	}
	return strings.ReplaceAll(effect.reason, inASCII(effect.quoted), hiddenValue)
}

// showable reports whether text can stand on a line as it is.
func (t *lineTexts) showable(text string) bool {
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= maxShownRunes &&
		!strings.ContainsFunc(text, func(character rune) bool { return !strconv.IsPrint(character) }) &&
		!t.hides(text)
}

// plain is a scalar, or a list of scalars, as a line shows it; false when it
// cannot be shown whole.
func (t *lineTexts) plain(node *configdecode.TransferValue) (string, bool) {
	var scalars []*configdecode.TransferValue
	switch node.Kind {
	case configdecode.TransferObject:
		return "", false
	case configdecode.TransferArray:
		scalars = node.Elements
	case configdecode.TransferString, configdecode.TransferNumber, configdecode.TransferBool,
		configdecode.TransferNull:
		scalars = []*configdecode.TransferValue{node}
	}
	texts := make([]string, 0, len(scalars))
	for _, scalar := range scalars {
		if scalar.Kind == configdecode.TransferObject || scalar.Kind == configdecode.TransferArray {
			return "", false
		}
		// gomutants:disable-next-line EXPRESSION_REMOVE,BRANCH_IF reason="the joined text is checked again; this one covers a secret shape that joining would hide"
		if !t.showable(scalar.Scalar) {
			return "", false
		}
		texts = append(texts, scalar.Scalar)
	}
	text := strings.Join(texts, ", ")
	return text, t.showable(text)
}

// commands are the command lines of a setting that runs a program, leaving out
// those that cannot be shown whole, which hidden reports.
func (t *lineTexts) commands(setting unitSetting) ([]string, bool) {
	if setting.part.effect.kind != EffectRunsProgram {
		return nil, false
	}
	var commands []string
	hidden := false
	for _, node := range setting.part.nodes {
		command, whole, named := t.command(node, setting.part.effect.shellCommand)
		if whole {
			commands = append(commands, command)
		}
		if named && !whole {
			hidden = true
		}
	}
	return commands, hidden
}

// command is the command line a program setting runs: the command members of a
// table with its arguments, only "command" where a shell reads it, or the value
// itself. The first result is false when any of it cannot be shown, and the
// second is true when there is command text at all.
func (t *lineTexts) command(node *configdecode.TransferValue, shell bool) (string, bool, bool) {
	var words []*configdecode.TransferValue
	// A lone string is a command line; the elements of a list are arguments.
	argv := node.Kind == configdecode.TransferArray
	if node.Kind == configdecode.TransferObject {
		names := append(slices.Clone(mcpServerCommands), "args")
		if shell {
			names = []string{"command"}
		}
		for _, name := range names {
			if member := lookupChild(node, name); member != nil {
				argv = argv || len(member.Elements) > 0
				words = append(words, wordsOf(member)...)
			}
		}
	} else {
		words = wordsOf(node)
	}
	named := slices.ContainsFunc(words, func(word *configdecode.TransferValue) bool {
		return word.Kind == configdecode.TransferString
	})
	texts := make([]string, 0, len(words))
	for _, word := range words {
		if word.Kind != configdecode.TransferString || !t.showable(word.Scalar) {
			return "", false, named
		}
		part := word.Scalar
		if argv || len(words) > 1 {
			part = quoteArgument(part)
		}
		texts = append(texts, part)
	}
	text := strings.Join(texts, " ")
	return text, len(texts) > 0 && t.showable(text), named
}

// quoteArgument is an argument as a command line spells it, so that a shell
// reads it as the literal it is.
func quoteArgument(argument string) string {
	switch {
	case strings.ContainsAny(argument, "$`;|&<>()"):
		return "'" + strings.ReplaceAll(argument, "'", `'\''`) + "'"
	case argument == "" || strings.ContainsAny(argument, ` "'\`):
		return strconv.Quote(argument)
	default:
		return argument
	}
}

func wordsOf(node *configdecode.TransferValue) []*configdecode.TransferValue {
	if node.Kind == configdecode.TransferArray {
		return node.Elements
	}
	return []*configdecode.TransferValue{node}
}

// settingTypeText names the type of each value of a setting without showing
// any of it.
func settingTypeText(setting unitSetting) string {
	texts := make([]string, 0, len(setting.part.nodes))
	for _, node := range setting.part.nodes {
		texts = append(texts, describeType(node))
	}
	return strings.Join(texts, ", ")
}

// maxShownEntries is the most entry names a type text names; a wider table
// keeps the counted form.
const maxShownEntries = 3

// shownType is describeType for a line that cannot show the value: a table
// whose entries are few names its entries, which is where a plugin's package or
// a server's name stands, while an entry name that is no plain word or holds a
// recognised secret keeps the type counted.
func (t *lineTexts) shownType(node *configdecode.TransferValue) string {
	if node.Kind == configdecode.TransferObject {
		if text, ok := t.tableTypeText(node); ok {
			return text
		}
	}
	return describeType(node)
}

func (t *lineTexts) tableTypeText(node *configdecode.TransferValue) (string, bool) {
	if len(node.Members) == 0 || len(node.Members) > maxShownEntries {
		return "", false
	}
	names := make([]string, 0, len(node.Members))
	for _, member := range node.Members {
		if !PrintableName(member.Key) || t.hides(member.Key) {
			return "", false
		}
		names = append(names, "`"+member.Key+"`")
	}
	text := "a table with " + entries(len(names)) + ": " + strings.Join(names, ", ")
	return text, t.showable(text)
}

// describeType says what kind of value node is, without any of it.
func describeType(node *configdecode.TransferValue) string {
	switch node.Kind {
	case configdecode.TransferObject:
		return "a table with " + entries(len(node.Members))
	case configdecode.TransferArray:
		return "a list with " + entries(len(node.Elements))
	case configdecode.TransferString:
		return "text"
	case configdecode.TransferNumber:
		return "a number"
	case configdecode.TransferBool:
		return "true or false"
	case configdecode.TransferNull:
	}
	return "empty"
}

func entries(count int) string {
	if count == 1 {
		return "1 entry"
	}
	return strconv.Itoa(count) + " entries"
}

// value is the whole value of the setting, escaped, with every recognised
// secret hidden, or a note when it exceeds the inline limit.
func (t *lineTexts) value(setting unitSetting, names []string) string {
	value := t.wholeValue(setting, names)
	if len(value) > maxValueBytes {
		return valueTooLong
	}
	return value
}

// wholeValue is the whole value of the setting on one line, escaped, with every
// recognised secret hidden.
func (t *lineTexts) wholeValue(setting unitSetting, names []string) string {
	texts := make([]string, 0, len(setting.part.nodes))
	for index, node := range setting.part.nodes {
		var text strings.Builder
		if len(setting.part.nodes) > 1 {
			text.WriteString(names[index] + " = ")
		}
		t.write(&text, node)
		texts = append(texts, text.String())
	}
	return strings.Join(texts, "\n")
}

// expandedValue is the whole value of a large setting, escaped and redacted as
// wholeValue is, with each container entry on its own line.
func (t *lineTexts) expandedValue(setting unitSetting, names []string) string {
	texts := make([]string, 0, len(setting.part.nodes))
	for index, node := range setting.part.nodes {
		var text strings.Builder
		if len(setting.part.nodes) > 1 {
			//nolint:gosec // names holds one entry per node of the part
			text.WriteString(names[index] + " = ")
		}
		t.writeExpanded(&text, node, 0)
		texts = append(texts, text.String())
	}
	return strings.Join(texts, "\n")
}

func (t *lineTexts) writeExpanded(text *strings.Builder, node *configdecode.TransferValue, depth int) {
	indent := strings.Repeat("  ", depth)
	switch node.Kind {
	case configdecode.TransferObject:
		if len(node.Members) == 0 {
			text.WriteString("{}")
			return
		}
		text.WriteString("{\n")
		for index, member := range node.Members {
			text.WriteString(indent + "  ")
			t.writeString(text, member.Key)
			text.WriteString(": ")
			t.writeExpanded(text, member.Value, depth+1)
			if index < len(node.Members)-1 {
				text.WriteByte(',')
			}
			text.WriteByte('\n')
		}
		text.WriteString(indent + "}")
	case configdecode.TransferArray:
		if len(node.Elements) == 0 {
			text.WriteString("[]")
			return
		}
		text.WriteString("[\n")
		for index, element := range node.Elements {
			text.WriteString(indent + "  ")
			t.writeExpanded(text, element, depth+1)
			if index < len(node.Elements)-1 {
				text.WriteByte(',')
			}
			text.WriteByte('\n')
		}
		text.WriteString(indent + "]")
	case configdecode.TransferString:
		t.writeString(text, node.Scalar)
	case configdecode.TransferNumber, configdecode.TransferBool, configdecode.TransferNull:
		if t.hides(node.Scalar) {
			text.WriteString(hiddenValue)
			return
		}
		text.WriteString(node.Scalar)
	}
}

// size names the size of a large value for its selection line without showing
// any of it.
func (t *lineTexts) size(setting unitSetting, names []string) string {
	sizes := make([]string, 0, len(setting.part.nodes))
	for index, node := range setting.part.nodes {
		size := valueSize(node)
		if len(setting.part.nodes) > 1 {
			size = names[index] + " = " + size
		}
		sizes = append(sizes, size)
	}
	return strings.Join(sizes, ", ")
}

func valueSize(node *configdecode.TransferValue) string {
	switch node.Kind {
	case configdecode.TransferObject:
		return entries(len(node.Members))
	case configdecode.TransferArray:
		return entries(len(node.Elements))
	case configdecode.TransferString:
		return strconv.Itoa(len(node.Scalar)) + " bytes"
	case configdecode.TransferNumber, configdecode.TransferBool, configdecode.TransferNull:
	}
	return describeType(node)
}

func (t *lineTexts) write(text *strings.Builder, node *configdecode.TransferValue) {
	switch node.Kind {
	case configdecode.TransferObject:
		text.WriteByte('{')
		for index, member := range node.Members {
			if index > 0 {
				text.WriteString(", ")
			}
			t.writeString(text, member.Key)
			text.WriteString(": ")
			t.write(text, member.Value)
		}
		text.WriteByte('}')
	case configdecode.TransferArray:
		text.WriteByte('[')
		for index, element := range node.Elements {
			if index > 0 {
				text.WriteString(", ")
			}
			t.write(text, element)
		}
		text.WriteByte(']')
	case configdecode.TransferString:
		t.writeString(text, node.Scalar)
	case configdecode.TransferNumber, configdecode.TransferBool, configdecode.TransferNull:
		if t.hides(node.Scalar) {
			text.WriteString(hiddenValue)
			return
		}
		text.WriteString(node.Scalar)
	}
}

func (t *lineTexts) writeString(text *strings.Builder, value string) {
	if t.hides(value) {
		text.WriteString(hiddenValue)
		return
	}
	text.WriteString(strconv.Quote(value))
}

// unnameable reports whether a path of declarable holds a key no pattern can
// spell, so that no consent could authorize it.
func unnameable(declarable []DeclarablePath) bool {
	return slices.ContainsFunc(declarable, func(path DeclarablePath) bool {
		return slices.ContainsFunc(path.Path, func(key string) bool { return !keypattern.Nameable(key) })
	})
}
