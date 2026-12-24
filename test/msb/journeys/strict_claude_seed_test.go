package journeys

import (
	"encoding/json"
	"strings"
	"testing"
)

// The seed fixtures are the host files the journeys put under the home, so each
// must parse and carry what its journey asserts on.
func TestClaudeSeedHostConfigsAreSettingsDocuments(t *testing.T) {
	c := &Context{Harness: Harnesses[claudeCodeAgentName]}
	for name, build := range map[string]func(*Context) (map[string]string, error){
		"key":          claudeSeedHostConfig,
		"subscription": claudeSubscriptionHostConfig,
	} {
		files, err := build(c)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var settings struct {
			Model string            `json:"model"`
			Env   map[string]string `json:"env"`
		}
		if err := json.Unmarshal([]byte(files[claudeSeedSettingsRelPath]), &settings); err != nil {
			t.Fatalf("%s: settings.json is not JSON: %v", name, err)
		}
		if settings.Model != claudeSeedModelName {
			t.Errorf("%s: model = %q, want %q", name, settings.Model, claudeSeedModelName)
		}
		holdsKey := settings.Env[claudeSeedKeyEnvVar] == claudeSeedKeyValue
		if holdsKey != (name == "key") {
			t.Errorf("%s: holds the key = %v", name, holdsKey)
		}
	}
}

// A subscription host has a login store beside its settings, and the seed's
// exclusion check matches on content, so the store must hold no static value.
func TestClaudeSubscriptionHostHoldsALoginStoreWithTokens(t *testing.T) {
	files, err := claudeSubscriptionHostConfig(&Context{Harness: Harnesses[claudeCodeAgentName]})
	if err != nil {
		t.Fatal(err)
	}
	store, ok := files[claudeSubscriptionLoginStoreRelPath]
	if !ok {
		t.Fatalf("no login store in %v", files)
	}
	if !json.Valid([]byte(store)) ||
		!strings.Contains(
			store,
			claudeSubscriptionAccessToken,
		) || !strings.Contains(store, claudeSubscriptionRefreshToken) {
		t.Errorf("login store = %q, want JSON holding both synthetic tokens", store)
	}
	if got := Harnesses[claudeCodeAgentName].Learn.HostLoginStore[claudeSubscriptionLoginStoreRelPath]; got != store {
		t.Errorf("adapter's login store %q differs from the seeded one %q", got, store)
	}
}

func TestClaudeKeyApprovalIsTheEnvRouteDialog(t *testing.T) {
	approval := claudeKeyApproval()
	if approval.Marker == "" || len(approval.SelectKeys) == 0 || len(approval.ConfirmKeys) == 0 {
		t.Errorf("approval = %+v, want the marker and both key sequences", approval)
	}
}
