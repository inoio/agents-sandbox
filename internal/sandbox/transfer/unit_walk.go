package transfer

import (
	"path"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// UnitWalkRequest is a harness's config unit to walk through the strict
// boundary: the seed's host files and the write-back's session files alike.
type UnitWalkRequest struct {
	Policy    TransferPolicy
	Direction Direction
	Files     []UnitFile
	// Shared carries the inputs every member's walk has in common (the user
	// patterns and the declarations). WalkUnit sets Path, Content,
	// Policy, Direction and UnitDocuments itself.
	Shared TransferRequest
	// Adjust, when set, adjusts the request of the member at index in Files, such as the entries the
	// seed leaves out of that file.
	Adjust func(index int, request *TransferRequest)
	// LeftOut are the settings the user switched off, per file path
	// (ImportReview.LeftOutPaths). They leave every file before any member's
	// reference is resolved.
	//exhaustruct:optional
	LeftOut map[string][][]string
}

// WalkedMember is one member's outcome, at its index in the request's Files.
type WalkedMember struct {
	File UnitFile
	// Copied is false for a member the transfer never installs.
	Copied bool
	// Result is a copied member's walk.
	Result TransferResult
	// Document is the parsed document of an uncopied member that passed.
	Document *configdecode.TransferDocument
	// Refusal is why an uncopied member refuses the unit; a copied member's
	// refusals are in Result.
	Refusal *UnitRefusal
}

// Refusals lists every refusal of the member, by its file.
func (member WalkedMember) Refusals() []UnitRefusal {
	if member.Refusal != nil {
		return []UnitRefusal{*member.Refusal}
	}
	refusals := make([]UnitRefusal, 0, len(member.Result.Refusals))
	for _, refusal := range member.Result.Refusals {
		refusals = append(refusals, UnitRefusal{File: member.File.Path, Refusal: refusal})
	}
	return refusals
}

// UnitWalk is a unit's members walked in the order of the request.
type UnitWalk struct {
	Members []WalkedMember
	// policy renders the names of a residue refusal.
	//exhaustruct:optional
	policy TransferPolicy
}

// WalkUnit walks every member the same way for the seed and the write-back:
// each copied member through Transfer with the other members' documents in
// view, each uncopied member parsed and checked to hold no path the write-back
// compares.
func WalkUnit(req UnitWalkRequest) UnitWalk {
	documents := make([]*configdecode.TransferDocument, len(req.Files))
	for index, file := range req.Files {
		if req.Policy.FileSupported(file.Path) {
			// A member that does not parse refuses on its own walk and
			// declares nothing for the others.
			documents[index], _ = parseUnitDocument(file)
			if documents[index] != nil {
				removeSettings(documents[index], req.LeftOut[file.Path])
			}
		}
	}
	walk := UnitWalk{Members: nil, policy: req.Policy}
	for index, file := range req.Files {
		member := WalkedMember{
			File: file, Copied: false, Result: emptyResult(), Document: nil, Refusal: nil,
		}
		if !req.Policy.FileSupported(file.Path) {
			member.Document, member.Refusal = checkUncopiedMember(req, file)
			walk.Members = append(walk.Members, member)
			continue
		}
		request := req.Shared
		request.Path, request.Content = file.Path, file.Content
		request.Policy, request.Direction = req.Policy, req.Direction
		request.UnitDocuments = documentsBesides(documents, index)
		request.LeftOut = req.LeftOut[file.Path]
		if req.Adjust != nil {
			req.Adjust(index, &request)
		}
		member.Copied = true
		member.Result = Transfer(request)
		walk.Members = append(walk.Members, member)
	}
	return walk
}

// emptyResult is a walk's result before any walk ran.
func emptyResult() TransferResult {
	//exhaustruct:ignore // no walk ran, so every field is empty
	return TransferResult{}
}

// documentsBesides returns the parsed documents other than the one at index.
func documentsBesides(documents []*configdecode.TransferDocument, index int) []*configdecode.TransferDocument {
	var others []*configdecode.TransferDocument
	for other, document := range documents {
		if other != index && document != nil {
			others = append(others, document)
		}
	}
	return others
}

// parseUnitDocument parses a member the way every unit check reads it: a known
// format, a parse that holds, and an object at the root.
func parseUnitDocument(file UnitFile) (*configdecode.TransferDocument, *UnitRefusal) {
	format, known := configdecode.FormatFor(path.Base(file.Path))
	if !known {
		return nil, &UnitRefusal{File: file.Path, Refusal: FileRefusal(ReasonUnsupportedFile)}
	}
	document, err := configdecode.ParseTransfer(format, file.Content, readback.MaxHashedBytes)
	if err != nil {
		return nil, &UnitRefusal{File: file.Path, Refusal: parseRefusal(err)}
	}
	if document.Root.Kind != configdecode.TransferObject {
		return nil, &UnitRefusal{File: file.Path, Refusal: FileRefusal(ReasonValueOutsideDomain)}
	}
	return document, nil
}

// checkUncopiedMember returns an uncopied member's document, or why it refuses
// the unit: a path the write-back compares would apply beside the managed
// config.
func checkUncopiedMember(req UnitWalkRequest, file UnitFile) (*configdecode.TransferDocument, *UnitRefusal) {
	document, refusal := parseUnitDocument(file)
	if refusal != nil {
		return nil, refusal
	}
	if HoldsComparedPath(req.Policy, document.Root, nil) {
		return nil, &UnitRefusal{File: file.Path, Refusal: FileRefusal(ReasonUnsupportedFile)}
	}
	return document, nil
}

// Copied returns the members the transfer copies.
func (walk UnitWalk) Copied() []WalkedMember {
	var copied []WalkedMember
	for _, member := range walk.Members {
		if member.Copied {
			copied = append(copied, member)
		}
	}
	return copied
}

// Documents returns every member's original document, uncopied members
// included, for the checks a setting split across members needs.
func (walk UnitWalk) Documents() []UnitDocument {
	var documents []UnitDocument
	for _, member := range walk.Members {
		document := member.Document
		if member.Copied {
			document = member.Result.Original
		}
		if document != nil {
			documents = append(documents, UnitDocument{File: member.File.Path, Document: document})
		}
	}
	return documents
}

// Originals returns the copied members' original documents.
func (walk UnitWalk) Originals() []UnitDocument {
	var documents []UnitDocument
	for _, member := range walk.Copied() {
		documents = append(documents, UnitDocument{File: member.File.Path, Document: member.Result.Original})
	}
	return documents
}

// Installed returns the copied members' installed documents.
func (walk UnitWalk) Installed() []UnitDocument {
	var documents []UnitDocument
	for _, member := range walk.Copied() {
		documents = append(documents, UnitDocument{File: member.File.Path, Document: member.Result.Installed})
	}
	return documents
}

// Residue refuses the unit when a literal one member's walk replaced, or what
// may be a credential of a setting it removed or of a checked-only member, still
// appears in a member's installed document: each walk checks only what it
// replaced itself. The refusal names the colliding setting and the credential's
// source without printing the literal. The check reads decoded values, so an
// escaped character does not hide the literal.
func (walk UnitWalk) Residue() *UnitRefusal {
	sources := walk.residueSources()
	nameCredentials := walk.residueNameCredentials(sources)
	policy := walk.policy
	plainText := walk.providerNameValues()
	for _, source := range sources {
		if plainText[source.value] {
			continue
		}
		for _, member := range walk.Copied() {
			if member.Result.Installed == nil {
				continue
			}
			occurrence, found := firstCollision(member.Result.Installed.Root, source.value, nil)
			if !found {
				continue
			}
			refusal := FileRefusal(ReasonExcludedPath)
			refusal.Location = renderCollisionPath(policy, nameCredentials, occurrence.path)
			refusal.Collision = &Collision{
				Member:     occurrence.member,
				SourceFile: source.file,
				SourcePath: renderCollisionPath(policy, nameCredentials, source.path),
			}
			return &UnitRefusal{File: member.File.Path, Refusal: refusal}
		}
	}
	return nil
}

// residueSources are the credentials and possible credentials Residue looks
// for, with their source file and key path.
func (walk UnitWalk) residueSources() []locatedCredential {
	sources := walk.checkedOnlyLocatedCredentials()
	for _, member := range walk.Copied() {
		for _, credential := range member.Result.removedCredentials {
			sources = append(sources, locatedCredential{
				file: member.File.Path, path: credential.path, value: credential.value,
			})
		}
		for _, credential := range member.Result.Credentials {
			sources = append(sources, locatedCredential{
				file: member.File.Path, path: credential.Path, value: credential.Value,
				provider: credential.Provider,
			})
		}
	}
	return sources
}

// providerNameValues are the credential literals equal to their provider's
// name: they stay in the config as plain text wherever else they occur.
func (walk UnitWalk) providerNameValues() map[string]bool {
	values := map[string]bool{}
	for _, member := range walk.Copied() {
		for _, credential := range member.Result.Credentials {
			if credential.Provider != "" && credential.Value == credential.Provider {
				values[credential.Value] = true
			}
		}
	}
	return values
}

// residueNameCredentials are the values that may hide a name in a residue
// refusal, from the sources and from every member's document.
func (walk UnitWalk) residueNameCredentials(sources []locatedCredential) []string {
	credentials := credentialValues(sources)
	for _, member := range walk.Members {
		document := member.Document
		if member.Copied {
			document = member.Result.Original
		}
		if document != nil {
			credentials = append(credentials, documentCredentials(document)...)
		}
	}
	return credentials
}

// checkedOnlyCredentials are the possible credentials of the members that are
// checked but never installed.
func (walk UnitWalk) checkedOnlyCredentials() []string {
	return credentialValues(walk.checkedOnlyLocatedCredentials())
}

// checkedOnlyLocatedCredentials are the possible credentials of the members
// that are checked but never installed, with their file and key path.
func (walk UnitWalk) checkedOnlyLocatedCredentials() []locatedCredential {
	var found []locatedCredential
	for _, member := range walk.Members {
		if member.Document != nil {
			found = append(found, locatedDocumentCredentials(member.File.Path, member.Document)...)
		}
	}
	return found
}
