package modelsdev

import (
	_ "embed"
)

// embeddedCatalogue is the pinned extract of https://models.dev/api.json.
// Regenerate it with `make modelsdev-catalogue`; a refresh is an ordinary PR
// whose diff is reviewed.
//
//go:embed data/catalogue.json
var embeddedCatalogue []byte
