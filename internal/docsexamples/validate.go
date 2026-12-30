package docsexamples

import (
	"fmt"
	"sort"

	"github.com/inoio/agents-sandbox/internal/configdecode"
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
			_, validationErr = configdecode.Decode(configdecode.FormatYAML, []byte(example.Body))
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
