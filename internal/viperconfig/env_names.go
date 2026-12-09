package viperconfig

// EnvVarNames returns the environment variable name bound to key: the
// canonical AGENTS_SANDBOX_<KEY> name. A caller testing whether the
// environment supplies a key checks this name.
func EnvVarNames(key string) []string {
	return []string{envVarName(EnvPrefix, key)}
}
