package driver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCurlLessProjectDockerfileIsCurlFree(t *testing.T) {
	dockerfile := string(CurlLessProjectDockerfile)
	if !strings.HasPrefix(dockerfile, "FROM debian:trixie-slim\n") {
		t.Errorf("curl-less fixture base =\n%s\nwant debian:trixie-slim", dockerfile)
	}
	if strings.Contains(strings.ToLower(dockerfile), "curl") {
		t.Errorf("curl-less fixture must not mention or install curl:\n%s", dockerfile)
	}
	if !strings.Contains(dockerfile, "LABEL "+TestImageLabelKey+"="+TestImageLabelValue) {
		t.Errorf("curl-less fixture lacks the test image label:\n%s", dockerfile)
	}
	if !strings.Contains(dockerfile, "trixie-backports") || !strings.Contains(dockerfile, "git") {
		t.Errorf("curl-less fixture must install git >= 2.48 for relative worktrees:\n%s", dockerfile)
	}
}

func TestBuildProjectImageWithDockerfileWritesTheCustomFixture(t *testing.T) {
	root := t.TempDir()
	project := ProjectDir(root, "capture")
	custom := []byte("FROM debian:trixie-slim\n")
	capture := filepath.Join(project, "captured.dockerfile")
	binary := filepath.Join(root, "agents-sandbox")
	script := "#!/bin/sh\ncp .agents-sandbox/Dockerfile " + shellQuotePath(capture) + "\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake launcher: %v", err)
	}

	if _, err := BuildProjectImageWithDockerfile(root, binary, project, "opencode2", false, custom); err != nil {
		t.Fatalf("BuildProjectImageWithDockerfile() error = %v", err)
	}
	got, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read captured fixture: %v", err)
	}
	if string(got) != string(custom) {
		t.Errorf("built Dockerfile = %q, want %q", got, custom)
	}
	if _, err := os.Stat(filepath.Join(project, ".agents-sandbox", "Dockerfile")); !os.IsNotExist(err) {
		t.Errorf("fixture remained after build: %v", err)
	}
}

func shellQuotePath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
