package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|undecided)$ RETURN_ZERO reason="allow() is the zero Decision and undecided the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"math"
	"regexp"
	"slices"
	"strconv"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

const (
	piMCPServersKey  = "mcpServers"
	piMCPEndpointKey = "url"
	// piMCPRunsProgram is the reason a stdio server's launcher or one of its
	// command fields is left out.
	piMCPRunsProgram = "runs a program"
	// piMCPHostlessKey is the refusal of a credential header on a server whose
	// url the rules cannot read.
	piMCPHostlessKey = "the server spells no url agents-sandbox can read, so it stores its header for no endpoint"
	//nolint:gosec // G101: a refusal meaning, not a credential
	piMCPOAuthSecret = "stores an OAuth client secret for a metadata-selected endpoint; sign in inside the sandbox"
	piMCPOAuthMeta   = "trusts an authorization server metadata endpoint; sign in inside the sandbox"
	//nolint:gosec // G101: a refusal meaning, not a credential
	piMCPAuthToken = "sends a pi provider's credential to the server; sign in inside the sandbox"

	piMCPStdioType = "stdio"
)

// piMCPServerNamePattern is the server-name grammar pi's mcp.json schema pins:
// letters, digits, underscores and hyphens.
var piMCPServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// piMCPExposures are the values pi's MCP exposure fields accept, including the
// deprecated codemode-deferred alias, sorted.
var piMCPExposures = []string{"codemode", "codemode-deferred", "deferred", "direct", "hidden"}

// piMCPProtocols are the MCP protocol revisions pi 1.12.0 accepts, sorted.
var piMCPProtocols = []string{"2026-07-28", claudeAutoMode}

// piMCPTypes are the HTTP server type spellings pi's schema accepts; the
// streamable-http spelling names the same transport.
var piMCPTypes = []string{schemeHTTP, "streamable-http"}

// piMCPServerKeySegment matches a server name, showing it in a refusal when it
// fits the grammar.
var piMCPServerKeySegment = segment{
	names: nil, match: nil, static: false, shown: piMCPServerNamePattern.MatchString,
}

// piMCPServerDecision judges a server entry's name and container: the reviewed
// grammar, and an object entry the field rows below decide.
func piMCPServerDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if !piMCPServerNamePattern.MatchString(keyPath[1]) {
		return refuse(ReasonValueOutsideDomain)
	}
	return objectOnly(node)
}

// piMCPServerEffect states what a server entry does: one that runs a program
// (command, args, cwd, env or the stdio type) is runs a program, and a remote
// server the reviewed rows admit is harmless.
func piMCPServerEffect(
	_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument,
) settingEffect {
	if node.Kind != configdecode.TransferObject {
		return undecided
	}
	for _, name := range []string{hookCommand, "args", "cwd", "env"} {
		if lookupChild(node, name) != nil {
			return runsProgram(piMCPRunsProgram)
		}
	}
	kind := lookupChild(node, "type")
	if kind == nil {
		return harmless
	}
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar never spells the stdio word"
	if kind.Kind == configdecode.TransferString &&
		kind.Scalar == piMCPStdioType {
		return runsProgram(piMCPRunsProgram)
	}
	return harmless
}

// piMCPTypeDecision judges an HTTP server's type: http, streamable-http or
// absent import, stdio is fixed left out with its program reason, and any
// other word asks about the import.
func piMCPTypeDecision(_ []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar never spells the stdio word"
	if node.Kind == configdecode.TransferString &&
		node.Scalar == piMCPStdioType {
		return refuseOutsideDomain(piMCPRunsProgram)
	}
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="no reviewed type word is a number, boolean, or null word"
	return wordIn(node, node.Kind == configdecode.TransferString &&
		slices.Contains(piMCPTypes, node.Scalar))
}

// piMCPTypeEffect states the effect of a server type: stdio runs a program,
// an off-list word asks, and the reviewed HTTP spellings are harmless.
func piMCPTypeEffect(
	_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument,
) settingEffect {
	if node.Kind != configdecode.TransferString {
		return harmless
	}
	switch {
	case node.Scalar == piMCPStdioType:
		return runsProgram(piMCPRunsProgram)
	case slices.Contains(piMCPTypes, node.Scalar):
		return harmless
	default:
		return unknownWordEffect()
	}
}

// piMCPTimeoutDecision admits a positive number of seconds, the schema's
// exclusive minimum zero. The parse hands zero for a word it cannot read and
// ±Inf past the float range, so the zero and infinity terms refuse them and
// the parse's own error need not be looked at.
func piMCPTimeoutDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferNumber {
		return refuse(ReasonValueOutsideDomain)
	}
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="strconv.ParseFloat only special-cases bitSize 32, so any other size behaves as the float64 one"
	seconds, _ := strconv.ParseFloat(node.Scalar, 64)
	if seconds <= 0 || math.IsNaN(seconds) {
		return refuse(ReasonValueOutsideDomain)
	}
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the zero term refuses every negative value, so the infinity term only ever sees the positive one"
	if math.IsInf(seconds, 0) {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
}

// piMCPEndpointOf is the endpoint a credential header of server is scoped to,
// or the refusal of a server whose url the rules cannot read.
func piMCPEndpointOf(ctx *PolicyContext, server string) (piCredentialEndpoint, *Decision) {
	address := lookupMember(ctx.Document, piMCPServersKey, server, piMCPEndpointKey)
	if address == nil || address.Kind != configdecode.TransferString {
		decision := refuse(ReasonCredentialUnclassified)
		decision.Meaning = piMCPHostlessKey
		return piCredentialEndpoint{}, &decision
	}
	endpoint, kind, ok := piBaseURLEndpoint(address.Scalar)
	if !ok {
		decision := refuseOutsideDomain(piUnreadableEndpoint)
		return piCredentialEndpoint{}, &decision
	}
	return piCredentialEndpoint{url: endpoint, kind: kind}, nil
}

// piMCPHeadersDecision admits a server's header table, an empty one included;
// each header is decided by its own row.
func piMCPHeadersDecision(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferObject && len(node.Members) == 0 {
		return allow()
	}
	return mcpHeadersDecision(node)
}

// piMCPRows are the rows for pi's mcp.json file: each server is one part whose
// reviewed fields travel, its credential headers store as header-scoped
// secrets, and the fields that start a program or send credentials to an
// endpoint the server's metadata or pi's provider entry selects stay out. The
// save holds an existing server's URL and headers at the baseline and leaves
// every other change out, by file.
var piMCPRows = []policyRow{
	row(objectRow, named(piMCPServersKey)).saved().having(harmless),
	row(pathRow(piMCPServerDecision), named(piMCPServersKey), piMCPServerKeySegment).
		uncompared().consenting(piMCPServerConsent).asMCPServer(piMCPServerEffect),
	row(pathRow(piMCPTypeDecision), named(piMCPServersKey), piMCPServerKeySegment, named("type")).
		saved().havingEffect(piMCPTypeEffect),
	row(pathRow(piBaseURLDecision), named(piMCPServersKey), piMCPServerKeySegment, named(piMCPEndpointKey)).
		comparingEndpoint().havingEffect(piBaseURLEffect),
	row(valueRow(piMCPHeadersDecision), named(piMCPServersKey), piMCPServerKeySegment, named("headers")).
		saved().having(harmless),
	row(pathRow(piProviderHeaderDecision), named(piMCPServersKey), piMCPServerKeySegment,
		named("headers"), headerKey).
		comparingExactly().consenting(piHeaderConsent).having(harmless),
	row(valueRow(boolOnly), named(piMCPServersKey), piMCPServerKeySegment, named("enabled")).
		saved().having(harmless),
	row(wordRow(piMCPExposures...), named(piMCPServersKey), piMCPServerKeySegment,
		named("exposure")).saved().havingWordList(piMCPExposures, harmless),
	row(objectRow, named(piMCPServersKey), piMCPServerKeySegment, named("toolExposure")).
		saved().having(harmless),
	row(wordRow(piMCPExposures...), named(piMCPServersKey), piMCPServerKeySegment,
		named("toolExposure"), anyKey).saved().havingWordList(piMCPExposures, harmless),
	row(piPlainStringRow, named(piMCPServersKey), piMCPServerKeySegment, named("description")).
		saved().havingWordKnown(func(word string, _ *configdecode.TransferDocument) bool {
		return piReviewedPlainString(word)
	}, harmless),
	row(valueRow(piMCPTimeoutDecision), named(piMCPServersKey), piMCPServerKeySegment, named("timeout")).
		saved().having(harmless),
	row(wordRow(piMCPProtocols...), named(piMCPServersKey), piMCPServerKeySegment,
		named("protocol")).saved().havingWordList(piMCPProtocols, harmless),
	row(objectRow, named(piMCPServersKey), piMCPServerKeySegment, named("oauth")).saved().having(harmless),
	row(objectRow, named(piMCPServersKey), piMCPServerKeySegment, named("auth")).saved().having(harmless),
	piFixedOutPath(piMCPOAuthSecret, named(piMCPServersKey), piMCPServerKeySegment,
		named("oauth"), named("clientSecret")),
	piFixedOutPath(piMCPOAuthMeta, named(piMCPServersKey), piMCPServerKeySegment,
		named("oauth"), named("authServerMetadataUrl")),
	piFixedOutPath(piMCPAuthToken, named(piMCPServersKey), piMCPServerKeySegment,
		named("auth"), named("provider")),
	piFixedOutPath(piMCPRunsProgram, named(piMCPServersKey), piMCPServerKeySegment, named(hookCommand)),
	piFixedOutPath(piMCPRunsProgram, named(piMCPServersKey), piMCPServerKeySegment, named("args")),
	piFixedOutPath(piMCPRunsProgram, named(piMCPServersKey), piMCPServerKeySegment, named("cwd")),
	piFixedOutPath(piMCPRunsProgram, named(piMCPServersKey), piMCPServerKeySegment, named("env")),
}
