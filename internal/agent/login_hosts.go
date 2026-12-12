package agent

// LoginHostsDescriber declares the hosts a harness's logins reach to renew
// their tokens, beyond the model API the session itself uses. A learned egress
// lock keeps them: a session that did not renew its login never reaches them,
// so the observation alone would lock the agent out at its next renewal. It is
// optional, discovered by type assertion like the other capabilities.
type LoginHostsDescriber interface {
	// LoginHosts maps a login provider, as the home read-back names it, to the
	// hosts its token renewal reaches. A provider mapped to no host renews
	// without one (a long-lived token, or renewal at its model API); a provider
	// the map lacks has unknown hosts.
	LoginHosts() map[string][]string
}

// AsLoginHostsDescriber returns the agent's LoginHostsDescriber, if it
// implements one.
func AsLoginHostsDescriber(a Agent) (LoginHostsDescriber, bool) {
	describer, ok := a.(LoginHostsDescriber)
	return describer, ok
}

// Login hosts shared by several harnesses' logins.
const (
	anthropicLoginHost = "platform.claude.com"
	openAILoginHost    = "auth.openai.com"
	xAILoginHost       = "auth.x.ai"
	kimiLoginHost      = "auth.kimi.com"
)
