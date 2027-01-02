package modelsdev

// sdkDefaultHosts is the reviewed endpoint host of each catalogued provider
// whose catalogue entry names no API URL because its SDK package addresses one
// fixed default endpoint. Each host was read from the package's own default
// base URL (verified 2026-12-13 against @ai-sdk/anthropic 4.0.120, openai
// 4.0.134, google 4.0.139, groq 4.0.95, mistral 4.0.99, xai 5.0.62, cerebras
// 3.0.106, cohere 4.0.97, deepinfra 3.0.107, perplexity 5.0.47, togetherai
// 3.0.108), and re-read 2027-01-02 against what opencode2 v2.7.0 calls: its own
// packages/ai providers, and @ai-sdk/perplexity 5.0.55 from npm. An entry binds a provider's secret to that host, so a change is
// reviewed like a transfer policy row.
var sdkDefaultHosts = map[string]string{
	"anthropic":  "api.anthropic.com",
	"openai":     "api.openai.com",
	"google":     "generativelanguage.googleapis.com",
	"groq":       "api.groq.com",
	"mistral":    "api.mistral.ai",
	"xai":        "api.x.ai",
	"cerebras":   "api.cerebras.ai",
	"cohere":     "api.cohere.com",
	"deepinfra":  "api.deepinfra.com",
	"perplexity": "api.perplexity.ai",
	"togetherai": "api.together.xyz",
}

// providersWithoutDefaultHost are the catalogued providers without an API URL
// that have no reviewed default host: their endpoint is bound to a region, an
// account, or a deployment, or their SDK was not reviewed. A literal key of
// one needs a baseURL in the config to be scoped.
var providersWithoutDefaultHost = []string{
	"aihubmix", "amazon-bedrock", "azure", "azure-cognitive-services", "cloudflare-ai-gateway",
	"cloudflare-workers-ai", "databricks", "gitlab", "google-vertex", "google-vertex-anthropic", "infomaniak",
	"neon", "qvac", "salad-cloud", "sap-ai-core", "snowflake-cortex", "venice", "vercel", "watsonx",
}

// DefaultHost returns the reviewed endpoint host of a catalogued provider
// whose catalogue entry names no API URL, and whether it has one.
func DefaultHost(provider string) (string, bool) {
	host, ok := sdkDefaultHosts[provider]
	return host, ok
}
