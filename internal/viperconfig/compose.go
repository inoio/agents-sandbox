package viperconfig

import "slices"

// ComposeSource identifies the explicit source a docker-compose-capability
// value came from. The constants are numbered by precedence, most significant
// first: flag > env > config.
type ComposeSource uint8

const (
	// ComposeSourceNone means no explicit docker-compose source is present.
	ComposeSourceNone ComposeSource = iota
	// ComposeSourceFlag is the --docker-compose flag.
	ComposeSourceFlag
	// ComposeSourceEnv is AGENTS_SANDBOX_DOCKER_COMPOSE.
	ComposeSourceEnv
	// ComposeSourceConfig is the docker-compose config key.
	ComposeSourceConfig
)

// ComposeSourceValue is one present docker-compose-capability source and the
// value it carries.
type ComposeSourceValue struct {
	Source ComposeSource
	Value  bool
}

// EffectiveComposeSource returns the present source with the highest precedence,
// or the zero ComposeSourceValue when no source is present. A source counts as
// present as soon as it is passed, a present-but-false one included, so an
// explicit "off" suppresses every lower-precedence source instead of being
// re-enabled by it. Sources are examined in order, so the first of several with
// equal precedence wins.
func EffectiveComposeSource(sources ...ComposeSourceValue) ComposeSourceValue {
	var winner ComposeSourceValue
	for _, source := range sources {
		if source.Source == ComposeSourceNone {
			continue
		}
		if winner.Source == ComposeSourceNone || source.Source < winner.Source {
			winner = source
		}
	}
	return winner
}

// ComposeSource reports which explicit source the config's docker-compose value
// came from, or ComposeSourceNone when no explicit source is present.
func (c Config) ComposeSource() ComposeSource {
	return EffectiveComposeSource(c.composeSources...).Source
}

// ComposeExplicit reports whether the config's docker-compose value came from an
// explicit source, so it overrides any project-Dockerfile content signal.
func (c Config) ComposeExplicit() bool { return len(c.composeSources) > 0 }

// ComposeSources returns a copy of every explicit docker-compose source layer
// captured at resolution time, highest precedence first.
func (c Config) ComposeSources() []ComposeSourceValue {
	return slices.Clone(c.composeSources)
}
