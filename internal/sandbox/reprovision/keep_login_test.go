package reprovision

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// apiKeyAuth is the provisioned API-key-mode store a keep-login entry writes.
const apiKeyAuth = `{"auth_mode":"apikey","OPENAI_API_KEY":"$MSB_OPENAI_API_KEY"}`

const authPath = "/home/dev/.codex/auth.json"

// provisionAuth provisions the keep-login auth.json over the sandbox's current
// content and reports whether it was written.
func provisionAuth(t *testing.T, current map[string][]byte) bool {
	t.Helper()
	fs := newProvisionTestFS(current)
	sb := &msbtest.MockSandbox{FSValue_: fs}
	cf := &ConfigFiles{
		HomeFiles: map[string][]byte{authPath: []byte(apiKeyAuth)},
		KeepLogin: map[string]bool{authPath: true},
	}
	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return fs.Writes[authPath] != nil
}

func TestProvisionKeepsARenewingLoginAtAKeepLoginTarget(t *testing.T) {
	for name, current := range map[string]string{
		"codex chatgpt login": `{"auth_mode":"chatgpt","OPENAI_API_KEY":null,` +
			`"tokens":{"access_token":"a","refresh_token":"r"}}`,
		"camel-case refresh token": `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`,
		"refresh token in a list":  `{"logins":[{"refresh_token":"r"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if provisionAuth(t, map[string][]byte{authPath: []byte(current)}) {
				t.Error("a renewing login was overwritten")
			}
		})
	}
}

func TestProvisionWritesAKeepLoginTargetWithoutARenewingLogin(t *testing.T) {
	for name, current := range map[string]map[string][]byte{
		"absent":               nil,
		"plain-text api key":   {authPath: []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-proj-real"}`)},
		"empty refresh token":  {authPath: []byte(`{"tokens":{"refresh_token":""}}`)},
		"refresh token number": {authPath: []byte(`{"refresh_token":7}`)},
		"not json":             {authPath: []byte(`OPENAI_API_KEY=x`)},
	} {
		t.Run(name, func(t *testing.T) {
			if !provisionAuth(t, current) {
				t.Error("the keep-login target was not written")
			}
		})
	}
}

func TestProvisionOverwritesAPlainHomeFileRegardlessOfItsContent(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{authPath: []byte(`{"refresh_token":"r"}`)})
	sb := &msbtest.MockSandbox{FSValue_: fs}
	cf := &ConfigFiles{HomeFiles: map[string][]byte{authPath: []byte(apiKeyAuth)}}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if fs.Writes[authPath] == nil {
		t.Error("a home file without keep-login was not written")
	}
}

func TestProvisionWritesAKeepLoginTargetWhoseListHoldsNoRefreshToken(t *testing.T) {
	if !provisionAuth(t, map[string][]byte{authPath: []byte(`{"accounts":[{"name":"a"}]}`)}) {
		t.Error("a list without a refresh token was taken for a login")
	}
}

func TestLoadHomeFilesMarksTheKeepLoginTargets(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "auth.json", "{}")
	testutil.WriteFile(t, dir, "rc", "x")
	testutil.WriteFile(t, dir, "config.yaml",
		"home:\n  .codex/auth.json:\n    source: auth.json\n    keep-login: true\n  .rc: rc\n")

	_, _, keepLogin, _, err := loadHomeFiles([]string{dir}, "/home/dev", nil, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("loadHomeFiles: %v", err)
	}
	if !keepLogin["/home/dev/.codex/auth.json"] || keepLogin["/home/dev/.rc"] {
		t.Errorf("keepLogin = %v, want only the keep-login target", keepLogin)
	}
}
