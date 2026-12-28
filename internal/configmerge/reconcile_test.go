package configmerge

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestUnionKeys(t *testing.T) {
	cases := map[string]struct {
		path, recorded, written, want string
	}{
		"keeps recorded values, adds new keys": {
			"a.json", `{"a":1,"t":{"b":1}}`, `{"t":{"c":2,"b":2},"a":2,"d":3}`, `{"a":1,"t":{"b":1,"c":2},"d":3}`,
		},
		"a value replaces a table":    {"a.json", `{"a":{"b":1}}`, `{"a":2}`, `{"a":2}`},
		"a table replaces no value":   {"a.json", `{"a":2}`, `{"a":{"b":1}}`, `{"a":2}`},
		"nothing recorded":            {"a.json", "", `{"a":1}`, `{"a":1}`},
		"nothing written":             {"a.json", `{"a":1}`, "", `{"a":1}`},
		"no keys at all in JSON":      {"a.json", "", "", `{}`},
		"no keys at all in TOML":      {"a.toml", "", "", ``},
		"the format follows the path": {"a.toml", "a = 1\n", "b = 2\n", "a = 1\nb = 2\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			union, err := UnionKeys(tc.path, []byte(tc.recorded), []byte(tc.written))
			if err != nil || union == nil {
				t.Fatalf("UnionKeys = %v, %v; want a document", union, err)
			}
			got := string(union)
			if strings.HasSuffix(tc.path, ".json") {
				got = compactJSON(t, union)
			}
			if got != tc.want {
				t.Errorf("UnionKeys = %s, want %s", got, tc.want)
			}
		})
	}
	for name, documents := range map[string][2]string{
		"recorded": {`{"a":`, `{"a":1}`}, "written": {`{"a":1}`, `{"a":`},
	} {
		t.Run(name+" does not decode", func(t *testing.T) {
			union, err := UnionKeys("a.json", []byte(documents[0]), []byte(documents[1]))
			if union != nil || errors.Unwrap(err) == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("UnionKeys = %s, %v; want no document and an error naming the %s one", union, err, name)
			}
		})
	}
}

func TestUnionKeysFailsOnAValueItCannotEncode(t *testing.T) {
	union, err := UnionKeys("a.json5", nil, []byte(`{a: Infinity}`))
	if union != nil || errors.Unwrap(err) == nil || !strings.Contains(err.Error(), "encode") {
		t.Errorf("UnionKeys = %s, %v; want no document and the encoding error", union, err)
	}
}

func compactJSON(t *testing.T, data []byte) string {
	t.Helper()
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, data); err != nil {
		t.Fatalf("compact %q: %v", data, err)
	}
	return compacted.String()
}

func TestReconcile(t *testing.T) {
	cases := map[string]struct {
		base, live, launcher string
		liveAbsent           bool
		want                 ReconcileAction
		wantContent          string
	}{
		"fresh home gets the launcher content": {
			launcher: `{"model":"opus"}`, liveAbsent: true,
			want: ReconcileWrite, wantContent: `{"model":"opus"}`,
		},
		"nothing to write and no file": {liveAbsent: true, want: ReconcileKeep},
		"an unchanged launcher leaves the agent's own writes alone": {
			base: `{"model":"opus"}`, live: `{"model":"opus","theme":"dark"}`, launcher: `{"model":"opus"}`,
			want: ReconcileKeep,
		},
		"a launcher change and an agent change both survive": {
			base: `{"model":"opus"}`, live: `{"model":"opus","theme":"dark"}`, launcher: `{"model":"haiku"}`,
			want: ReconcileWrite, wantContent: `{"model":"haiku","theme":"dark"}`,
		},
		"the launcher wins a key both changed": {
			base: `{"model":"opus"}`, live: `{"model":"sonnet"}`, launcher: `{"model":"haiku"}`,
			want: ReconcileWrite, wantContent: `{"model":"haiku"}`,
		},
		"a key the launcher dropped is removed, the agent's key stays": {
			base: `{"model":"opus","effort":"high"}`, live: `{"model":"opus","effort":"high","theme":"dark"}`,
			launcher: `{"model":"opus"}`,
			want:     ReconcileWrite, wantContent: `{"model":"opus","theme":"dark"}`,
		},
		"nested tables merge per key": {
			base:     `{"permissions":{"allow":["Bash(ls:*)"]}}`,
			live:     `{"permissions":{"allow":["Bash(ls:*)"],"deny":["Read(.env)"]}}`,
			launcher: `{"permissions":{"allow":["Bash(git:*)"]}}`,
			want:     ReconcileWrite, wantContent: `{"permissions":{"allow":["Bash(git:*)"],"deny":["Read(.env)"]}}`,
		},
		"a table the launcher dropped keeps the agent's keys in it": {
			base:     `{"permissions":{"allow":["Bash(ls:*)"]}}`,
			live:     `{"permissions":{"allow":["Bash(ls:*)"],"deny":["Read(.env)"]}}`,
			launcher: `{}`,
			want:     ReconcileWrite, wantContent: `{"permissions":{"deny":["Read(.env)"]}}`,
		},
		"a file holding only dropped launcher keys is removed": {
			base: `{"model":"opus"}`, live: `{"model":"opus"}`,
			want: ReconcileRemove,
		},
		"without a base the launcher's keys win and the agent's stay": {
			live: `{"model":"opus","theme":"dark"}`, launcher: `{"model":"haiku"}`,
			want: ReconcileWrite, wantContent: `{"model":"haiku","theme":"dark"}`,
		},
		"an unreadable base counts as none": {
			base: `{not json`, live: `{"theme":"dark"}`, launcher: `{"model":"haiku"}`,
			want: ReconcileWrite, wantContent: `{"theme":"dark","model":"haiku"}`,
		},
		"a launcher change the file already has rewrites nothing": {
			base: `{"model":"opus"}`, live: `{"model":"haiku"}`, launcher: `{"model":"haiku"}`,
			want: ReconcileKeep,
		},
		"a launcher key the agent removed is set again": {
			base:        `{"model":"opus","effort":"high"}`,
			live:        `{"model":"opus"}`,
			launcher:    `{"model":"opus","effort":"high"}`,
			want:        ReconcileWrite,
			wantContent: `{"model":"opus","effort":"high"}`,
		},
		"a launcher key the agent changed is reset": {
			base: `{"permissions":{"deny":["Read(.env)"]}}`, live: `{"permissions":{"deny":[]},"theme":"dark"}`,
			launcher: `{"permissions":{"deny":["Read(.env)"]}}`,
			want:     ReconcileWrite, wantContent: `{"permissions":{"deny":["Read(.env)"]},"theme":"dark"}`,
		},
		"a fresh home gets the launcher content even when the base matches": {
			base: `{"model":"opus"}`, launcher: `{"model":"opus"}`, liveAbsent: true,
			want: ReconcileWrite, wantContent: `{"model":"opus"}`,
		},
		"a launcher key set to null is applied": {
			live: `{"theme":"dark"}`, launcher: `{"proxy":null}`,
			want: ReconcileWrite, wantContent: `{"theme":"dark","proxy":null}`,
		},
		"a dropped launcher key that was null is removed": {
			base: `{"proxy":null}`, live: `{"proxy":null,"theme":"dark"}`, launcher: `{}`,
			want: ReconcileWrite, wantContent: `{"theme":"dark"}`,
		},
		"a launcher scalar replaces the agent's table": {
			base: `{"sandbox":{"mode":"a"}}`, live: `{"sandbox":{"mode":"a","x":1}}`, launcher: `{"sandbox":"off"}`,
			want: ReconcileWrite, wantContent: `{"sandbox":"off"}`,
		},
		"a launcher table merges into the agent's table": {
			base: `{"sandbox":"off"}`, live: `{"sandbox":{"x":1}}`, launcher: `{"sandbox":{"mode":"a"}}`,
			want: ReconcileWrite, wantContent: `{"sandbox":{"x":1,"mode":"a"}}`,
		},
		"a launcher table replaces the agent's scalar": {
			live: `{"sandbox":"off"}`, launcher: `{"sandbox":{"mode":"a"}}`,
			want: ReconcileWrite, wantContent: `{"sandbox":{"mode":"a"}}`,
		},
		"a dropped table left without keys is removed": {
			base: `{"p":{"a":1},"m":"x"}`, live: `{"p":{"a":1},"m":"x","t":"dark"}`, launcher: `{"m":"x"}`,
			want: ReconcileWrite, wantContent: `{"m":"x","t":"dark"}`,
		},
		"a dropped table the agent turned into a scalar is removed": {
			base: `{"p":{"a":1}}`, live: `{"p":"x","t":"dark"}`, launcher: `{"t":"dark"}`,
			want: ReconcileWrite, wantContent: `{"t":"dark"}`,
		},
		"a dropped scalar the agent turned into a table is removed": {
			base: `{"p":"x"}`, live: `{"p":{"a":1},"t":"dark"}`, launcher: `{"t":"dark"}`,
			want: ReconcileWrite, wantContent: `{"t":"dark"}`,
		},
		"an emptied launcher table stays empty": {
			base: `{"p":{"a":1}}`, live: `{"p":{"a":1},"t":"dark"}`, launcher: `{"p":{}}`,
			want: ReconcileWrite, wantContent: `{"p":{},"t":"dark"}`,
		},
		"every changed table is merged": {
			base:     `{"a":{"x":1},"b":{"x":1},"c":{"x":1}}`,
			live:     `{"a":{"x":1,"u":1},"b":{"x":1,"u":1},"c":{"x":1,"u":1}}`,
			launcher: `{"a":{"x":2},"b":{"x":2},"c":{"x":2}}`,
			want:     ReconcileWrite, wantContent: `{"a":{"x":2,"u":1},"b":{"x":2,"u":1},"c":{"x":2,"u":1}}`,
		},
		"a launcher document without keys owns nothing": {
			liveAbsent: true, launcher: `{}`,
			want: ReconcileKeep,
		},
		"a launcher document without keys leaves the agent's file alone": {
			live: `{"theme":"dark"}`, launcher: `{}`,
			want: ReconcileKeep,
		},
		"a null launcher document owns nothing": {
			live: `{"theme":"dark"}`, launcher: `null`,
			want: ReconcileKeep,
		},
		"a null live document is a file without keys": {
			live: `null`, launcher: `{"model":"haiku"}`,
			want: ReconcileWrite, wantContent: `{"model":"haiku"}`,
		},
		"an empty live file is a file without keys": {
			live: "", launcher: `{"model":"haiku"}`,
			want: ReconcileWrite, wantContent: `{"model":"haiku"}`,
		},
		"a finite whole number outside int64/uint64 range stays beside the launcher's change": {
			base: `{"model":"opus"}`, live: `{"model":"opus","limit":1e20,"theme":"dark"}`,
			launcher: `{"model":"haiku"}`,
			want:     ReconcileWrite, wantContent: `{"model":"haiku","limit":1e20,"theme":"dark"}`,
		},
	}
	for name, tc := range cases {
		live := []byte(tc.live)
		if tc.liveAbsent {
			live = nil
		}
		got, err := Reconcile("settings.json", bytesOrNil(tc.base), live, bytesOrNil(tc.launcher))
		if err != nil {
			t.Errorf("%s: Reconcile error %v", name, err)
			continue
		}
		if got.Action != tc.want {
			t.Errorf("%s: action = %v, want %v", name, got.Action, tc.want)
			continue
		}
		if tc.want == ReconcileWrite && !DocumentsEqual("settings.json", got.Content, []byte(tc.wantContent)) {
			t.Errorf("%s: content = %s, want %s", name, got.Content, tc.wantContent)
		}
	}
}

// TestReconcileHandlesATopLevelNullDocument pins that a live main config that is
// a top-level null (YAML "null", "~", "---"; JSON/JSONC/JSON5 "null") decodes to
// a document with no keys instead of a nil map the merge would panic on.
func TestReconcileHandlesATopLevelNullDocument(t *testing.T) {
	cases := map[string]struct {
		path, live, launcher, want string
	}{
		"yaml null":              {"settings.yaml", "null", "model: x\n", "model: x"},
		"yaml tilde":             {"settings.yaml", "~", "model: x\n", "model: x"},
		"yaml document marker":   {"settings.yaml", "---", "model: x\n", "model: x"},
		"json null":              {"settings.json", "null", `{"model":"x"}`, `{"model":"x"}`},
		"json null with comment": {"settings.json", "null // c", `{"model":"x"}`, `{"model":"x"}`},
	}
	for name, tc := range cases {
		got, err := Reconcile(tc.path, nil, []byte(tc.live), []byte(tc.launcher))
		if err != nil {
			t.Errorf("%s: Reconcile error %v", name, err)
			continue
		}
		if got.Action != ReconcileWrite {
			t.Errorf("%s: action = %v, want a write", name, got.Action)
			continue
		}
		if !DocumentsEqual(tc.path, got.Content, []byte(tc.want)) {
			t.Errorf("%s: content = %s, want %s", name, got.Content, tc.want)
		}
	}
	// A null live document with no launcher has nothing to merge.
	for _, path := range []string{"settings.yaml", "settings.json"} {
		got, err := Reconcile(path, nil, []byte("null"), nil)
		if err != nil || got.Action != ReconcileKeep {
			t.Errorf("%s: Reconcile = %+v, %v; want keep", path, got, err)
		}
	}
}

// TestReconcileReachesAFixedPoint applies each outcome the way the launcher does
// — writing ReconcileWrite.Content, treating ReconcileRemove as an absent file,
// and recording the launcher's content (via LauncherContent, as
// reconcileMainConfig does) as the next base — and pins that a keyless launcher
// document cannot make the main config alternate between created and deleted
// across runs. The live cases cover a present-but-keyless agent file, which a
// raw-bytes base would delete on the second run.
func TestReconcileReachesAFixedPoint(t *testing.T) {
	cases := map[string]struct {
		base, live, launcher string
	}{
		"keyless launcher":                              {launcher: `{}`},
		"keyless launcher over the agent's file":        {live: `{"theme":"dark"}`, launcher: `{}`},
		"keyless launcher over a keyless agent file":    {live: `{}`, launcher: `{}`},
		"keyless launcher over a null agent file":       {live: `null`, launcher: `{}`},
		"keyless launcher over a whitespace agent file": {live: "  \n", launcher: `{}`},
		"empty launcher":                                {},
		"null launcher":                                 {launcher: `null`},
		"null launcher over a keyless agent file":       {live: `{}`, launcher: `null`},
		"launcher with keys":                            {live: `{"a":1}`, launcher: `{"a":2}`},
		"launcher that drops its last key":              {base: `{"a":1}`, live: `{"a":1}`, launcher: `{}`},
		"an agent object whose order cannot be read back": {
			live: `{"":1,"z":1}`, launcher: `{"e":0,"b":2,"d":[0,{}]}`,
		},
		"launcher rules around an agent rule": {
			base:     `{"p":{"*":"ask","git *":"deny","x":"deny"}}`,
			live:     `{"p":{"git *":"deny","agent":"allow","*":"ask","x":"deny"}}`,
			launcher: `{"p":{"new":"ask","*":"ask","git status":"allow","git *":"deny"}}`,
		},
	}
	for name, tc := range cases {
		live := bytesOrNil(tc.live)
		base := bytesOrNil(tc.base)
		launcher := bytesOrNil(tc.launcher)
		var settled ReconcileAction
		for run := range 4 {
			got, err := Reconcile("settings.json", base, live, launcher)
			if err != nil {
				t.Fatalf("%s: run %d: Reconcile error %v", name, run, err)
			}
			// The first run settles the file and the base; every run after it
			// must find nothing to do, or the main config would be rewritten (or
			// deleted) on one run and recreated on the next.
			if run > 0 {
				if run == 1 {
					settled = got.Action
				}
				if got.Action != settled {
					t.Errorf("%s: run %d action = %v, want %v as on run 1", name, run, got.Action, settled)
				}
				if got.Action != ReconcileKeep {
					t.Errorf("%s: run %d action = %v, want a fixed point (keep)", name, run, got.Action)
				}
			}
			switch got.Action {
			case ReconcileWrite:
				live = got.Content
			case ReconcileRemove:
				live = nil
			case ReconcileKeep:
				// The file is unchanged.
			}
			// recordMainConfigBase records the launcher's content, with a
			// keyless document read as no content.
			recorded, err := LauncherContent("settings.json", launcher)
			if err != nil {
				t.Fatalf("%s: run %d: LauncherContent error %v", name, run, err)
			}
			base = recorded
		}
	}
}

// TestReconcileReportsAMarshalFailure pins that a result the encoder cannot
// serialize is reported rather than returned as an empty write. JSON5 decodes a
// bare NaN to a float the JSON encoder refuses; a launcher key differing from
// the live file forces the merged document through the encoder.
func TestReconcileReportsAMarshalFailure(t *testing.T) {
	_, err := Reconcile(
		"settings.json",
		[]byte(`{"model":"opus"}`),
		[]byte(`{"model":"haiku"}`),
		[]byte(`{"model":"sonnet","limit":NaN}`),
	)
	if err == nil {
		t.Fatal("Reconcile over an unmarshalable value = nil error, want the marshal failure")
	}
	if err.Error() != "json: unsupported value: NaN" {
		t.Errorf("Reconcile error = %v, want the marshal failure", err)
	}
}

// TestApplyLauncherKeysHandlesANilLiveDocument pins the defensive guard: a nil
// live document (no keys) is written into without panicking. decodeOrEmpty never
// returns a nil object, but the guard keeps applyLauncherKeys safe for any caller.
func TestApplyLauncherKeysHandlesANilLiveDocument(t *testing.T) {
	got := applyLauncherKeys(nil, nil, objectOf(t, `{"model": "haiku"}`))
	if value, _ := got.get("model"); got.len() != 1 || value != "haiku" {
		t.Errorf("applyLauncherKeys(nil, nil, launcher) = %v, want the launcher's key", got.plain())
	}
}

func TestReconcileRefusesAnUndecodableLiveFile(t *testing.T) {
	_, err := Reconcile("settings.json", nil, []byte("{not json"), []byte(`{"model":"opus"}`))
	if err == nil || errors.Unwrap(err) == nil {
		t.Errorf("Reconcile = %v, want the wrapped decode error", err)
	}
}

func TestReconcileRefusesAnUndecodableLauncherDocument(t *testing.T) {
	_, err := Reconcile("settings.json", nil, []byte(`{}`), []byte("{not json"))
	if err == nil || errors.Unwrap(err) == nil {
		t.Errorf("Reconcile = %v, want the wrapped decode error", err)
	}
}

// TestReconcileLeavesAnUndecodableFileTheLauncherOwnsNothingIn: the live file is
// only decoded when the launcher wrote or writes keys into it.
func TestReconcileLeavesAnUndecodableFileTheLauncherOwnsNothingIn(t *testing.T) {
	got, err := Reconcile("settings.json", nil, []byte("{not json"), nil)
	if err != nil || got.Action != ReconcileKeep {
		t.Errorf("Reconcile = %+v, %v; want keep", got, err)
	}
	for name, tc := range map[string]struct{ base, launcher string }{
		"the same content":     {`{"model":"opus"}`, `{"model":"opus"}`},
		"a base, no launcher":  {`{"model":"opus"}`, ""},
		"a launcher, no base":  {"", `{"model":"opus"}`},
		"a different launcher": {`{"model":"opus"}`, `{"model":"haiku"}`},
	} {
		if _, err := Reconcile(
			"settings.json",
			bytesOrNil(tc.base),
			[]byte("{not json"),
			bytesOrNil(tc.launcher),
		); err == nil {
			t.Errorf("%s: an undecodable live file was merged", name)
		}
	}
}

// TestReconcileKeepsCodexTrustBesideASnippet pins the TOML case #768 started
// from: codex's own trust entry survives a snippet's model change.
func TestReconcileKeepsCodexTrustBesideASnippet(t *testing.T) {
	live := "model = \"gpt-5\"\n\n[projects.\"/workspace\"]\ntrust_level = \"trusted\"\n"
	got, err := Reconcile("config.toml", []byte("model = \"gpt-5\"\n"), []byte(live), []byte("model = \"gpt-5.5\"\n"))
	if err != nil || got.Action != ReconcileWrite {
		t.Fatalf("Reconcile = %+v, %v; want a write", got, err)
	}
	for _, want := range []string{`model = 'gpt-5.5'`, `trust_level = 'trusted'`} {
		if !strings.Contains(string(got.Content), want) {
			t.Errorf("content %s lacks %s", got.Content, want)
		}
	}
}

func bytesOrNil(text string) []byte {
	if text == "" {
		return nil
	}
	return []byte(text)
}

// TestReconcileKeepsMemberOrder pins that a reconciled JSON-family main config
// keeps the live file's member order, appends the launcher's new keys in the
// launcher's order, and rewrites a live file whose launcher-owned object is
// reordered, since the order of a permission object decides its effect.
func TestReconcileKeepsMemberOrder(t *testing.T) {
	got, err := Reconcile("opencode.jsonc", nil,
		[]byte(`{"theme":"dark","model":"x"}`),
		[]byte(`{"permission":{"bash":{"*":"ask","git status":"allow","git *":"deny"}}}`))
	if err != nil || got.Action != ReconcileWrite {
		t.Fatalf("Reconcile = %+v, %v; want a write", got, err)
	}
	assertMemberOrder(t, got.Content, "theme", "model", "permission", "*", "git status", "git *")

	launcher := []byte(`{"permission":{"bash":{"*":"ask","git status":"allow","git *":"deny"}}}`)
	reordered := []byte(`{"permission":{"bash":{"*":"ask","git *":"deny","git status":"allow"}}}`)
	got, err = Reconcile("opencode.jsonc", launcher, reordered, launcher)
	if err != nil || got.Action != ReconcileWrite {
		t.Fatalf("Reconcile(reordered live) = %+v, %v; want a write", got, err)
	}
	assertMemberOrder(t, got.Content, "*", "git status", "git *")
}

// TestReconcileInsertsANewLauncherKeyAfterItsPredecessor pins that a launcher
// key added to an object the agent also wrote into lands right after the
// launcher key before it, so the agent's own rule keeps its place after the
// launcher's rules instead of falling between them.
func TestReconcileInsertsANewLauncherKeyAfterItsPredecessor(t *testing.T) {
	got, err := Reconcile("opencode.jsonc",
		[]byte(`{"bash":{"*":"ask","git *":"deny"}}`),
		[]byte(`{"bash":{"*":"ask","git *":"deny","rm *":"allow"}}`),
		[]byte(`{"bash":{"*":"ask","git status":"allow","git *":"deny"}}`))
	if err != nil || got.Action != ReconcileWrite {
		t.Fatalf("Reconcile = %+v, %v; want a write", got, err)
	}
	assertMemberOrder(t, got.Content, "*", "git status", "git *", "rm *")

	got, err = Reconcile("opencode.jsonc", nil,
		[]byte(`{"bash":{"agent":"allow","b":"deny"}}`),
		[]byte(`{"bash":{"a":"ask","b":"deny"}}`))
	if err != nil || got.Action != ReconcileWrite {
		t.Fatalf("Reconcile = %+v, %v; want a write", got, err)
	}
	assertMemberOrder(t, got.Content, "agent", "a", "b")
}

// TestLauncherOrderPlacesLauncherKeysAroundAgentKeys pins the member order
// applyLauncherKeys writes: held launcher keys take the launcher's relative
// order in their slots, a new launcher key follows its launcher predecessor, a
// leading run of new keys goes before the first held launcher key, and agent
// keys keep their slots.
func TestLauncherOrderPlacesLauncherKeysAroundAgentKeys(t *testing.T) {
	cases := map[string]struct{ live, launcher, want string }{
		"held keys reordered around an agent key": {`{"b":1,"agent":1,"a":1}`, `{"a":1,"b":1}`, "a,agent,b"},
		"a new key after its predecessor":         {`{"a":1,"agent":1}`, `{"a":1,"n":1}`, "a,n,agent"},
		"a leading new key before the first held": {`{"agent":1,"b":1}`, `{"n":1,"b":1}`, "agent,n,b"},
		"no held key appends the launcher":        {`{"agent":1}`, `{"n":1,"m":1}`, "agent,n,m"},
		"an empty key name is a key like others":  {`{"":1,"agent":1}`, `{"":1,"n":1}`, ",n,agent"},
	}
	for name, tc := range cases {
		got := strings.Join(launcherOrder(objectOf(t, tc.live), objectOf(t, tc.launcher)), ",")
		if got != tc.want {
			t.Errorf("%s: order = %q, want %q", name, got, tc.want)
		}
	}
}
