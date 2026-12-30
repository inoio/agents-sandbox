package docsexamples

import (
	"fmt"
	"sort"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// Check extracts every marked YAML example under root and validates each one
// against the loader its schema names. Violations from extraction and
// validation are returned together, ordered stably by path then line.
func Check(root string) ([]Violation, error) {
	examples, violations, err := Extract(root)
	if err != nil {
		return nil, err
	}
	for _, example := range examples {
		var validationErr error
		switch example.Schema {
		case SchemaConfig:
			validationErr = viperconfig.ValidateConfigDocument([]byte(example.Body))
		case SchemaSecret:
			validationErr = envsecret.ValidateSecretSpecYAMLData([]byte(example.Body))
		case SchemaYAML:
			validationErr = validateYAMLSyntax([]byte(example.Body))
		}
		if validationErr != nil {
			violations = append(violations, Violation{
				Path:    example.Path,
				Line:    example.Line,
				Message: fmt.Sprintf("%s example: %v", example.Schema, validationErr),
			})
		}
	}
	sort.SliceStable(violations, func(i, j int) bool {
		if violations[i].Path != violations[j].Path {
			return violations[i].Path < violations[j].Path
		}
		return violations[i].Line < violations[j].Line
	})
	return violations, nil
}

// validateYAMLSyntax parses any YAML document without requiring a mapping, so
// sequences, scalars, and other valid YAML pass while syntax errors fail.
func validateYAMLSyntax(body []byte) error {
	var document yaml.Node
	return yaml.Unmarshal(body, &document)
}
