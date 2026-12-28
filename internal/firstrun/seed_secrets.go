package firstrun

import (
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// headerSecretsOfAdmitted returns the header tokens an install of admitted stores.
func headerSecretsOfAdmitted(admitted []admittedTransfer) []transfer.HeaderSecret {
	var secrets []transfer.HeaderSecret
	for _, file := range admitted {
		secrets = append(secrets, headerSecretsOf(file.transferredFile)...)
	}
	return secrets
}

// headerSecretsOf returns the header tokens a transfer of files stores.
func headerSecretsOf(files ...transferredFile) []transfer.HeaderSecret {
	var secrets []transfer.HeaderSecret
	for _, file := range files {
		for _, credential := range file.result.Credentials {
			if credential.Field != "" {
				secrets = append(secrets, transfer.HeaderSecret{Path: credential.Path, Host: credential.Hosts[0]})
			}
		}
	}
	return secrets
}

// SecretOffer asks the user to create secrets the host config references, by
// {env:NAME} or codex's env_key, and nothing declares: each is named with the host it would be sent
// to and the headers it is limited to. Values are never part of the offer.
type SecretOffer struct {
	Agent   string
	Secrets []transfer.MissingSecret
}

// offerMissingSecrets offers to create the secrets the members' references
// lack, under the patterns accepted so far. A variable the host does
// not set, and a name two references scope differently, are not offered: their
// references keep refusing.
func (run seedRun) offerMissingSecrets(
	policy transfer.TransferPolicy, members []seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations, opts SeedOptions,
) []transfer.MissingSecret {
	var missing []transfer.MissingSecret
	for _, member := range members {
		file := run.transferMember(policy, members, member, patterns, declared)
		missing = append(missing, file.result.Missing...)
	}
	offerable := run.installableWith(policy, members, run.offerableSecrets(missing, declared), opts)
	if len(offerable) == 0 {
		return nil
	}
	if !opts.CreateSecrets(SecretOffer{Agent: run.agentName, Secrets: offerable}) {
		return nil
	}
	return offerable
}

// installableWith dry-runs the install with offerable created. It returns the
// offered secrets the unit still references, none when the unit would be
// refused.
// A secret is offered only then, so a user never consents to one a later
// refusal makes useless, and a refusal rule added to the install is honoured
// here by construction.
func (run seedRun) installableWith(
	policy transfer.TransferPolicy, members []seedCandidate, offerable []transfer.MissingSecret, opts SeedOptions,
) []transfer.MissingSecret {
	// Each pass either settles or drops at least one secret, so the loop ends.
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="a pass over no secret returns none, as skipping it does"
	for len(offerable) > 0 {
		var decl declarations
		decl.created = offerable
		admitted, ok := run.dryRunInstall(policy, members, decl, opts)
		if !ok {
			return nil
		}
		referenced := slices.DeleteFunc(slices.Clone(offerable), func(secret transfer.MissingSecret) bool {
			return !slices.ContainsFunc(admitted, func(file admittedTransfer) bool {
				return slices.Contains(file.result.Dependencies, secret.EnvVar)
			})
		})
		if len(referenced) == len(offerable) {
			return offerable
		}
		// A left-out setting left a secret unreferenced: judge the unit on the rest.
		offerable = referenced
	}
	return nil
}

// offerableSecrets keeps one entry per secret name whose host variable is set
// and whose references agree on host and header.
func (run seedRun) offerableSecrets(
	missing []transfer.MissingSecret, declared envsecret.TransferDeclarations,
) []transfer.MissingSecret {
	var offerable []transfer.MissingSecret
	first := map[string]transfer.MissingSecret{}
	disagreeing := map[string]bool{}
	for _, secret := range missing {
		if earlier, seen := first[secret.EnvVar]; seen {
			if earlier.Host != secret.Host || !slices.Equal(earlier.HeaderFields, secret.HeaderFields) {
				disagreeing[secret.EnvVar] = true
			}
			continue
		}
		first[secret.EnvVar] = secret
		// The project's declaration wins at run time, so a per-slug secret would
		// be dead; a name declared header-bound refuses a differently scoped reference.
		_, headerBound := declared.HeaderBound[secret.EnvVar]
		_, projectOwned := declared.ProjectOwned[secret.EnvVar]
		_, groupOwned := declared.GroupOwned[secret.EnvVar]
		if headerBound || projectOwned || groupOwned || declared.AnyHost[secret.EnvVar] {
			continue
		}
		value := run.hostVariable(secret.EnvVar)
		if usableSecretValue(value) && run.bindable(secret, value) {
			offerable = append(offerable, secret)
		}
	}
	return slices.DeleteFunc(offerable, func(secret transfer.MissingSecret) bool { return disagreeing[secret.EnvVar] })
}

// bindable reports whether the secret binding would not conflict now: a name an
// older agent config already references without a declaration would be
// refused under the lock, after the user consented.
func (run seedRun) bindable(secret transfer.MissingSecret, value string) bool {
	_, err := run.bindings([]readback.Credential{createdCredential(secret, value)})
	return err == nil
}

// createdCredential is the secret a created offer stores for secret.
func createdCredential(secret transfer.MissingSecret, value string) readback.Credential {
	return readback.Credential{
		Kind:         readback.CredentialStatic,
		Source:       "",
		Provider:     "",
		EnvVar:       secret.EnvVar,
		HeaderFields: secret.HeaderFields,
		Hosts:        []string{secret.Host},
		Value:        value,
		Path:         secret.Path,
	}
}

// admitSecrets queues the created secrets and then refuses a unit whose hook
// scripts would carry one of its credentials into the sandbox: the settings may
// have named a new one since the offer.
func (run seedRun) admitSecrets(
	decl declarations, admitted []admittedTransfer, declared envsecret.TransferDeclarations,
) ([]string, string) {
	names, refusal := run.addCreatedSecrets(decl.created, admitted, declared)
	run.hookScripts.credentials = credentialValues(admitted)
	if run.hookScripts.anyHoldsCredential(decl.scripts) {
		refusal = "Did not copy the transfer unit: a script it copies holds a credential of your settings, " +
			"which would reach the sandbox with it; remove it from the script and run again."
	}
	return names, refusal
}

// addCreatedSecrets queues the offered secrets some admitted member still
// references, with their values read from the host environment now, on the
// first admitted member's writes so the install rolls them back with it. It
// returns their names, or a refusal when a variable is no longer usable or a
// binding conflicts.
func (run seedRun) addCreatedSecrets(
	created []transfer.MissingSecret, admitted []admittedTransfer, declared envsecret.TransferDeclarations,
) ([]string, string) {
	if len(admitted) == 0 {
		return nil, ""
	}
	var credentials []readback.Credential
	var claimedNames []string
	for _, secret := range created {
		referenced := slices.ContainsFunc(admitted, func(file admittedTransfer) bool {
			return slices.Contains(file.result.Dependencies, secret.EnvVar)
		})
		if !referenced {
			continue
		}
		if refusal := ownershipRefusal(declared, secret.EnvVar); refusal != "" {
			return nil, refusal
		}
		value := run.hostVariable(secret.EnvVar)
		if !usableSecretValue(value) {
			return nil, "Did not copy the transfer unit: the host variable " + secret.EnvVar +
				" is no longer set to a usable value, so its secret was not created; set it and run again."
		}
		credential := createdCredential(secret, value)
		pending, claimed := pendingBinding(admitted, secret.EnvVar)
		if claimed && !envsecret.SpecsCompatible(seedSecretSpec(pending), seedSecretSpec(credential)) {
			return nil, "Did not copy the transfer unit: " + secret.EnvVar +
				" is also claimed by a credential in the config with a different value or host scope; remove" +
				" one of the two."
		}
		if residue := admittedResidue(run.agentName, admitted, value); residue != "" {
			return nil, residue
		}
		if !claimed {
			credentials = append(credentials, credential)
		}
		if claimed {
			claimedNames = append(claimedNames, secret.EnvVar)
		}
	}
	bindings, err := run.bindings(credentials)
	if err != nil {
		return nil, "Did not copy the transfer unit: " + err.Error() + "."
	}
	admitted[0].newBindings = append(admitted[0].newBindings, bindings...)
	// A secret the install writes, or a pending binding of the unit it shares,
	// counts as created; one a user scope already declares compatibly is reused.
	for _, binding := range bindings {
		claimedNames = append(claimedNames, binding.EnvVar)
	}
	return claimedNames, ""
}

// ownershipRefusal refuses a created secret whose name the project or a
// project group declares: either scope overrides the per-slug secret the seed
// would write, so the created binding would be dead or load a different value.
func ownershipRefusal(declared envsecret.TransferDeclarations, name string) string {
	switch {
	case declared.ProjectOwned[name]:
		return "Did not copy the transfer unit: " + name +
			" is declared in the project's env.secret.yaml, which overrides a created secret; declare it for" +
			" this host there or remove it from the project file."
	case declared.GroupOwned[name]:
		return "Did not copy the transfer unit: " + name +
			" is declared by a project group, which overrides a created secret; declare it for" +
			" this host there or remove it from the group file."
	default:
		return ""
	}
}

// admittedResidue refuses a created secret whose value an admitted member's
// installed document still holds, the way walked credentials are checked.
func admittedResidue(agentName string, admitted []admittedTransfer, value string) string {
	for _, file := range admitted {
		if transfer.DocumentContains(file.result.Installed, value) {
			return transfer.Render(file.hostPath, agentName, transfer.TransferSeed,
				[]transfer.TransferRefusal{transfer.FileRefusal(transfer.ReasonExcludedPath)})
		}
	}
	return ""
}

// pendingBinding returns the secret an admitted member already queues under
// envVar, so a created secret never writes the same name twice.
func pendingBinding(admitted []admittedTransfer, envVar string) (readback.Credential, bool) {
	for _, file := range admitted {
		for _, binding := range file.newBindings {
			if binding.EnvVar == envVar {
				return binding, true
			}
		}
	}
	return readback.Credential{}, false
}

// minimumSecretLength is the shortest host value worth storing as a secret: a
// shorter one ("1", "true") is no credential, and the install's residue check,
// which looks for the value inside the installed config, would refuse the file.
const minimumSecretLength = 8

// maximumSecretLength bounds a stored value: a credential is a few hundred bytes.
const maximumSecretLength = 8192

// usableSecretValue reports whether a host variable's value can be stored as a
// secret: valid UTF-8 of at least minimumSecretLength bytes on one line, without
// surrounding whitespace, control, format, or line-separator characters, which a
// header or key would carry into every request or a YAML writer would rewrite.
func usableSecretValue(value string) bool {
	return len(value) >= minimumSecretLength && len(value) <= maximumSecretLength && utf8.ValidString(value) &&
		strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, func(character rune) bool {
			return unicode.IsControl(character) || unicode.In(character, unicode.Cf, unicode.Zl, unicode.Zp)
		})
}

// withCreatedSecrets adds the secrets the seed creates to what the walk sees as
// declared, scoped as the offer named them.
func withCreatedSecrets(
	declared envsecret.TransferDeclarations,
	created []transfer.MissingSecret,
) envsecret.TransferDeclarations {
	declared.Hosts = maps.Clone(declared.Hosts)
	declared.HeaderBound = maps.Clone(declared.HeaderBound)
	for _, secret := range created {
		if len(secret.HeaderFields) > 0 {
			declared.HeaderBound[secret.EnvVar] = envsecret.HeaderScope{
				Hosts: []string{secret.Host}, Fields: secret.HeaderFields,
			}
			continue
		}
		declared.Hosts[secret.EnvVar] = []string{secret.Host}
	}
	return declared
}

// unofferedHeaderSecretRefusal refuses the unit when a header token under a
// pattern accepted in this run is not one the offer named: the host config
// changed while the dialog was open, and the token would be stored for a host
// or header the user did not see.
func unofferedHeaderSecretRefusal(walked []transferredFile, decl declarations) string {
	accepted := keypattern.NewSet(decl.patterns)
	for _, file := range walked {
		for _, secret := range headerSecretsOf(file) {
			offered := slices.ContainsFunc(decl.headerSecrets, func(named transfer.HeaderSecret) bool {
				return named.Host == secret.Host && slices.Equal(named.Path, secret.Path)
			})
			if accepted.Match(secret.Path, false) && !offered {
				return "Did not copy `" + file.hostPath + "`: a header token would be stored for a host or header " +
					"the import dialog did not name, because the config changed while it was open. Run it again."
			}
		}
	}
	return ""
}
