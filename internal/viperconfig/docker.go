package viperconfig

// DockerSource identifies the explicit source a docker-capability value came
// from. The constants are numbered by precedence, most significant first: flag
// > env > config.
type DockerSource uint8

const (
	// DockerSourceNone means no explicit docker source is present.
	DockerSourceNone DockerSource = iota
	// DockerSourceDockerFlag is the --docker flag.
	DockerSourceDockerFlag
	// DockerSourceDockerEnv is AGENTS_SANDBOX_DOCKER.
	DockerSourceDockerEnv
	// DockerSourceDockerConfig is the docker config key.
	DockerSourceDockerConfig
)

// DockerSourceValue is one present docker-capability source and the value it
// carries.
type DockerSourceValue struct {
	Source DockerSource
	Value  bool
}

// EffectiveDockerSource returns the present source with the highest precedence,
// or the zero DockerSourceValue when no source is present. A source counts as
// present as soon as it is passed, a present-but-false one included, so an
// explicit "off" suppresses every lower-precedence source instead of being
// re-enabled by it. Sources are examined in order, so the first of several with
// equal precedence wins.
func EffectiveDockerSource(sources ...DockerSourceValue) DockerSourceValue {
	var winner DockerSourceValue
	for _, source := range sources {
		if source.Source == DockerSourceNone {
			continue
		}
		if winner.Source == DockerSourceNone || source.Source < winner.Source {
			winner = source
		}
	}
	return winner
}
