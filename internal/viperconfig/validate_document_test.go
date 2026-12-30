package viperconfig

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateConfigDocumentAcceptsPublishedPortsExample(t *testing.T) {
	data := []byte(
		"ports:\n  - \"3000\"        # guest 3000 -> host 3000\n  - 8080:3000     # guest 3000 -> host 8080\n",
	)
	if err := ValidateConfigDocument(data); err != nil {
		t.Fatalf("ValidateConfigDocument: %v", err)
	}
}

func TestValidateConfigDocumentRejectsUnquotedPort(t *testing.T) {
	err := ValidateConfigDocument([]byte("ports:\n  - 3000\n"))
	if err == nil || !strings.Contains(err.Error(), "launcher config ports") || errors.Unwrap(err) == nil {
		t.Fatalf("error = %v, want launcher config ports with a wrapped cause", err)
	}
}

func TestValidateConfigDocumentRejectsInvalidNetworkSetting(t *testing.T) {
	err := ValidateConfigDocument([]byte("network:\n  intercept-tls: sometimes\n"))
	if err == nil || !strings.Contains(err.Error(), "launcher config network.intercept-tls") {
		t.Fatalf("error = %v, want invalid intercept-tls rejected", err)
	}
}

func TestValidateConfigDocumentRejectsScalarHomeManifest(t *testing.T) {
	err := ValidateConfigDocument([]byte("home: invalid\n"))
	if err == nil || !strings.Contains(err.Error(), "home must be a map of target to source") {
		t.Fatalf("error = %v, want scalar home manifest rejected", err)
	}
}

func TestValidateConfigDocumentRejectsInvalidHomeHook(t *testing.T) {
	err := ValidateConfigDocument([]byte("home:\n  .x:\n    source: x\n    hook: sometimes\n"))
	if err == nil || !strings.Contains(err.Error(), `hook must be "startup", "docker", or "ready"`) {
		t.Fatalf("error = %v, want invalid home hook rejected", err)
	}
}

func TestValidateConfigDocumentIgnoresLauncherEnvironment(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_PORTS", "not-a-port")
	if err := ValidateConfigDocument([]byte("ports:\n  - \"3000\"\n")); err != nil {
		t.Fatalf("valid document rejected under bad env: %v", err)
	}
	if err := ValidateConfigDocument([]byte("ports:\n  - 3000\n")); err == nil {
		t.Fatal("invalid document accepted under bad env")
	}
}
