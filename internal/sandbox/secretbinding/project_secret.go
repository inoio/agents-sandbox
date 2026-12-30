package secretbinding

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// projectSecretError reports a project secret file that could not be checked.
// Its message names the path but never includes parser or file content.
type projectSecretError struct {
	path string
}

func (err *projectSecretError) Error() string {
	return fmt.Sprintf("project secret file %s cannot be checked", err.path)
}

// ProjectDeclaration returns the project secret file that declares envVar, or
// an empty name when neither project secret file declares it. It inspects the
// project path even when paths withholds that layer until approval; a file that
// cannot be checked is an error because it may declare the name.
func ProjectDeclaration(paths configpaths.ConfigPaths, envVar string) (string, error) {
	projectDir := configpaths.WithProjectLayer(paths).ProjectConfigDir()
	if projectDir == "" {
		return "", nil
	}

	yamlName := configpaths.EnvSecretFileName + ".yaml"
	yamlPath := filepath.Join(projectDir, yamlName)
	legacyName := configpaths.EnvSecretFileName
	legacyPath := filepath.Join(projectDir, legacyName)
	if err := checkProjectSecretFile(yamlPath); err != nil {
		return "", err
	}
	if err := checkProjectSecretFile(legacyPath); err != nil {
		return "", err
	}

	yamlNames, err := envsecret.SecretSpecNames(projectDir)
	if err != nil {
		return "", &projectSecretError{path: yamlPath}
	}
	if yamlNames[envVar] {
		return yamlName, nil
	}

	legacyNames, err := envsecret.LegacySecretSpecNames(projectDir)
	if err != nil {
		return "", &projectSecretError{path: legacyPath}
	}
	if legacyNames[envVar] {
		return legacyName, nil
	}
	return "", nil
}

func checkProjectSecretFile(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &projectSecretError{path: path}
	}
	if !info.Mode().IsRegular() {
		return &projectSecretError{path: path}
	}
	return nil
}
