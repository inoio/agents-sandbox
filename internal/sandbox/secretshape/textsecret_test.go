package secretshape_test

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

func TestTextLeaksSecretRefusesALiteralSecretAssignment(t *testing.T) {
	leaking := map[string]string{
		"exported api key":          "Run it with:\n\n    export OPENAI_API_KEY=abc123def456ghi\n",
		"bare token":                "TOKEN=deadbeef1234\n",
		"yaml password":             "db:\n  password: hunter2hunter2\n",
		"inline code":               "Use `ANTHROPIC_API_KEY=sk_live_abcdefghij12` for tests.",
		"quoted js api key":         "const config = { apiKey = \"abcdefghijklmnopqrstu\" };",
		"quoted json key":           `{"client_secret": "abcd1234efgh"}`,
		"long secret without digit": "SECRET=abcdefghijklmnop\n",
		"vendor token in prose":     "my key is ghp_abcdefghijklmnopqrstuvwxyz0123",
		"session leaf marker":       "SESSION=abcd1234abcd\n",
		"second assignment":         "MODE=fast API_KEY=abcd1234efgh",
	}
	for name, text := range leaking {
		if !secretshape.TextLeaksSecret([]byte(text)) {
			t.Errorf("%s: TextLeaksSecret(%q) = false, want true", name, text)
		}
	}
}

func TestTextLeaksSecretAcceptsInstructionProse(t *testing.T) {
	plain := map[string]string{
		"placeholder reference": "export OPENAI_API_KEY=${OPENAI_API_KEY}\n",
		"shell variable":        "TOKEN=$GITHUB_TOKEN\n",
		"command substitution":  "TOKEN=$(gh auth token)\n",
		"angle placeholder":     "export OPENAI_API_KEY=<your-api-key>\n",
		"short value":           "TOKEN=abc12\n",
		"word below key length": "SECRET=abcdefghijklmno\n",
		"prose after a colon":   "Password: required for login.\n",
		"token count":           "max_tokens: 4096\n",
		"large token count":     "max_tokens: 128000000\n",
		"key file location":     "TOKEN_FILE=/run/secrets/token1\n",
		"non-secret name":       "MODEL=claude-sonnet-4-5-20250929\n",
		"heading":               "# Secrets\n\nNever commit credentials.\n",
		"empty":                 "",
		"ellipsis":              "export OPENAI_API_KEY=abc...\n",
	}
	for name, text := range plain {
		if secretshape.TextLeaksSecret([]byte(text)) {
			t.Errorf("%s: TextLeaksSecret(%q) = true, want false", name, text)
		}
	}
}

func TestTextLeaksSecretRefusesAStoredSecretNumber(t *testing.T) {
	if !secretshape.TextLeaksSecret([]byte("PIN=12345678\n")) {
		t.Error("a numeric value under a stored-secret name (PIN) must be refused")
	}
}

func TestTextLeaksSecretJoinsAContinuedCommand(t *testing.T) {
	if !secretshape.TextLeaksSecret(
		[]byte("Fetch it:\n\n    curl \\\n      -u alice:hunter2 https://api.example.com\n"),
	) {
		t.Error("a curl password on a continued line was not refused")
	}
	if secretshape.TextLeaksSecret([]byte("Fetch it:\n\n    curl \\\n      https://api.example.com\n")) {
		t.Error("a continued curl command without a password was refused")
	}
}

func TestTextLeaksSecretReadsALineBeforeJoiningIt(t *testing.T) {
	if !secretshape.TextLeaksSecret([]byte("prefix\\\nghp_abcdefghijklmnopqrstuvwxyz0123\n")) {
		t.Error("a token on the line after a continuation was not refused")
	}
}

func TestTextLeaksSecretReadsAQuotedPasswordAcrossLines(t *testing.T) {
	if !secretshape.TextLeaksSecret([]byte("curl -u 'alice:\nhunter2' https://api.example.com\n")) {
		t.Error("a quoted curl password spanning lines was not refused")
	}
}

func TestTextLeaksSecretReadsAContinuedAssignment(t *testing.T) {
	if !secretshape.TextLeaksSecret([]byte("export DB_PASSWORD=\\\nhunter2secret\n")) {
		t.Error("a secret assignment continued on the next line was not refused")
	}
}

func TestTextLeaksSecretReadsQuotesInsideASubstitution(t *testing.T) {
	if !secretshape.TextLeaksSecret([]byte(`curl -u "$(printf "a;b")":hunter2 https://x.example.com` + "\n")) {
		t.Error("a password after a quoted substitution with inner quotes was not refused")
	}
}

func TestTextLeaksSecretRefusesALiteralDefault(t *testing.T) {
	if !secretshape.TextLeaksSecret([]byte(`curl -u "alice:${PASS:-s3cret}" https://x.example.com` + "\n")) {
		t.Error("a literal password default was not refused")
	}
}
