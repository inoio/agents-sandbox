package transfer

// gomutants:disable-regexp ^\s*return\sundecided$ RETURN_ZERO reason="undecided is the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

// EffectKind is what a setting changes for the user, compared with what applies in
// the sandbox without it.
type EffectKind int

const (
	// EffectUndecided marks a setting nobody classified.
	EffectUndecided EffectKind = iota
	// EffectHarmless marks a setting that neither restricts nor loosens
	// anything and runs no program.
	EffectHarmless
	// EffectRestricts marks a setting that limits what the agent may do.
	EffectRestricts
	// EffectLoosens marks a setting that lets the agent do more, or ask less.
	EffectLoosens
	// EffectRunsProgram marks a setting that runs a program or loads code.
	EffectRunsProgram
)

// ImportAdvice is what an import suggests for a setting.
type ImportAdvice int

const (
	// AdviseNothing leaves the choice to the user.
	AdviseNothing ImportAdvice = iota
	AdviseTakeOver
	AdviseLeaveOut
)

// settingEffect is the reviewed effect of one setting.
type settingEffect struct {
	kind EffectKind
	// reason says in a few words what the setting does; empty when harmless.
	reason string
	// ownChoice marks a loosening an import still takes over, since the user
	// made it for exactly this purpose.
	ownChoice bool
	// without says what applies in the sandbox without the setting; empty when
	// there is nothing to name.
	without string
	// askAlways marks an undecided setting the user chooses at every import,
	// also once a saved pattern covers it; reason is the warning then.
	askAlways bool
	// withholdsValue keeps a value that may be a token off the summary line.
	withholdsValue bool
	// shellCommand marks a program setting whose command a shell reads, which
	// is all of it that runs.
	shellCommand bool
	// copiesScript marks a shell command whose script an import copies.
	copiesScript bool
	// quoted is config text that reason names, which a line hides where it may
	// be a credential; empty when reason names none.
	quoted string
}

var (
	undecided = settingEffect{
		kind:           EffectUndecided,
		reason:         "",
		ownChoice:      false,
		without:        "",
		askAlways:      false,
		withholdsValue: false,
		shellCommand:   false,
		copiesScript:   false,
		quoted:         "",
	}
	harmless = settingEffect{
		kind:           EffectHarmless,
		reason:         "",
		ownChoice:      false,
		without:        "",
		askAlways:      false,
		withholdsValue: false,
		shellCommand:   false,
		copiesScript:   false,
		quoted:         "",
	}
)

func restricts(reason string) settingEffect {
	return settingEffect{
		kind:           EffectRestricts,
		reason:         reason,
		ownChoice:      false,
		without:        "",
		askAlways:      false,
		withholdsValue: false,
		shellCommand:   false,
		copiesScript:   false,
		quoted:         "",
	}
}

func loosens(reason string) settingEffect {
	return settingEffect{
		kind:           EffectLoosens,
		reason:         reason,
		ownChoice:      false,
		without:        "",
		askAlways:      false,
		withholdsValue: false,
		shellCommand:   false,
		copiesScript:   false,
		quoted:         "",
	}
}

// loosensByChoice is a loosening an import takes over.
func loosensByChoice(reason string) settingEffect {
	return settingEffect{
		kind:           EffectLoosens,
		reason:         reason,
		ownChoice:      true,
		without:        "",
		askAlways:      false,
		withholdsValue: false,
		shellCommand:   false,
		copiesScript:   false,
		quoted:         "",
	}
}

func runsProgram(reason string) settingEffect {
	return settingEffect{
		kind:           EffectRunsProgram,
		reason:         reason,
		ownChoice:      false,
		without:        "",
		askAlways:      false,
		withholdsValue: false,
		shellCommand:   false,
		copiesScript:   false,
		quoted:         "",
	}
}

// runsShellCommand is a program setting whose command a shell reads.
func runsShellCommand(reason string) settingEffect {
	effect := runsProgram(reason)
	effect.shellCommand = true
	return effect
}

// withScript returns a shell command effect whose script an import copies.
func (e settingEffect) withScript() settingEffect {
	e.copiesScript = true
	return e
}

// chosenEveryTime is an undecided setting the user takes over only by choosing
// it at every import, with warning.
func chosenEveryTime(warning string) settingEffect {
	return settingEffect{
		kind:           EffectUndecided,
		reason:         warning,
		ownChoice:      false,
		without:        "",
		askAlways:      true,
		withholdsValue: false,
		shellCommand:   false,
		copiesScript:   false,
		quoted:         "",
	}
}

// unknownWordEffect is an off-list word in a reviewed vocabulary, asked at
// every import with its value withheld since it may be a credential.
func unknownWordEffect() settingEffect {
	effect := chosenEveryTime("uses a value agents-sandbox has not reviewed")
	effect.withholdsValue = true
	return effect
}

// hasUnknownWord reports whether node is a plain string, or holds one in a list,
// outside known.
func hasUnknownWord(node *configdecode.TransferValue, known func(string) bool) bool {
	switch node.Kind {
	case configdecode.TransferString:
		return !holdsReference(node.Scalar) && !known(node.Scalar)
	case configdecode.TransferArray:
		return slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
			return hasUnknownWord(element, known)
		})
	case configdecode.TransferObject, configdecode.TransferNumber, configdecode.TransferBool, configdecode.TransferNull:
	}
	return false
}

// havingWordEffect returns the row with unknownWordEffect when its value holds
// an off-list plain string, and effect for every other value.
func (r policyRow) havingWordEffect(
	known func(keyPath []string, word string, document *configdecode.TransferDocument) bool,
	effect rowEffect,
) policyRow {
	return r.havingEffect(func(
		keyPath []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
	) settingEffect {
		if hasUnknownWord(node, func(word string) bool { return known(keyPath, word, document) }) {
			return unknownWordEffect()
		}
		return effect(keyPath, node, document)
	})
}

// havingWordKnown returns the row with one effect for known words and
// unknownWordEffect for an off-list plain string.
func (r policyRow) havingWordKnown(
	known func(string, *configdecode.TransferDocument) bool, effect settingEffect,
) policyRow {
	return r.havingWordEffect(
		func(_ []string, word string, document *configdecode.TransferDocument) bool {
			return known(word, document)
		},
		func([]string, *configdecode.TransferValue, *configdecode.TransferDocument) settingEffect {
			return effect
		},
	)
}

// havingWordList returns the row with effect for words in values and
// unknownWordEffect for an off-list plain string.
func (r policyRow) havingWordList(values []string, effect settingEffect) policyRow {
	return r.havingWordKnown(
		func(word string, _ *configdecode.TransferDocument) bool { return slices.Contains(values, word) },
		effect,
	)
}

// havingWordValues returns the row with an effect per known word, with
// unknownWordEffect for an off-list string and otherwise for every other value.
func (r policyRow) havingWordValues(effects map[string]settingEffect, otherwise settingEffect) policyRow {
	return r.havingWordEffect(
		func(_ []string, word string, _ *configdecode.TransferDocument) bool {
			_, ok := effects[word]
			return ok
		},
		func(_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument) settingEffect {
			if node.Kind == configdecode.TransferString {
				if effect, ok := effects[node.Scalar]; ok {
					return effect
				}
			}
			return otherwise
		},
	)
}

// unreviewedEndpoint is the effect of an endpoint whose host nobody reviewed for
// its provider, or whose path nobody reviewed. The host is written in ASCII, so
// that no character hides another. A loopback host is stated as what it is: in
// the sandbox it reaches the VM, not the host.
func unreviewedEndpoint(host string, hostReviewed, pathReviewed bool) settingEffect {
	warning := "sends requests and any key to " + inASCII(host)
	if !hostReviewed {
		if loopbackEndpointHost(host) {
			warning += ", a local address that in the sandbox does not reach the host"
		} else {
			warning += ", a host nobody reviewed for this provider"
		}
	}
	if !pathReviewed {
		warning += ", at an unreviewed URL path"
	}
	effect := chosenEveryTime(warning)
	effect.quoted = host
	return effect
}

// loopbackEndpointHost reports whether the endpoint host is the DNS name
// localhost or a loopback IP, spelled with or without a port.
func loopbackEndpointHost(host string) bool {
	name := host
	if hostOnly, _, err := net.SplitHostPort(host); err == nil {
		name = hostOnly
	}
	name = strings.Trim(name, "[]")
	if strings.EqualFold(name, "localhost") {
		return true
	}
	address := net.ParseIP(name)
	return address != nil && address.IsLoopback()
}

// inASCII is text with every other character escaped.
func inASCII(text string) string {
	return strings.Trim(strconv.QuoteToASCII(text), `"`)
}

// endpointEffect judges the base URL of a provider by whether its host is the
// one reviewed for the provider and its path is one of reviewedPath's, each
// without a trailing slash. An empty value names no endpoint.
func endpointEffect(providerOf func(keyPath []string) string, reviewedPath func(path string) bool) rowEffect {
	return func(keyPath []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument) settingEffect {
		if node.Scalar == "" {
			return harmless
		}
		endpoint, err := url.Parse(node.Scalar)
		// A harness may still read a host where Go reads none, as a JavaScript
		// one does from "https:host".
		if err != nil || endpoint.Hostname() == "" {
			return chosenEveryTime("sends requests and any key to an endpoint whose host cannot be read")
		}
		// A provider without a default host has "", which no endpoint's host is.
		reviewedHost, _ := modelsdev.Pin().OwnHost(providerOf(keyPath))
		hostReviewed := strings.ToLower(endpoint.Hostname()) == reviewedHost
		pathReviewed := reviewedPath(strings.TrimSuffix(endpoint.EscapedPath(), "/"))
		if hostReviewed && pathReviewed {
			return harmless
		}
		return unreviewedEndpoint(endpoint.Host, hostReviewed, pathReviewed)
	}
}

// entryProvider is the provider id of a setting in a provider table.
func entryProvider(keyPath []string) string { return keyPath[1] }

// otherwise returns the effect naming what applies without the setting.
func (e settingEffect) otherwise(applies string) settingEffect {
	e.without = applies
	return e
}

// recommendation is what an import suggests for a setting with this effect, the
// same for every policy.
func (e settingEffect) recommendation() ImportAdvice {
	switch e.kind {
	case EffectHarmless, EffectRestricts:
		return AdviseTakeOver
	case EffectLoosens:
		if e.ownChoice {
			return AdviseTakeOver
		}
		return AdviseLeaveOut
	case EffectRunsProgram:
		return AdviseLeaveOut
	case EffectUndecided:
	}
	// gomutants:disable-next-line RETURN_ZERO reason="AdviseNothing is the zero ImportAdvice"
	return AdviseNothing
}

// rowEffect is the effect of the value a row matched at keyPath in document.
type rowEffect func(
	keyPath []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect

// having returns the row with one effect for every value.
func (r policyRow) having(effect settingEffect) policyRow {
	return r.havingEffect(func([]string, *configdecode.TransferValue, *configdecode.TransferDocument) settingEffect {
		return effect
	})
}

// havingByValue returns the row with an effect per scalar, and otherwise for
// every value the map does not name.
func (r policyRow) havingByValue(effects map[string]settingEffect, otherwise settingEffect) policyRow {
	return r.havingEffect(func(
		_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument,
	) settingEffect {
		if effect, ok := effects[node.Scalar]; ok {
			return effect
		}
		return otherwise
	})
}

// havingEffect returns the row with an effect that depends on the document.
func (r policyRow) havingEffect(effect rowEffect) policyRow {
	r.effect = effect
	return r
}

// effectOf is the effect of the first row that matches keyPath; a path no row
// matches, or whose row states none, is undecided.
func (t rowTable) effectOf(
	keyPath []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if effect := t.decidingRow(keyPath).effect; effect != nil {
		return effect(keyPath, node, document)
	}
	return undecided
}
