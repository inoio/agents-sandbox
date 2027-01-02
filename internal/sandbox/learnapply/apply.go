package learnapply

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/resourceproposal"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// applyFindingKey is the Select key that accepts one finding's writes.
const applyFindingKey = "a"

// skipFindingKey is the Select key that declines one finding. It is the prompt's
// default, so an unanswered prompt declines.
const skipFindingKey = "s"

// nonInteractiveNotice is the single line a non-interactive run prints. It names
// the commands that produce proposals, and the run writes nothing (invariant 6).
const nonInteractiveNotice = "Learn-mode proposals need an interactive terminal; run `agents-sandbox run --learn` or `agents-sandbox config harden` to review them."

// acquireApplyLock takes the per-slug mutation lock. It is a seam so a test can
// drive the lock without a filesystem.
var acquireApplyLock = state.AcquireSlugLock

// ApplyUI is the role set the applier needs to decide and ask whether to apply
// a finding: terminal interactivity, per-finding selection, the host
// confirmation question with its stale-input discard, and the non-interactive
// notice.
type ApplyUI interface {
	IsInteractive() bool
	Select(prompt string, choices []termio.Choice, defaultKey string) (string, error)
	Confirm(prompt string, defaultYes bool) (bool, error)
	DiscardTypeAhead()
	Input(prompt, defaultValue string) (string, error)
	Acknowledge(message string) error
}

// ApplyOptions carries the dependencies the applier writes through. Paths, Slug,
// UI and Mode are required; SecretValue is required only when a finding proposes
// a static secret; SetByFlag may be nil (a config-only run).
type ApplyOptions struct {
	Paths        configpaths.ConfigPaths
	Slug         string // repo slug (per-slug default + decline key)
	CheckoutSlug string // for a project-scope write's approval
	// Agent is the agent whose config-dir name a managed-config write targets.
	Agent string
	UI    ApplyUI
	// Logger says why a finding waits for the slug lock another launcher
	// holds; nil says nothing.
	Logger termio.Logger
	Mode   options.Mode
	// SetByFlag reports whether a flag set a launcher config key.
	SetByFlag func(key string) bool
	// SecretValue resolves a finding's static secret value in memory (from the
	// read-back); it is never persisted and never logged. nil for config-only.
	SecretValue func(w analyser.SecretWrite) (string, bool)
	// SecretPlaceholder re-resolves the placeholder a rewritten declaration
	// keeps, from the same source the value came from, when the finding is
	// planned. Its result replaces the placeholder the finding carried, so a
	// placeholder changed since the finding was derived is not written stale;
	// false means the source declares none, so the env-var default applies.
	// nil keeps the carried placeholder (a session proposal).
	SecretPlaceholder func(w analyser.SecretWrite) (string, bool)
	// AcceptAll applies every finding without asking. It is set only by an
	// explicit top-level "Save all", never by --yes.
	AcceptAll bool
	// SelectManagedConfig chooses parts of a strict agent-config write-back.
	// The selection dialog itself is the user's acceptance of those parts.
	SelectManagedConfig func(analyser.Finding) (analyser.Finding, bool, error)
	// RememberDeclinesOnlyIfAccepted records the declines only when a finding
	// was applied, so a review that is kept to be repeated asks them again.
	RememberDeclinesOnlyIfAccepted bool
	// HoldComparison, when set, holds the comparison a finding's managed-config
	// writes were derived from while they are planned and written, and returns
	// its release: it fails with ErrComparisonChanged once that comparison no
	// longer holds, so a write derived from it is not saved. nil holds none.
	HoldComparison func() (func(), error)
}

// ErrComparisonChanged reports that the comparison a managed-config write was
// derived from changed since the findings were derived.
var ErrComparisonChanged = errors.New("the agent config the launcher provisions changed since the session's " +
	"config was compared")

// Apply walks findings, applying each finding's writes together after one
// explicit acceptance. It writes nothing under a preview mode, prints one line
// and writes nothing when the terminal is non-interactive, skips a finding the
// decline memory holds for its evidence hash, and skips a per-slug write whose
// key the project layer owns (a shadowed no-op). A move applies its writes or
// none: if the project removal fails, the per-slug addition does not run.
func Apply(findings []analyser.Finding, opts ApplyOptions) []ApplyResult {
	if opts.Mode.Previews() {
		return allSkipped(findings, opts, previewNote)
	}
	if opts.UI == nil || !opts.UI.IsInteractive() {
		if opts.UI != nil {
			// Acknowledge prints a one-time notice unconditionally and, on a
			// non-interactive terminal, returns without waiting.
			_ = opts.UI.Acknowledge(nonInteractiveNotice)
		}
		return allSkipped(findings, opts, nonInteractiveNote)
	}
	batch := newApplyBatch(findings)
	results := make([]ApplyResult, 0, len(findings))
	for _, finding := range findings {
		results = append(results, applyFinding(finding, opts, batch))
	}
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="recording is idempotent, so without the first term an immediate record is only repeated"
	if opts.RememberDeclinesOnlyIfAccepted && accepted(results) {
		rememberDeclines(results, opts.Slug)
	}
	if opts.AcceptAll {
		warnOfSavedSecrets(results, opts)
	}
	return results
}

// applyBatch carries the transfer-wide facts every finding's plan is judged
// against. The secrets it proposes are the candidate's own bindings, so a
// dependent config is refused when an existing declaration is incompatible with
// the binding the transfer proposed, not merely when the name is undeclared.
type applyBatch struct {
	proposedSecrets map[string]analyser.SecretWrite
	// plannedHere names the secrets the finding being planned writes itself.
	//exhaustruct:optional
	plannedHere map[string]bool
}

// newApplyBatch indexes the bindings the findings propose, by env-var name. A
// removal proposes no binding, and the first proposal of a name wins, so the
// batch is order-independent for a well-formed candidate.
func newApplyBatch(findings []analyser.Finding) applyBatch {
	proposed := make(map[string]analyser.SecretWrite)
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if write.Secret() == nil || write.Secret().Remove {
				continue
			}
			if _, exists := proposed[write.Secret().EnvVar]; !exists {
				proposed[write.Secret().EnvVar] = *write.Secret()
			}
		}
	}
	return applyBatch{proposedSecrets: proposed}
}

// planning returns the batch as finding's managed-config write is planned
// against it: a secret finding writes itself is planned exactly before the
// config that needs it, so the config depends on no other declaration of it.
func (batch applyBatch) planning(finding analyser.Finding) applyBatch {
	batch.plannedHere = map[string]bool{}
	for _, write := range finding.Writes {
		if addsSecret(write) {
			batch.plannedHere[write.Secret().EnvVar] = true
		}
	}
	return batch
}

// allSkipped reports every finding as skipped with note, without asking or
// writing. A finding with an untrusted secret host gets the reason it could not
// be stored instead, and the warning to declare the secret by hand.
func allSkipped(findings []analyser.Finding, opts ApplyOptions, note string) []ApplyResult {
	results := make([]ApplyResult, 0, len(findings))
	for _, finding := range findings {
		findingNote := note
		for _, secret := range untrustedSecretHosts(finding) {
			warnUntrustedSecretHost(opts, secret)
			findingNote = untrustedSecretHostNote
		}
		results = append(results, newApplyResult(finding, OutcomeSkipped, findingNote))
	}
	return results
}

// newApplyResult builds a result with every field set, so a partial literal
// never reaches the linter's exhaustiveness check.
func newApplyResult(finding analyser.Finding, outcome Outcome, note string) ApplyResult {
	return ApplyResult{
		Finding:   finding,
		Outcome:   outcome,
		WroteDirs: nil,
		Note:      note,
		Err:       "",
	}
}

// The notes of a finding skipped for the run as a whole rather than for a
// reason of its own.
const (
	declinedNote       = "declined for this evidence"
	previewNote        = "preview: the run makes no changes"
	nonInteractiveNote = "no interactive terminal"
	// untrustedSecretHostNote explains a finding whose secret is bound to a host
	// none of strict transfer's trust rules admits and was not confirmed: the
	// question was answered No or ended, or could not be asked.
	untrustedSecretHostNote = "the secret's host was not confirmed"
)

// SkipStatedElsewhere reports whether a skip note states a reason the user
// already knows from elsewhere: one the caller reports once for the whole run
// (a preview, no terminal), or the user's own earlier decline.
func SkipStatedElsewhere(note string) bool {
	return note == declinedNote || note == previewNote || note == nonInteractiveNote
}

// applyFinding decides and performs one finding's writes. It consults the
// decline memory, takes the slug lock a per-slug finding writes under, plans
// and validates every write under it before touching the filesystem, asks
// once, and applies the writes in order. The lock is held across the prompt,
// so the plan the user accepts is the one written: a cooperating launcher of
// the same remote waits for the answer instead of changing what the plan read.
func applyFinding(finding analyser.Finding, opts ApplyOptions, batch applyBatch) ApplyResult {
	result := newApplyResult(finding, "", "")

	if finding.EvidenceHash != "" {
		declined, err := learnDeclined(opts.Slug, finding.EvidenceHash)
		if err != nil {
			result.Outcome = OutcomeFailed
			result.Err = err.Error()
			return result
		}
		if declined {
			result.Outcome = OutcomeSkipped
			result.Note = declinedNote
			return result
		}
	}

	release, lockErr := lockApplyDestination(finding, opts)
	if lockErr != nil {
		result.Outcome = OutcomeFailed
		result.Err = lockErr.Error()
		return result
	}
	defer release()
	finding, selectedByDialog := selectManagedConfigForApply(finding, opts, &result)
	if result.Outcome != "" {
		return result
	}
	result.Finding = finding
	plans, refusal, err := planWrites(finding, opts, batch)
	if stopped, ok := stopPlanning(result, refusal, err); ok {
		return stopped
	}
	if len(plans) == 0 {
		// A report-only finding proposes no machine change (C2 with no host,
		// C3 with nothing to keep, C4 dropping the last wildcard): it is
		// reported, not prompted, and nothing is written or declined.
		result.Outcome = OutcomeNotApplicable
		result.Note = nothingToApplyNote(finding, opts)
		return result
	}

	confirmed, err := confirmUntrustedSecretHosts(finding, opts)
	if err != nil {
		result.Outcome = OutcomeFailed
		result.Err = err.Error()
		return result
	}
	if !confirmed {
		result.Outcome = OutcomeSkipped
		result.Note = untrustedSecretHostNote
		return result
	}
	if !selectedByDialog {
		if !reviewedFinding(&finding, &plans, opts, batch, &result) {
			return result
		}
	}
	return writeAcceptedFinding(finding, plans, opts, batch, result)
}

// reviewedFinding asks about one finding and remembers a decline. Hosts left
// out of an egress lock are carved from the finding and its writes planned
// again. It reports false when the finding was declined or failed, as result
// says; finding and plans are updated only for an accepted answer, so nothing
// unplannable reaches the writes.
func reviewedFinding(
	finding *analyser.Finding, plans *[]plannedWrite, opts ApplyOptions, batch applyBatch, result *ApplyResult,
) bool {
	shown := withSavedSecretWarning(findingAsPlanned(*finding, *plans), *plans, opts)
	accepted, excluded, err := askApplyOrAcceptAll(opts, shown, *plans)
	if err != nil {
		result.Outcome = OutcomeFailed
		result.Err = err.Error()
		return false
	}
	if !accepted {
		result.Outcome = OutcomeDeclined
		if !opts.RememberDeclinesOnlyIfAccepted {
			rememberDecline(result, opts.Slug)
		}
		return false
	}
	if len(excluded) == 0 {
		return true
	}
	if refused, err := carveReviewedPlans(finding, plans, excluded, opts, batch); refused != nil || err != nil {
		stopped, _ := stopPlanning(*result, refused, err)
		*result = stopped
		return false
	}
	return true
}

func selectManagedConfigForApply(
	finding analyser.Finding, opts ApplyOptions, result *ApplyResult,
) (analyser.Finding, bool) {
	if !needsManagedConfigSelection(finding, opts) {
		return finding, false
	}
	finding = withManagedConfigSelectionWarning(finding, opts)
	selected, accepted, err := opts.SelectManagedConfig(finding)
	if err != nil {
		result.Outcome = OutcomeFailed
		result.Err = err.Error()
		return finding, false
	}
	if !accepted {
		result.Outcome = OutcomeDeclined
		if !opts.RememberDeclinesOnlyIfAccepted {
			rememberDecline(result, opts.Slug)
		}
		return finding, false
	}
	return selected, true
}

func needsManagedConfigSelection(finding analyser.Finding, opts ApplyOptions) bool {
	if !hasManagedConfigSelection(finding, opts) {
		return false
	}
	managed := managedConfigWrite(finding)
	if !opts.AcceptAll {
		return true
	}
	return slices.ContainsFunc(managed.SelectionSettings, func(setting transfer.ImportSetting) bool {
		return setting.Asked || setting.Large
	})
}

func hasManagedConfigSelection(finding analyser.Finding, opts ApplyOptions) bool {
	if opts.SelectManagedConfig == nil {
		return false
	}
	managed := managedConfigWrite(finding)
	return managed != nil && len(managed.SelectionSettings) > 0
}

func managedConfigWrite(finding analyser.Finding) *analyser.ManagedConfigWrite {
	for _, write := range finding.Writes {
		if managed := write.ManagedConfig(); managed != nil {
			return managed
		}
	}
	return nil
}

// untrustedSecretHosts returns each non-removal secret write of finding that
// names a host none of strict transfer's trust rules admits.
func untrustedSecretHosts(finding analyser.Finding) []*analyser.SecretWrite {
	var secrets []*analyser.SecretWrite
	for _, write := range finding.Writes {
		secret := write.Secret()
		if secret == nil || secret.Remove || len(secret.UntrustedHosts) == 0 {
			continue
		}
		secrets = append(secrets, secret)
	}
	return secrets
}

// confirmUntrustedSecretHosts asks once per secret of finding that names an
// untrusted host, before the finding is written. AcceptAll does not answer
// this question. No or end of input skips the finding without recording a
// decline and logs the instruction to declare the secret by hand; a read error
// fails it.
func confirmUntrustedSecretHosts(finding analyser.Finding, opts ApplyOptions) (bool, error) {
	for _, secret := range untrustedSecretHosts(finding) {
		opts.UI.DiscardTypeAhead()
		confirmed, err := opts.UI.Confirm(secretHostQuestion(secret), false)
		if errors.Is(err, io.EOF) {
			confirmed, err = false, nil
		}
		if err != nil {
			// gomutants:disable-next-line RETURN_TRUE,ERRORF_WRAP reason="the caller checks the error first, and ApplyResult.Err keeps only the rendered text, where %w and %v are the same"
			return false, fmt.Errorf("ask whether to store the secret %q for its host: %w", secret.EnvVar, err)
		}
		if !confirmed {
			warnUntrustedSecretHost(opts, secret)
			return false, nil
		}
	}
	return true, nil
}

// secretHostQuestion asks whether to store secret bound to its untrusted
// hosts, naming the variable and each host but never the value.
func secretHostQuestion(secret *analyser.SecretWrite) string {
	hosts := displayedHosts(secret.UntrustedHosts)
	return fmt.Sprintf(
		"Store the secret %s for %s? That host is neither the catalogue host of its provider nor an endpoint "+
			"the session was started with.",
		strconv.QuoteToASCII(secret.EnvVar), hosts,
	)
}

// warnUntrustedSecretHost tells the user how to declare a secret whose
// untrusted host question was declined, naming the variable and hosts but never
// the value.
func warnUntrustedSecretHost(opts ApplyOptions, secret *analyser.SecretWrite) {
	logger := opts.Logger
	if logger == nil {
		if loggingUI, ok := opts.UI.(termio.Logger); ok {
			logger = loggingUI
		}
	}
	if logger == nil {
		return
	}
	logger.Warn(secretHostRefusal(secret))
}

// secretHostRefusal is the instruction after refusing a secret for a host none
// of strict transfer's trust rules admits.
func secretHostRefusal(secret *analyser.SecretWrite) string {
	return fmt.Sprintf(
		"Did not store the secret %s or any config that uses it: %s is neither the catalogue host of its "+
			"provider nor an endpoint the session was started with. To keep it on the host, declare it for "+
			"that host in env.secret.yaml yourself.",
		strconv.QuoteToASCII(secret.EnvVar), quotedHostSlice(secret.UntrustedHosts),
	)
}

// displayedHosts renders hosts for the terminal, quoting each so control and
// non-ASCII characters are escaped.
func displayedHosts(hosts []string) string {
	displayed := make([]string, 0, len(hosts))
	for _, host := range hosts {
		displayed = append(displayed, strconv.QuoteToASCII(host))
	}
	return strings.Join(displayed, ", ")
}

// quotedHostSlice renders hosts as the bracketed list the refusal message has
// always shown.
func quotedHostSlice(hosts []string) string {
	displayed := make([]string, 0, len(hosts))
	for _, host := range hosts {
		displayed = append(displayed, strconv.QuoteToASCII(host))
	}
	return "[" + strings.Join(displayed, " ") + "]"
}

// nothingToApplyNote explains a finding that plans no write. A secret write
// plans nothing only when its declaration is reused; a step the finding leaves
// to the user still has to reach them, rendered with the binding a reuse actually
// confirms rather than the one the scan proposed.
func nothingToApplyNote(finding analyser.Finding, opts ApplyOptions) string {
	if !slices.ContainsFunc(finding.Writes, func(write analyser.Write) bool { return write.Secret() != nil }) {
		return "nothing to apply; this finding is reported only"
	}
	parts := []string{"nothing to apply; your secret declaration already matches"}
	for _, write := range finding.Writes {
		if !write.RendersTextOnly() || write.Text == "" {
			continue
		}
		parts = append(parts, confirmedReferenceText(finding, write, opts))
	}
	return strings.Join(parts, ". ")
}

// confirmedReferenceText renders a reference step with the placeholder the scope's
// file declares for its name now; a step that names no reference keeps its text,
// and so does one whose name the file no longer declares.
func confirmedReferenceText(finding analyser.Finding, write analyser.Write, opts ApplyOptions) string {
	if write.Reference() == nil {
		return write.Text
	}
	placeholder, declared := confirmedSecretPlaceholders(finding, opts)[write.Scope][write.Reference().EnvVar]
	if !declared {
		return write.Text
	}
	return write.Reference().Text(*placeholder)
}

// confirmedSecretPlaceholders returns, per scope, the placeholder the scope's
// secret file declares for each name a secret write names now, which may differ
// from the one the scan proposed before an edit. A name the file no longer
// declares is absent, so its step keeps the scan's text. The read is a probe:
// the reuse was already decided, so its diagnostics are not repeated.
func confirmedSecretPlaceholders(finding analyser.Finding, opts ApplyOptions) map[analyser.Scope]map[string]*string {
	confirmed := make(map[analyser.Scope]map[string]*string)
	for _, write := range finding.Writes {
		if write.Secret() == nil || write.Scope == analyser.ScopeProject {
			continue
		}
		specs := envsecret.ParseSecretSpecYAML(
			filepath.Join(opts.Paths.UserSlugConfigDir(opts.Slug), configpaths.EnvSecretFileName+".yaml"),
			termio.DiscardLogger(),
		)
		spec, declared := specs[write.Secret().EnvVar]
		if !declared {
			continue
		}
		if confirmed[write.Scope] == nil {
			confirmed[write.Scope] = make(map[string]*string)
		}
		confirmed[write.Scope][write.Secret().EnvVar] = &spec.Placeholder
	}
	return confirmed
}

// writeAcceptedFinding performs an accepted finding's plans, which were made
// under the slug lock the caller still holds. A finding with a managed-config
// write first holds the comparison it was derived from, which a provisioning
// may have changed while the prompt was open.
func writeAcceptedFinding(
	finding analyser.Finding, plans []plannedWrite, opts ApplyOptions, batch applyBatch, result ApplyResult,
) ApplyResult {
	releaseComparison, comparisonChanged, err := holdComparison(finding, opts)
	if stopped, ok := stopPlanning(result, comparisonChanged, err); ok {
		return stopped
	}
	defer releaseComparison()

	// The per-slug lock keeps other launchers out, not a checkout update or an
	// edit of a file outside the slug: with the comparison held, the accepted
	// finding is planned again before its first write, and only the plan the
	// user accepted is written.
	current, refused, err := planWrites(finding, opts, batch)
	if stopped, ok := stopPlanning(result, refused, err); ok {
		return stopped
	}
	if refusal := planChangedRefusal(plans, current); refusal != nil {
		stopped, _ := stopPlanning(result, refusal, nil)
		return stopped
	}

	for index, plan := range plans {
		dir, err := executeWrite(plan, opts)
		if err != nil {
			// planWrites refuses a target it cannot edit before any write runs,
			// so an execution-time failure is an unexpected one: it fails the
			// finding rather than reading as a skip.
			result.Outcome = OutcomeFailed
			result.Err = err.Error()
			result.Note = strings.TrimSpace(result.Note + " " + savedSecretsNote(plans[:index]))
			return result
		}
		result.WroteDirs = append(result.WroteDirs, dir)
		if plan.note != "" {
			result.Note = plan.note
		}
	}
	result.Outcome = OutcomeApplied
	return result
}

// savedSecretsNote says which secrets written before a failed write stay on
// the host; they are not rolled back, and a retry reuses them.
func savedSecretsNote(written []plannedWrite) string {
	var names []string
	for _, plan := range written {
		if addsSecret(plan.write) {
			names = append(names, plan.write.Secret().EnvVar)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "Secret " + strings.Join(names, ", ") + " stays saved on the host; a retry reuses it."
}

// carveReviewedPlans takes the excluded hosts out of the finding and plans it
// again. It writes only over the state the reviewed plans were resolved from, so
// a change made while the dialog was open refuses like an Apply does.
func carveReviewedPlans(
	finding *analyser.Finding, plans *[]plannedWrite, excluded []string, opts ApplyOptions, batch applyBatch,
) (*refusal, error) {
	current, refused, err := planWrites(*finding, opts, batch)
	if refused != nil || err != nil {
		return refused, err
	}
	if refused = planChangedRefusal(*plans, current); refused != nil {
		return refused, nil
	}
	// The carve takes hosts only out of an additive write's entry list, which no
	// refusal or read error turns on: the replan over the carved finding succeeds
	// whenever the one above did, on the state they share.
	*finding = withEgressExceptions(*finding, excluded)
	*plans, _, _ = planWrites(*finding, opts, batch)
	return nil, nil //nolint:nilnil // the carved replan cannot fail where the one above passed
}

// planChangedNote reports an accepted finding whose plan changed while the
// proposal was open.
const planChangedNote = "what this finding would write changed while the proposal was open; it is not written. " +
	"Start a new learning session, or run config harden again, to review the current proposal."

// planChangedRefusal reports the planChangedNote refusal when the plans
// re-planned from a finding differ from the ones its review showed; nil keeps
// the reviewed plans.
func planChangedRefusal(reviewed, current []plannedWrite) *refusal {
	if reflect.DeepEqual(current, reviewed) {
		return nil
	}
	return &refusal{note: planChangedNote, err: ""}
}

// holdComparison holds opts.HoldComparison for a finding with a managed-config
// write. A changed comparison refuses the finding; a comparison that cannot be
// held fails it, which a retry of a replayed session can complete.
func holdComparison(finding analyser.Finding, opts ApplyOptions) (func(), *refusal, error) {
	if opts.HoldComparison == nil || !writesManagedConfig(finding) {
		return func() {}, nil, nil
	}
	release, err := opts.HoldComparison()
	switch {
	case errors.Is(err, ErrComparisonChanged):
		return nil, &refusal{
			note: fmt.Sprintf("%v; it is not written. Start a new learning session to save the change.", err),
			err:  "",
		}, nil
	case err != nil:
		return nil, nil, err
	}
	return release, nil, nil
}

func writesManagedConfig(finding analyser.Finding) bool {
	for _, write := range finding.Writes {
		if write.ManagedConfig() != nil {
			return true
		}
	}
	return false
}

// rememberDeclines records every declined finding of results.
func rememberDeclines(results []ApplyResult, slug string) {
	for index := range results {
		if results[index].Outcome == OutcomeDeclined {
			rememberDecline(&results[index], slug)
		}
	}
}

// rememberDecline records result's declined finding, and notes a failure on it.
func rememberDecline(result *ApplyResult, slug string) {
	if err := recordDecline(slug, result.Finding.EvidenceHash); err != nil {
		result.Err = err.Error()
	}
}

// recordDecline remembers a declined finding. An empty evidence hash has no
// decline record, so it is not one to write.
func recordDecline(slug, evidenceHash string) error {
	if evidenceHash == "" {
		return nil
	}
	return recordLearnDecline(slug, evidenceHash)
}

// lockApplyDestination takes the per-slug lock that serializes cooperative
// launchers' learn writes to one slug, and reports the release. It is keyed on
// the repo slug in the never-deleted state lock directory (shared by every
// checkout and agent of the remote), not on a config scope, so two clones of the
// same remote take the same lock. A finding whose writes are all project-scope
// or only render text takes no per-slug lock; any other write (a home file
// included) writes under the per-slug scope and takes it. The project trust
// approvals gate project writes, and holding the two kinds in an unbounded order would risk a
// deadlock. A launcher that finds the lock held says it is waiting.
func lockApplyDestination(finding analyser.Finding, opts ApplyOptions) (func(), error) {
	perSlug := slices.ContainsFunc(finding.Writes, func(write analyser.Write) bool {
		return write.Scope != analyser.ScopeProject && !write.RendersTextOnly()
	})
	if opts.Slug == "" || !perSlug {
		return func() {}, nil
	}
	return acquireApplyLock(opts.Slug, secretbinding.LockName, func() {
		if opts.Logger != nil {
			opts.Logger.Info(secretbinding.LockWaitNotice(opts.Slug))
		}
	})
}

// plannedWrite is one write resolved to its target directory, with a static
// secret's value resolved in memory.
type plannedWrite struct {
	write       analyser.Write
	dir         string
	secretValue string
	// note reports what the plan left out of the proposal, for the result.
	note string
}

// refusal is a write the applier will not make: a shadowed key, a secret with no
// derivable host, or a config file it cannot edit. The finding is reported
// Skipped; err, when set, is the underlying condition's message.
type refusal struct {
	note string
	err  string
}

// stopPlanning turns a planning refusal into a skipped result and a planning
// error (a config could not be read) into a failed one, which a retry of
// a replayed session can complete; ok is false when planning went through.
func stopPlanning(result ApplyResult, refusal *refusal, err error) (ApplyResult, bool) {
	switch {
	case err != nil:
		result.Outcome = OutcomeFailed
		result.Note = err.Error()
		result.Err = err.Error()
	case refusal != nil:
		result.Outcome = OutcomeSkipped
		result.Note = refusal.note
		result.Err = refusal.err
	default:
		return ApplyResult{}, false
	}
	return result, true
}

// planWrites resolves and validates every one of a finding's writes without
// writing anything, so a finding that cannot be written whole is refused before
// its first write runs. It returns the plans, or the first refusal.
func planWrites(finding analyser.Finding, opts ApplyOptions, batch applyBatch) ([]plannedWrite, *refusal, error) {
	plans := make([]plannedWrite, 0, len(finding.Writes))
	if finding.Kind != analyser.KindConfig {
		if refusal := refuseProjectDefinedSecrets(finding, opts); refusal != nil {
			return nil, refusal, nil
		}
	}
	for _, write := range finding.Writes {
		planned, writeRefusal, err := planWrite(finding, write, opts, batch)
		if writeRefusal != nil || err != nil {
			return nil, writeRefusal, err
		}
		plans = append(plans, planned...)
	}
	return plans, nil, nil
}

// planWrite resolves one write's target directory and plans it there,
// dispatching once on its action: a secret (which may plan several writes), a
// file mode, a managed config, a home file, or a launcher-config key. A
// reference step, or a write with no action, makes no machine change and plans
// nothing: it exists so the prompt renders its Text.
func planWrite(
	finding analyser.Finding,
	write analyser.Write,
	opts ApplyOptions,
	batch applyBatch,
) ([]plannedWrite, *refusal, error) {
	switch action := write.Action.(type) {
	case *analyser.SecretWrite:
		dir, refusal := scopeTarget(write.Scope, opts)
		if refusal != nil {
			return nil, refusal, nil
		}
		secretPlans, refusal := planLearnedSecret(finding, write, dir, opts)
		return secretPlans, refusal, nil
	case *analyser.FileModeWrite:
		dir, refusal := scopeTarget(write.Scope, opts)
		if refusal == nil {
			refusal = planFileMode(dir)
		}
		return singlePlan(write, dir, refusal, nil)
	case *analyser.ManagedConfigWrite:
		dir, refusal, err := planManagedConfigWrite(write.Scope, action, opts, batch.planning(finding))
		return singlePlan(write, dir, refusal, err)
	case *analyser.HomeFileWrite:
		dir, refusal := homeFileTarget(write.Scope, action, opts)
		if refusal == nil {
			refusal = planHomeFile(action, dir, opts)
		}
		return singlePlan(write, dir, refusal, nil)
	case *analyser.ConfigKeyWrite:
		return planConfigKeyWrite(write, action, opts)
	case *analyser.Reference:
		return nil, nil, nil
	default:
		// A write with no action renders only its Text, like a reference step.
		return nil, nil, nil
	}
}

// singlePlan returns the one plan of write into dir, or the refusal or error
// that stops it.
func singlePlan(write analyser.Write, dir string, refused *refusal, err error) ([]plannedWrite, *refusal, error) {
	if refused != nil || err != nil {
		return nil, refused, err
	}
	return []plannedWrite{{write: write, dir: dir, secretValue: "", note: ""}}, nil, nil
}

// planManagedConfigWrite resolves a managed-config write's directory and
// refuses a destination that changed since the session or a missing secret it
// depends on.
func planManagedConfigWrite(
	scope analyser.Scope, managed *analyser.ManagedConfigWrite, opts ApplyOptions, batch applyBatch,
) (string, *refusal, error) {
	dir, refused := managedConfigTarget(scope, managed, opts)
	if refused != nil {
		return "", refused, nil
	}
	if refusal, err := planManagedDestination(managed, dir); refusal != nil || err != nil {
		return "", refusal, err
	}
	if refusal := planManagedLayers(managed, opts); refusal != nil {
		return "", refusal, nil
	}
	//exhaustruct:ignore // the checks below only need the host provisioning inputs
	facts := analyser.ManagedConfigFacts{
		Paths: opts.Paths, Slug: opts.Slug, Agent: opts.Agent, Logger: opts.Logger,
		ProvisionHostConfig: managed.ProvisionHostConfig,
	}
	if managed.CreatesFirstSnippet && analyser.FirstSnippetDisplacesHostConfig(facts) {
		return "", &refusal{
			note: fmt.Sprintf("managed agent config %s would replace a host config file the launcher copies, or "+
				"that cannot be checked; it is not written. Start a new learning session to review it.", managed.Name),
			err: "",
		}, nil
	}
	if managed.IntegrationProvisioning != "" {
		if analyser.CurrentIntegrationProvisioning(facts, managed) != managed.IntegrationProvisioning {
			return "", &refusal{
				note: "the next provisioned agent config changed since review; the managed config is not written. " +
					"Configure the integration in the OpenCode config you use, or remove the override or competing config source " +
					"and start a new learning session.",
				err: "",
			}, nil
		}
	}
	return dir, planManagedConfig(managed, opts, batch), nil
}

// planConfigKeyWrite resolves a launcher-config write's directory, refusing a
// per-slug key the project layer owns or a flag or environment variable
// shadows, and resolves an additive allow list against the policy configured
// now.
func planConfigKeyWrite(
	write analyser.Write,
	setting *analyser.ConfigKeyWrite,
	opts ApplyOptions,
) ([]plannedWrite, *refusal, error) {
	// Only the project scope's target can refuse, and only a per-slug key can
	// be owned by the project layer.
	dir, refusal := scopeTarget(write.Scope, opts)
	if write.Scope != analyser.ScopeProject {
		refusal = refuseProjectOwnedKey(setting.Key, opts)
	}
	if refusal == nil {
		refusal = planConfigKey(setting, dir, opts)
	}
	if refusal != nil {
		return nil, refusal, nil
	}
	plan, err := planAddedEntries(plannedWrite{write: write, dir: dir, secretValue: "", note: ""}, opts)
	if err != nil {
		return nil, nil, err
	}
	return []plannedWrite{plan}, nil, nil
}

// planManagedConfig refuses a managed-config write whose content references a
// secret no user-scope declaration provides, so a ${ENVVAR} placeholder is never
// installed without the secret it resolves to. It re-reads the declarations at
// apply time: a secret finding the user declined, skipped, or that failed leaves
// the entry an earlier proposal named but never wrote, and the dependent config
// must not be installed on that. A secret the same finding writes is planned
// with it. When the transfer itself proposes the binding,
// the declaration must be compatible with it, so an existing incompatible one
// does not satisfy the dependency. The generic and per-slug user scopes are
// consulted, the two a placeholder can be declared in.
func planManagedConfig(managed *analyser.ManagedConfigWrite, opts ApplyOptions, batch applyBatch) *refusal {
	if len(managed.RequiresEnvVars) == 0 {
		return nil
	}
	declared, err := declaredEnvVars(opts)
	if err != nil {
		return &refusal{
			note: fmt.Sprintf(
				"managed agent config %s: the secret declarations cannot be read: %v",
				managed.Name,
				err,
			),
			err: err.Error(),
		}
	}
	for _, envVar := range managed.RequiresEnvVars {
		if batch.plannedHere[envVar] {
			continue
		}
		if proposed, ok := batch.proposedSecrets[envVar]; ok {
			if refusal := planSecretDependency(managed, proposed, opts); refusal != nil {
				return refusal
			}
			continue
		}
		if declared[envVar] {
			continue
		}
		return &refusal{
			note: fmt.Sprintf(
				"managed agent config %s references %s, which no secret declares; it is not written",
				managed.Name,
				envVar,
			),
			err: "",
		}
	}
	return planReferences(managed, opts)
}

// planReferences refuses managed when a secret it references no longer binds
// the reference the way the analysis checked it: its declaration moved to
// another host, allows any host, was limited to header fields, or no longer has
// the ${NAME} placeholder a ${NAME} reference needs. A name the batch proposes
// is checked the same way: the dependency check admits it only when the
// declaration in place equals the proposal.
func planReferences(managed *analyser.ManagedConfigWrite, opts ApplyOptions) *refusal {
	declared := envsecret.DeclaredForTransfer(opts.Paths, opts.Slug)
	for _, reference := range managed.References {
		if !reference.BoundBy(declared.Hosts, declared.HeaderBound, declared.LiteralPlaceholders) {
			//exhaustruct:ignore // a changed declaration has no underlying error
			return &refusal{note: fmt.Sprintf(
				"managed agent config %s references %s, whose secret declaration changed and no longer binds it "+
					"for %s (host scope, any host, header fields, or placeholder); it is not written. "+
					"Start a new learning session to review it.",
				managed.Name, reference.EnvVar, reference.Host,
			)}
		}
	}
	return nil
}

// errManagedDestinationChanged reports that a managed-config write's
// destination no longer holds what its content was derived from.
var errManagedDestinationChanged = errors.New("the managed config destination changed")

// checkManagedDestination reports errManagedDestinationChanged when managed's
// destination no longer holds what Content was derived from, and the error of
// a destination it cannot read, which a retry of a replayed session can
// complete.
func checkManagedDestination(managed *analyser.ManagedConfigWrite, dir string) error {
	if managed.Replaces == "" {
		return nil
	}
	current, err := destinationDigest(filepath.Join(dir, managed.Name))
	if err != nil {
		return fmt.Errorf("read the managed agent config %s: %w", managed.Name, err)
	}
	if current != managed.Replaces {
		return errManagedDestinationChanged
	}
	return nil
}

// planManagedDestination turns checkManagedDestination into a refusal of a
// changed destination or a planning error.
func planManagedDestination(managed *analyser.ManagedConfigWrite, dir string) (*refusal, error) {
	err := checkManagedDestination(managed, dir)
	if !errors.Is(err, errManagedDestinationChanged) {
		return nil, err
	}
	return &refusal{
		note: fmt.Sprintf("managed agent config %s changed since the session ended; it is not written. "+
			"Start a new learning session to save the change.", managed.Name),
		err: "",
	}, nil
}

// planManagedLayers refuses managed when the agent's other config snippets are
// no longer the ones its content was checked against: a snippet added or
// changed while the proposal was open may override a saved setting.
func planManagedLayers(managed *analyser.ManagedConfigWrite, opts ApplyOptions) *refusal {
	if managed.Layers == "" {
		return nil
	}
	//exhaustruct:ignore // the digest reads only the paths, slug, and agent
	// Snippets that cannot be resolved digest to "", which no write carries.
	current, _ := analyser.ManagedConfigLayersDigest(
		analyser.ManagedConfigFacts{Paths: opts.Paths, Slug: opts.Slug, Agent: opts.Agent}, managed.Name)
	if current == managed.Layers {
		return nil
	}
	return &refusal{
		note: fmt.Sprintf("the agent's other config snippets changed since managed agent config %s was checked "+
			"against them; it is not written. Start a new learning session to save the change.", managed.Name),
		err: "",
	}
}

// destinationDigest is the ManagedConfigWrite.Replaces of path as it is now:
// ManagedConfigAbsent when no entry is there, "", which no derived write
// replaces, for an entry readManagedFile reads no content from, and the digest
// of the content otherwise.
func destinationDigest(path string) (string, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return analyser.ManagedConfigAbsent, nil
	}
	content, ok, err := readManagedFile(path)
	if !ok {
		return "", err
	}
	return analyser.ManagedConfigDigest(content), nil
}

// planSecretDependency refuses managed when the binding the transfer proposes for
// envVar is not available: it conflicts with an existing declaration, cannot be
// written, or the state cannot be read. A compatible existing declaration is
// Reuse and independently satisfies the dependency.
func planSecretDependency(
	managed *analyser.ManagedConfigWrite,
	proposed analyser.SecretWrite,
	opts ApplyOptions,
) *refusal {
	spec, ok := proposedSecretSpec(&proposed, opts)
	if !ok {
		return &refusal{
			note: fmt.Sprintf(
				"managed agent config %s references %s, whose value cannot be resolved; it is not written",
				managed.Name,
				proposed.EnvVar,
			),
			err: "",
		}
	}
	//exhaustruct:ignore // the dependency decision moves no home target
	decision, err := decideBinding(secretbinding.Request{
		Paths:    opts.Paths,
		Slug:     opts.Slug,
		EnvVar:   proposed.EnvVar,
		Spec:     spec,
		Provider: proposed.Provider,
	})
	if err != nil {
		return &refusal{
			note: fmt.Sprintf(
				"managed agent config %s: the secret declarations cannot be read: %v",
				managed.Name,
				err,
			),
			err: err.Error(),
		}
	}
	if decision.Outcome == secretbinding.Conflict {
		//exhaustruct:ignore // a binding conflict has no underlying error
		return &refusal{
			note: fmt.Sprintf("managed agent config %s is not written: %s", managed.Name, decision.Reason),
		}
	}
	if decision.Outcome != secretbinding.Reuse {
		return &refusal{
			note: fmt.Sprintf(
				"managed agent config %s references %s, which no secret declares; it is not written",
				managed.Name,
				proposed.EnvVar,
			),
			err: "",
		}
	}
	return nil
}

// proposedSecretSpec renders the declaration the transfer would write for
// secret, resolving its value in memory and its current placeholder, so the
// dependency is compared against the binding the applier would actually use.
func proposedSecretSpec(secret *analyser.SecretWrite, opts ApplyOptions) (envsecret.SecretSpec, bool) {
	//exhaustruct:ignore // the placeholder resolver reads only the secret
	resolved := withCurrentPlaceholder(analyser.Write{Scope: analyser.ScopePerSlugUser, Action: secret}, opts)
	value, ok := resolveSecretValue(resolved.Secret(), opts)
	if !ok || value == "" {
		return envsecret.SecretSpec{}, false
	}
	return secretSpec(plannedWrite{write: resolved, dir: "", secretValue: value, note: ""}), true
}

// declaredEnvVars returns the env-var names the user-scope secret files declare,
// across the scopes a ${ENVVAR} placeholder can be declared in, from
// env.secret.yaml and the legacy env.secret alike: the runtime loads both, and
// the analysis offered the save on the same declarations. The legacy file is
// read as the runtime reads it, so an unreadable one declares nothing rather
// than blocking a save another file backs. The project scope is skipped: it
// needs its own approval and never carries a per-slug provisioned config's
// secret.
func declaredEnvVars(opts ApplyOptions) (map[string]bool, error) {
	declared := map[string]bool{}
	for _, scope := range configpaths.ConfigScopes(opts.Paths, opts.Slug) {
		if scope.Kind == configpaths.ScopeProject {
			// gomutants:disable-next-line INVERT_LOOP_CTRL reason="the project scope is last in ConfigScopes, so breaking at it reads the same scopes as continuing"
			continue
		}
		names, err := envsecret.SecretSpecNames(scope.Dir)
		if err != nil {
			return nil, err
		}
		for name := range names {
			declared[name] = true
		}
		for name := range envsecret.ParseSecretSpecLegacy(scope.EnvSecretFile(), termio.DiscardLogger()) {
			declared[name] = true
		}
	}
	return declared, nil
}

// refuseProjectDefinedSecrets refuses a learned binding or managed config that
// would give every clone a project secret it does not have.
func refuseProjectDefinedSecrets(finding analyser.Finding, opts ApplyOptions) *refusal {
	for _, write := range finding.Writes {
		if secret := write.Secret(); secret != nil && !secret.Remove {
			subject := "secret " + secret.EnvVar
			projectFile, err := secretbinding.ProjectDeclaration(opts.Paths, secret.EnvVar)
			if err != nil {
				return projectSecretReadRefusal(subject, opts, err)
			}
			if projectFile != "" {
				return projectSecretNameRefusal(subject, secret.EnvVar, projectFile, opts)
			}
		}
		managed := write.ManagedConfig()
		if managed == nil {
			continue
		}
		subject := "managed agent config " + managed.Name
		for _, envVar := range managed.RequiresEnvVars {
			projectFile, err := secretbinding.ProjectDeclaration(opts.Paths, envVar)
			if err != nil {
				return projectSecretReadRefusal(subject, opts, err)
			}
			if projectFile != "" {
				return projectSecretReferenceRefusal(envVar, subject, projectFile, opts)
			}
		}
	}
	return nil
}

// refuseProjectOwnedKey refuses a per-slug write of key the project config
// sets, directly or through the shared key it stands in for (analyser.ShadowingKeys).
func refuseProjectOwnedKey(key string, opts ApplyOptions) *refusal {
	for _, shadowing := range analyser.ShadowingKeys(key) {
		if projectSets(key, shadowing, opts) {
			return &refusal{
				note: fmt.Sprintf(
					"%s is set by the project config; a per-slug write would not take effect",
					shadowing,
				),
				err: "",
			}
		}
	}
	return nil
}

// projectSets reports whether the project config sets shadowing over a
// per-slug write of key. An agent's network setting is resolved layer by
// layer, so the project layer wins whenever it sets the key or the shared key
// that clears it; any other key follows viper's merge, where a literal dotted
// key in a lower layer can shadow the project's nested one.
func projectSets(key, shadowing string, opts ApplyOptions) bool {
	if analyser.SharedNetworkKey(key) != key {
		return viperconfig.LayerSets(opts.Paths.ProjectConfigDir(), shadowing)
	}
	owner, owned := viperconfig.LayerSettingOwner(opts.Paths, opts.Slug, shadowing)
	return owned && owner == opts.Paths.ProjectConfigDir()
}

// scopeTarget resolves the launcher-config directory of a write's scope: the
// project config dir, which needs a checkout slug for its approval, or the
// per-slug user config dir.
func scopeTarget(scope analyser.Scope, opts ApplyOptions) (string, *refusal) {
	if scope != analyser.ScopeProject {
		return opts.Paths.UserSlugConfigDir(opts.Slug), nil
	}
	if opts.CheckoutSlug == "" {
		return "", &refusal{note: "a project-scope write has no checkout slug for its approval", err: ""}
	}
	return opts.Paths.ProjectConfigDir(), nil
}

// managedConfigTarget resolves a managed-config write's agent config directory,
// refusing the project scope and a name that is not one clean path element.
func managedConfigTarget(
	scope analyser.Scope,
	managed *analyser.ManagedConfigWrite,
	opts ApplyOptions,
) (string, *refusal) {
	if scope == analyser.ScopeProject {
		return "", &refusal{
			note: "a managed agent config file is not written to the project scope; " +
				"only the per-slug user scope owns it",
			err: "",
		}
	}
	if refusal := validateManagedConfigName(managed.Name); refusal != nil {
		return "", refusal
	}
	return managedConfigDir(opts)
}

// homeFileTarget resolves a provisioned home file's per-slug directory,
// refusing the project scope and a name that is not one clean path element.
func homeFileTarget(scope analyser.Scope, home *analyser.HomeFileWrite, opts ApplyOptions) (string, *refusal) {
	if scope == analyser.ScopeProject {
		return "", &refusal{
			note: "a provisioned home file is not written to the project scope; only the per-slug user scope owns it",
			err:  "",
		}
	}
	if refusal := validateManagedConfigName(home.Name); refusal != nil {
		return "", refusal
	}
	return opts.Paths.UserSlugConfigDir(opts.Slug), nil
}

// managedConfigDir resolves the agent config directory a managed-config write
// targets: the per-slug user scope's dir joined with the agent's primary
// config-dir name, which is what provisioning merges snippets from. It refuses
// an unset agent — which agent.Lookup would otherwise resolve to the default —
// an unknown agent, or one whose profile declares an unusable config-dir name,
// rather than writing into a directory no scope reads or one the caller did not
// name.
func managedConfigDir(opts ApplyOptions) (string, *refusal) {
	if opts.Agent == "" {
		return "", &refusal{
			note: "a managed agent config file has no agent selected; it is not written",
			err:  "",
		}
	}
	profile, ok := agent.Lookup(opts.Agent)
	if !ok {
		return "", &refusal{
			note: fmt.Sprintf("unknown agent %q; a managed agent config file has no target dir", opts.Agent),
			err:  "",
		}
	}
	names, err := agent.ConfigDirNames(profile)
	if err != nil {
		return "", &refusal{
			note: fmt.Sprintf("agent %s has no usable config-dir name: %v", opts.Agent, err),
			err:  err.Error(),
		}
	}
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: opts.Paths.UserSlugConfigDir(opts.Slug)}
	return scope.AgentConfigDir(names[0]), nil
}

// validateManagedConfigName refuses a managed-config file name that is not a
// single clean path element. The finder always passes filepath.Base, but the
// applier joins the name under the scope directory unchecked, so a name like
// "../x" would escape it; the write is a reported skip, never a path outside
// the target directory.
func validateManagedConfigName(name string) *refusal {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) {
		return &refusal{
			note: fmt.Sprintf(
				"managed agent config name %q is not a single file name; it is not written",
				name,
			),
			err: "",
		}
	}
	return nil
}

// decideBinding decides a learned binding against user scopes. It is a seam so a
// test can drive an unreadable state.
var decideBinding = secretbinding.Decide

// planLearnedSecret plans a secret write and decides a learned per-slug
// addition against the user scopes. It returns no plan when every existing
// declaration of the name already is the binding, so nothing is written, and
// refuses a different declaration or a new binding that would activate an
// older reference. The decision uses the write's resolved placeholder, so the
// binding judged is the one that would be written.
func planLearnedSecret(
	finding analyser.Finding,
	write analyser.Write,
	dir string,
	opts ApplyOptions,
) ([]plannedWrite, *refusal) {
	plan, planRefusal := planSecret(write, dir, opts)
	if planRefusal != nil {
		return nil, planRefusal
	}
	if !movesProjectEntry(finding, write.Secret().EnvVar) {
		if refusal := refuseActivatedPlaceholder(plan.write, opts); refusal != nil {
			return nil, refusal
		}
	}
	if !isLearnedAddition(finding, plan) {
		return []plannedWrite{plan}, nil
	}
	if finding.Kind == analyser.KindConfig {
		// A config finding reaching here is C7's inline move, the only config
		// secret write decided like a learned addition: the project-name
		// admission covers it, and a config reached through a symlink is left
		// for a hand move, so the finding is not written.
		if refusal := refuseProjectDefinedSecrets(finding, opts); refusal != nil {
			return nil, refusal
		}
		if analyser.ReachedThroughSymlink(write.Secret().Source, opts.Paths.UserSlugConfigDir(opts.Slug)) {
			return nil, &refusal{ //exhaustruct:ignore // a symlinked config is not a planning error
				note: fmt.Sprintf(
					"secret %s is inline in %s, which is reached through a symlink; it is not moved — move it by hand",
					write.Secret().EnvVar, write.Secret().Source)}
		}
	}
	decision, err := decideBinding(secretbinding.Request{
		Paths:            opts.Paths,
		Slug:             opts.Slug,
		EnvVar:           write.Secret().EnvVar,
		Spec:             secretSpec(plan),
		Provider:         write.Secret().Provider,
		MovedHomeTargets: movedHomeTargets(finding),
	})
	if err != nil {
		return nil, &refusal{
			note: fmt.Sprintf(
				"secret %s: the existing secrets and agent configs cannot be read: %v",
				write.Secret().EnvVar,
				err,
			),
			err: err.Error(),
		}
	}
	if decision.Outcome == secretbinding.Conflict {
		//exhaustruct:ignore // a binding conflict has no underlying error
		return nil, &refusal{note: decision.Reason}
	}
	if decision.Outcome == secretbinding.Reuse {
		return nil, nil
	}
	return []plannedWrite{plan}, nil
}

// movedHomeTargets returns the VM-home targets the finding replaces with the
// secret's placeholder. An exposed login key's store is one: its source holds
// the key under the env-var name, which the binding decision reads as the
// store's own field rather than a reference.
func movedHomeTargets(finding analyser.Finding) []string {
	var targets []string
	for _, write := range finding.Writes {
		if write.HomeFile() != nil {
			targets = append(targets, write.HomeFile().Target)
		}
	}
	return targets
}

// isLearnedAddition reports whether plan adds a per-slug secret that is decided
// as a new binding. A config harden move or narrowing is exempt: it rewrites a
// secret the user already has.
func isLearnedAddition(finding analyser.Finding, plan plannedWrite) bool {
	return !plan.write.Secret().Remove && plan.write.Scope == analyser.ScopePerSlugUser &&
		!rewritesAnExistingSecret(finding, plan)
}

// rewritesAnExistingSecret reports whether a config harden finding moves the
// secret out of the project scope (C1: it removes the project entry) or narrows
// it in place (C2: it reads the value from the scope it writes). A C7 inline move
// is decided like a learned one, but is exempt when the same run moves a project
// entry of its env var: that entry's removal is part of the same acceptance, so
// the C1 move is where the binding is decided, not the C7 copy of it.
func rewritesAnExistingSecret(finding analyser.Finding, plan plannedWrite) bool {
	if finding.Kind != analyser.KindConfig {
		return false
	}
	if plan.write.Secret().Source == plan.dir {
		return true
	}
	return movesAProjectSecret(finding, plan)
}

// movesAProjectSecret reports whether finding removes the project-scope entry of
// plan's env var.
func movesAProjectSecret(finding analyser.Finding, plan plannedWrite) bool {
	return slices.ContainsFunc(finding.Writes, func(write analyser.Write) bool {
		return write.Scope == analyser.ScopeProject && write.Secret() != nil && write.Secret().Remove &&
			write.Secret().EnvVar == plan.write.Secret().EnvVar
	})
}

// planSecret validates that the target secret file can be edited, resolves a
// static secret's value in memory, and refuses a secret with no derivable host
// or no resolvable value. Validating the file first means a finding whose
// removal or addition would fail on an unparseable file is refused whole, before
// any of its writes run. A static secret is never migrated without a host and
// never gains allow_any_host_dangerous; a login credential is never read. The
// placeholder is re-read too: a rewrite keeps the source's current placeholder,
// not the one the finding captured when it was derived.
func planSecret(write analyser.Write, dir string, opts ApplyOptions) (plannedWrite, *refusal) {
	if err := envsecret.ValidateSecretFile(dir); err != nil {
		return plannedWrite{}, &refusal{
			note: fmt.Sprintf("secret %s cannot be edited in %s: %v", write.Secret().EnvVar, dir, err),
			err:  err.Error(),
		}
	}
	resolved := withCurrentPlaceholder(write, opts)
	if resolved.Secret().Remove {
		return plannedWrite{write: resolved, dir: dir, secretValue: "", note: ""}, nil
	}
	if len(resolved.Secret().Hosts) == 0 {
		return plannedWrite{}, &refusal{
			note: fmt.Sprintf("secret %s has no derivable host; it stays in the sandbox home", write.Secret().EnvVar),
			err:  "",
		}
	}
	value, ok := resolveSecretValue(resolved.Secret(), opts)
	if !ok || value == "" {
		return plannedWrite{}, &refusal{
			note: fmt.Sprintf("secret %s has no resolvable value; it is not migrated", write.Secret().EnvVar),
			err:  "",
		}
	}
	return plannedWrite{write: resolved, dir: dir, secretValue: value, note: ""}, nil
}

// withCurrentPlaceholder returns write holding the placeholder its source
// declares now, when the caller can resolve it; the finding's own copy is left
// untouched, so a rebuilt plan never carries a stale placeholder. A source the
// caller reports as declaring no token clears the carried one, so the env-var
// default applies rather than a token the source no longer declares. A write with
// no carried token is left to its own default. A per-slug write's target follows
// the resolved token, so the activation guard sees what is written.
func withCurrentPlaceholder(write analyser.Write, opts ApplyOptions) analyser.Write {
	if opts.SecretPlaceholder == nil {
		return write
	}
	carriedSecret := write.Secret()
	carried := carriedSecret.Placeholder != ""
	placeholder, declared := opts.SecretPlaceholder(*carriedSecret)
	// gomutants:disable-next-line BRANCH_IF reason="without a carried token the target is empty too, so the copy below writes the same placeholder and target"
	if !declared && !carried {
		return write
	}
	if !declared {
		placeholder = ""
	}
	secret := *carriedSecret
	secret.Placeholder = placeholder
	// A write that names a token to act on keeps its target current; one that
	// carries only its declaration's placeholder marks the target now.
	if carriedSecret.Target != "" || carried {
		secret.Target = placeholderFor(&secret)
	}
	write.Action = &secret
	return write
}

// resolveSecretValue resolves a static secret's value through the caller's
// in-memory source, and reports false when there is none.
func resolveSecretValue(secret *analyser.SecretWrite, opts ApplyOptions) (string, bool) {
	if secret.Value != "" {
		return secret.Value, true
	}
	if opts.SecretValue == nil {
		return "", false
	}
	return opts.SecretValue(*secret)
}

// planFileMode refuses a file-mode write when the scope's env.secret.yaml is
// absent or cannot be edited. Nothing to chmod is a skip, not a creation; an
// unparseable file (or one the project guard refuses) is not the file harden
// means to tighten. A project-scope file is verified through the guard, so an
// unapproved project scope is refused here.
func planFileMode(dir string) *refusal {
	path := secretFilePath(dir)
	if _, err := os.Stat(path); err != nil {
		return &refusal{
			note: fmt.Sprintf("%s has no secret file to tighten", dir),
			err:  "",
		}
	}
	if err := envsecret.ValidateSecretFile(dir); err != nil {
		return &refusal{
			note: fmt.Sprintf("secret file %s cannot be edited: %v", path, err),
			err:  err.Error(),
		}
	}
	return nil
}

// planConfigKey refuses a config-key write that a flag or environment variable
// would shadow, and one whose target file is not an editable YAML document.
func planConfigKey(setting *analyser.ConfigKeyWrite, dir string, opts ApplyOptions) *refusal {
	for _, key := range analyser.ShadowingKeys(setting.Key) {
		if source, shadowed := resourceproposal.ShadowSource(key, setByFlag(opts, key)); shadowed {
			return &refusal{
				note: fmt.Sprintf("%s is set by %s; a written config value would not take effect", key, source),
				err:  "",
			}
		}
	}
	editable, err := configDirEditable(dir)
	if err != nil {
		return &refusal{note: fmt.Sprintf("%s cannot be read for editing: %v", dir, err), err: err.Error()}
	}
	if !editable {
		return &refusal{
			note: fmt.Sprintf("%s holds a non-YAML config file; it cannot be edited format-preservingly", dir),
			err:  viperconfig.ErrUnsupportedConfigFormat.Error(),
		}
	}
	return nil
}

// planHomeFile refuses a provisioned home file the finding does not own. No
// scope may already address its target: the finding replaces it, not overwrites
// its mapping. And no other entry of the scopes that could address the file
// may resolve to it, by path or by file identity (a symlink or hard link to
// it): the write would change what that mapping provisions, and that mapping
// may stay after the finding's own one is dropped. A file provisioning reports
// missing (not there) is nobody's, so it is replaced.
func planHomeFile(home *analyser.HomeFileWrite, dir string, opts ApplyOptions) *refusal {
	// The project config's base may be relative to the working directory, so a
	// resolved source is compared in absolute form; both sides of a comparison
	// resolve against the same configuration either way.
	absoluteDir, err := filepath.Abs(dir)
	if err != nil {
		return &refusal{note: fmt.Sprintf("%s cannot be resolved: %v", dir, err), err: err.Error()}
	}
	file := filepath.Join(absoluteDir, configpaths.HomeFileDirName, home.Name)
	for _, scopeDir := range []string{dir, opts.Paths.ProjectConfigDir()} {
		manifest, _, err := homeconfig.ReadHomeFromConfigDir(scopeDir)
		if err != nil {
			return &refusal{note: fmt.Sprintf("%s cannot be read for editing: %v", scopeDir, err), err: err.Error()}
		}
		for target, entry := range manifest {
			if filepath.Clean(target) == filepath.Clean(home.Target) {
				return &refusal{
					note: fmt.Sprintf(
						"home target %s is already configured in %s; it is not replaced",
						home.Target,
						scopeDir,
					),
					err: "",
				}
			}
			source := homeconfig.ResolveManifestSource(target, entry.Source, scopeDir)
			if refersToFile(source, file) {
				return &refusal{
					note: fmt.Sprintf(
						"home target %s in %s is already provisioned from %s, which this change would replace; "+
							"remove that mapping, or point it elsewhere, before retrying",
						target,
						scopeDir,
						filepath.ToSlash(filepath.Join(configpaths.HomeFileDirName, home.Name)),
					),
					err: "",
				}
			}
		}
	}
	if err := viperconfig.ValidateSettingAtForTarget(
		opts.Paths, opts.Slug, dir, []string{"home", home.Target}, homeFileSetting(home),
	); err != nil {
		return &refusal{note: fmt.Sprintf("%s cannot be edited: %v", dir, err), err: err.Error()}
	}
	return nil
}

// refersToFile reports whether source is file, by path or by identity: the
// path comparison is the cheap first check, os.SameFile catches a symlinked or
// hard-linked source, and a source that does not exist yet is compared by the
// path its symlinks resolve to, so a dangling link aimed at file is caught
// before a write creates it. A source whose last link does not exist matches
// nothing.
func refersToFile(source, file string) bool {
	if cleanAbs(source) == file {
		return true
	}
	info, err := os.Stat(source)
	if err != nil {
		if target, isLink := siblingLinkTarget(source); isLink {
			return target == file
		}
		return cleanAbs(resolveSymlinks(source)) == file
	}
	target, targetErr := os.Stat(file)
	return targetErr == nil && os.SameFile(info, target)
}

// resolveSymlinks resolves source's symlinks and leaves the part that does not
// exist as it is, so a path not created yet still reports its existing prefix
// resolved. A link that cannot be read stays, which matches no file.
func resolveSymlinks(source string) string {
	resolved, err := filepath.EvalSymlinks(source)
	if err == nil {
		return resolved
	}
	parent := filepath.Dir(source)
	if parent == source {
		return source
	}
	return filepath.Join(resolveSymlinks(parent), filepath.Base(source))
}

// siblingLinkTarget returns the path source links to when source is a symlink,
// existing or dangling, which is what resolves a dangling link: EvalSymlinks
// reads the link's parent and its target, not the link itself.
func siblingLinkTarget(source string) (string, bool) {
	target, err := os.Readlink(source)
	if err != nil {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(source), target)
	}
	return resolveSymlinks(target), true
}

// cleanAbs returns path in absolute, cleaned form, or as cleaned when it cannot
// be made absolute.
func cleanAbs(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return absolute
}

// configDirEditable reports whether the config file a write would edit in dir
// can be edited format-preservingly: a directory with no config file (a new YAML
// file may be created) or one holding a YAML file. A JSON, JSONC, or JSON5
// file is not editable, so the caller skips rather than corrupt the document.
func configDirEditable(dir string) (bool, error) {
	// A directory with no config file reports no path, whose empty extension
	// configdecode reads as YAML, so the fall-through allows creating one.
	path, _, _, err := configdecode.FindFile(dir)
	if err != nil {
		return false, err
	}
	// FindFile only returns a path whose extension configdecode knows, so the
	// format is always recognised here.
	format, _ := configdecode.FormatFor(path)
	return format == configdecode.FormatYAML, nil
}

// setByFlag reports whether the caller says a flag set key, treating a nil
// predicate as "no flag".
func setByFlag(opts ApplyOptions, key string) bool {
	return opts.SetByFlag != nil && opts.SetByFlag(key)
}

// askApplyOrAcceptAll is askApply, answered by AcceptAll (the top-level "Save
// all") except for a finding that always asks.
func askApplyOrAcceptAll(
	opts ApplyOptions, finding analyser.Finding, plans []plannedWrite,
) (bool, []string, error) {
	if opts.AcceptAll && !finding.AlwaysAsk {
		return true, nil, nil
	}
	return askApply(opts.UI, finding, plans)
}

// promptUI is the role set askApply needs: one interactive choice, and for the
// egress lock the stale-input discard and the exceptions answer.
type promptUI interface {
	Select(prompt string, choices []termio.Choice, defaultKey string) (string, error)
	Input(prompt, defaultValue string) (string, error)
	DiscardTypeAhead()
}

// askApply puts one finding to the user and reports whether it was accepted,
// and the hosts an accepted egress lock leaves out. An observed egress lock has
// its own dialog; any other finding takes Apply and Skip, where Select is not
// answered by assume-yes, mirroring the project trust gate, and its default
// declines.
func askApply(ui promptUI, finding analyser.Finding, plans []plannedWrite) (bool, []string, error) {
	if allow, ok := egressAllowWriteOf(finding); ok {
		return askEgressLock(ui, finding, allow, planNotes(plans))
	}
	key, err := ui.Select(applyPrompt(finding), []termio.Choice{
		{Key: applyFindingKey, Label: "Apply", Description: "write the proposed change"},
		{Key: skipFindingKey, Label: "Skip", Description: "leave it unchanged"},
	}, skipFindingKey)
	if err != nil {
		return false, nil, fmt.Errorf("ask to apply the finding: %w", err)
	}
	return key == applyFindingKey, nil, nil
}

// planNotes returns what the plans left out of the proposal.
func planNotes(plans []plannedWrite) []string {
	var notes []string
	for _, plan := range plans {
		if plan.note != "" {
			notes = append(notes, plan.note)
		}
	}
	return notes
}

// applyPrompt renders the one question a finding is accepted through: its
// evidence summary and each write's text, never a secret value.
func applyPrompt(finding analyser.Finding) string {
	var lines []string
	if finding.Evidence.Summary != "" {
		lines = append(lines, finding.Evidence.Summary)
	}
	for _, write := range finding.Writes {
		if write.Text != "" {
			lines = append(lines, write.Text)
		}
	}
	lines = append(lines, "Apply this change?")
	return strings.Join(lines, "\n")
}

// egressAllowWriteOf returns the allow-list write a finding makes, and whether
// it makes one at all: only the observed egress lock renders its destinations,
// because a secret's or a config finding's (config harden's wildcard drop)
// destinations are not observed egress.
func egressAllowWriteOf(finding analyser.Finding) (*analyser.ConfigKeyWrite, bool) {
	if finding.Kind != analyser.KindObservation {
		return nil, false
	}
	for _, write := range finding.Writes {
		setting := write.ConfigKey()
		if setting != nil && analyser.SharedNetworkKey(setting.Key) == analyser.EgressAllowKey && !setting.Remove {
			return setting, true
		}
	}
	return nil, false
}

// executeWrite performs one planned write and returns the directory it wrote to.
func executeWrite(plan plannedWrite, opts ApplyOptions) (string, error) {
	switch action := plan.write.Action.(type) {
	case *analyser.SecretWrite:
		return plan.dir, executeSecret(plan, opts)
	case *analyser.FileModeWrite:
		return plan.dir, os.Chmod(secretFilePath(plan.dir), action.Mode)
	case *analyser.ManagedConfigWrite:
		return plan.dir, executeManagedConfig(plan)
	case *analyser.HomeFileWrite:
		return plan.dir, executeHomeFile(plan, opts)
	case *analyser.ConfigKeyWrite:
		return plan.dir, executeConfigKey(plan, action, opts)
	case *analyser.Reference:
		return plan.dir, nil
	default:
		// A write with no action changes nothing, like a reference step.
		return plan.dir, nil
	}
}

// executeConfigKey writes or removes a launcher-config key, through the project
// trust gate for the project scope.
func executeConfigKey(plan plannedWrite, setting *analyser.ConfigKeyWrite, opts ApplyOptions) error {
	if plan.write.Scope == analyser.ScopeProject {
		return executeProjectSetting(plan.dir, setting, opts)
	}
	return writeSetting(opts.Paths, opts.Slug, plan.dir, setting)
}

// writeSetting writes setting's key to its value in dir's launcher config, or
// removes the key, using the literal override shape when a lower layer's
// winning key would shadow a nested write.
func writeSetting(paths configpaths.ConfigPaths, slug, dir string, setting *analyser.ConfigKeyWrite) error {
	if setting.Remove {
		return viperconfig.RemoveSettingForTarget(paths, slug, dir, setting.Key)
	}
	return viperconfig.WriteSettingForTarget(paths, slug, dir, setting.Key, setting.Value)
}

// secretFilePath returns the env.secret.yaml path a file-mode write targets in
// dir.
func secretFilePath(dir string) string {
	return filepath.Join(dir, configpaths.EnvSecretFileName+".yaml")
}

// executeHomeFile writes the home file under the scope's home/ directory and
// maps its target to it with keep-login in the scope's config. The config target
// is checked for a group config alias before the home file is written, so a
// refused write leaves the shared group directory untouched.
func executeHomeFile(plan plannedWrite, opts ApplyOptions) error {
	home := plan.write.HomeFile()
	source := filepath.Join(configpaths.HomeFileDirName, home.Name)
	keyPath := []string{"home", home.Target}
	if err := viperconfig.ValidateSettingAtForTarget(
		opts.Paths, opts.Slug, plan.dir, keyPath, homeFileSetting(home),
	); err != nil {
		return err
	}
	if err := atomicwrite.WriteFileMode(filepath.Join(plan.dir, source), home.Content, 0o600); err != nil {
		// gomutants:disable-next-line ERRORF_WRAP reason="the applier reports the error only as ApplyResult.Err text, where %w and %v render the same"
		return fmt.Errorf("write home file %s: %w", source, err)
	}
	return viperconfig.WriteSettingAtForTarget(opts.Paths, opts.Slug, plan.dir, keyPath, homeFileSetting(home))
}

func homeFileSetting(home *analyser.HomeFileWrite) map[string]any {
	return map[string]any{
		"source":     filepath.ToSlash(filepath.Join(configpaths.HomeFileDirName, home.Name)),
		"keep-login": true,
	}
}

// executeManagedConfig writes one managed agent config file atomically, creating
// the agent config directory. A new file is world-readable (0o644) because it
// is configuration, not a credential: the secret values the launcher writes in
// it are placeholders. A file that exists keeps its mode, so a narrower one
// the user set over a value of their own is never widened.
func executeManagedConfig(plan plannedWrite) error {
	managed := plan.write.ManagedConfig()
	path := filepath.Join(plan.dir, managed.Name)
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	return atomicwrite.WriteFileMode(path, managed.Content, mode)
}

// writeSecretSpec and removeSecretSpec install changes to a scope's
// env.secret.yaml. They are seams so a test can simulate a competing edit
// landing between planning and execution.
var (
	writeSecretSpec  = envsecret.WriteSecretSpec
	removeSecretSpec = envsecret.RemoveSecretSpec
)

// executeSecret writes or removes one static secret of a planned write.
func executeSecret(plan plannedWrite, opts ApplyOptions) error {
	secret := plan.write.Secret()
	if plan.write.Scope == analyser.ScopeProject {
		return executeProjectSecret(plan, opts)
	}
	if secret.Remove {
		return removeSecretSpec(plan.dir, secret.EnvVar)
	}
	return writeSecretSpec(plan.dir, secret.EnvVar, secretSpec(plan))
}

// placeholderFor is the guest-visible placeholder a declared secret resolves to:
// the custom one it names, or the env-var default when it names none.
func placeholderFor(secret *analyser.SecretWrite) string {
	if secret.Placeholder != "" {
		return secret.Placeholder
	}
	return envsecret.PlaceholderFor(secret.EnvVar)
}

// secretSpec is the declaration a planned secret addition writes. It keeps the
// placeholder the rewritten declaration already carries, so an agent config
// that sends it keeps matching the secret; a new declaration takes the env-var
// placeholder.
func secretSpec(plan plannedWrite) envsecret.SecretSpec {
	secret := plan.write.Secret()
	placeholder := placeholderFor(secret)
	//exhaustruct:ignore // the writer never sets the dangerous field, and the single host stays unset
	return envsecret.SecretSpec{
		Value:                 plan.secretValue,
		Host:                  "",
		Hosts:                 secret.Hosts,
		HeaderFields:          secret.HeaderFields,
		Placeholder:           placeholder,
		AllowAnyHostDangerous: false,
	}
}

// executeProjectSecret removes a project-scope secret through the project trust
// gate: the approval is extended by that entry before the write, and restored
// when the write fails, so the launcher's own change never needs re-approval.
// Without the extension the next run would gate the removal the launcher just
// made. C1's project half is a removal; the removal target is the structured
// env.secret.yaml the secret writer edits.
func executeProjectSecret(plan plannedWrite, opts ApplyOptions) error {
	envVar := plan.write.Secret().EnvVar
	restore, err := projecttrust.ApproveSecretWrite(opts.CheckoutSlug, envVar)
	if err != nil {
		return err
	}
	if writeErr := removeSecretSpec(plan.dir, envVar); writeErr != nil {
		restore()
		return writeErr
	}
	// The secret file is also a home: source in the same project: its recorded
	// raw-content input must match the bytes the removal just wrote.
	return projecttrust.RefreshSecretFileInput(opts.CheckoutSlug, plan.dir)
}

// executeProjectSetting writes or removes a project-scope config key through the
// project trust gate: the approval is extended before the write, and restored
// when the write fails, so the launcher's own change never needs re-approval.
func executeProjectSetting(dir string, setting *analyser.ConfigKeyWrite, opts ApplyOptions) error {
	keepLiteralNull := false
	if !setting.Remove {
		leavesNull, probeErr := viperconfig.SettingWriteLeavesNull(
			opts.Paths, opts.Slug, dir, setting.Key, setting.Value,
		)
		if probeErr != nil {
			return probeErr
		}
		keepLiteralNull = leavesNull
	}
	restore, err := projecttrust.ApproveSettingWrite(opts.CheckoutSlug, setting.Key, setting.Value, keepLiteralNull)
	if err != nil {
		return err
	}
	if writeErr := writeSetting(opts.Paths, opts.Slug, dir, setting); writeErr != nil {
		restore()
		return writeErr
	}
	return nil
}
