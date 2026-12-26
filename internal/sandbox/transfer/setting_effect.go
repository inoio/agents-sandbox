package transfer

// gomutants:disable-regexp ^\s*return\sundecided$ RETURN_ZERO reason="undecided is the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import "github.com/inoio/agents-sandbox/internal/configdecode"

// effectKind is what a setting changes for the user, compared with what applies in
// the sandbox without it.
type effectKind int

const (
	// effectUndecided marks a setting nobody classified.
	effectUndecided effectKind = iota
	// effectHarmless marks a setting that neither restricts nor loosens
	// anything and runs no program.
	effectHarmless
	// effectRestricts marks a setting that limits what the agent may do.
	effectRestricts
	// effectLoosens marks a setting that lets the agent do more, or ask less.
	effectLoosens
	// effectRunsProgram marks a setting that runs a program or loads code.
	effectRunsProgram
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
	kind effectKind
	// reason says in a few words what the setting does; empty when harmless.
	reason string
	// ownChoice marks a loosening an import still takes over, since the user
	// made it for exactly this purpose.
	ownChoice bool
}

var (
	undecided = settingEffect{kind: effectUndecided, reason: "", ownChoice: false}
	harmless  = settingEffect{kind: effectHarmless, reason: "", ownChoice: false}
)

func restricts(reason string) settingEffect {
	return settingEffect{kind: effectRestricts, reason: reason, ownChoice: false}
}

func loosens(reason string) settingEffect {
	return settingEffect{kind: effectLoosens, reason: reason, ownChoice: false}
}

// loosensByChoice is a loosening an import takes over.
func loosensByChoice(reason string) settingEffect {
	return settingEffect{kind: effectLoosens, reason: reason, ownChoice: true}
}

func runsProgram(reason string) settingEffect {
	return settingEffect{kind: effectRunsProgram, reason: reason, ownChoice: false}
}

// recommendation is what an import suggests for a setting with this effect, the
// same for every policy.
//
//deadcode:ignore reason="the import summary dialog (#1458) shows it; until then only tests call it"
func (e settingEffect) recommendation() ImportAdvice {
	switch e.kind {
	case effectHarmless, effectRestricts:
		return AdviseTakeOver
	case effectLoosens:
		if e.ownChoice {
			return AdviseTakeOver
		}
		return AdviseLeaveOut
	case effectRunsProgram:
		return AdviseLeaveOut
	case effectUndecided:
	}
	// gomutants:disable-next-line RETURN_ZERO reason="AdviseNothing is the zero ImportAdvice"
	return AdviseNothing
}

// rowEffect is the effect of the value a row matched in document.
type rowEffect func(node *configdecode.TransferValue, document *configdecode.TransferDocument) settingEffect

// having returns the row with one effect for every value.
func (r policyRow) having(effect settingEffect) policyRow {
	return r.havingEffect(func(*configdecode.TransferValue, *configdecode.TransferDocument) settingEffect {
		return effect
	})
}

// havingByValue returns the row with an effect per scalar, and otherwise for
// every value the map does not name.
func (r policyRow) havingByValue(effects map[string]settingEffect, otherwise settingEffect) policyRow {
	return r.havingEffect(func(node *configdecode.TransferValue, _ *configdecode.TransferDocument) settingEffect {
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
//
//deadcode:ignore reason="the import summary dialog (#1458) shows it; until then only tests call it"
func (t rowTable) effectOf(
	keyPath []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if effect := t.rowFor(keyPath).effect; effect != nil {
		return effect(node, document)
	}
	return undecided
}
