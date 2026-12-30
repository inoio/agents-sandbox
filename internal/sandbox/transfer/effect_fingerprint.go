package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// EffectFingerprint records a merged config effect without holding any of it:
// each object node's decoded key path maps to its canonical value, both as
// SHA-256 digests. An array is one node, so its order is part of its value. The
// write-back compares an agent's candidate against the effect the session
// started with, and a literal key in a host snippet never reaches the state
// directory the fingerprint is stored in.
type EffectFingerprint map[string]FingerprintEntry

// FingerprintEntry is one node's value digest. Fixed marks a path the policy's
// write-back compares, so a candidate that drops it is caught although the
// fingerprint holds no name to look it up by. Endpoint marks a provider
// endpoint member the policy does not compare, so its removal is caught too.
type FingerprintEntry struct {
	Value    string `json:"value"`
	Fixed    bool   `json:"fixed,omitempty"`
	Endpoint bool   `json:"endpoint,omitempty"`
	// Elements are the sorted digests of the elements of a list the policy
	// compares by element, so an added element is told from an unchanged one.
	Elements []string `json:"elements,omitempty"`
}

// NodeComparison is how a candidate node compares with the baseline's.
type NodeComparison int

const (
	// NodeEqual: both hold the node with one value, or neither holds it.
	NodeEqual NodeComparison = iota
	// NodeChanged: the baseline holds the node and the candidate's differs or
	// is missing.
	NodeChanged
	// NodeAbsent: the candidate holds a node the baseline lacks.
	NodeAbsent
)

// FingerprintEffect fingerprints document, the merged effect, marking the
// paths policy compares. A nil document, an effect nothing configured, holds
// nothing.
func FingerprintEffect(policy TransferPolicy, document *configdecode.TransferDocument) (EffectFingerprint, error) {
	fingerprint := EffectFingerprint{}
	if document == nil || document.Root == nil {
		return fingerprint, nil
	}
	return fingerprint, fingerprint.add(policy, nil, document.Root)
}

func (f EffectFingerprint) add(policy TransferPolicy, keyPath []string, node *configdecode.TransferValue) error {
	value, err := valueDigest(node)
	if err != nil {
		return err
	}
	fixed := comparedPath(policy, keyPath)
	f[pathDigest(keyPath)] = FingerprintEntry{
		Value: value, Fixed: fixed, Endpoint: !fixed && providerEndpointMember(keyPath, node),
		Elements: comparedElements(policy, keyPath, node),
	}
	// Only an object has members. The node's digest encoded every member below it, so none fails here.
	for _, member := range node.Members {
		_ = f.add(policy, append(slices.Clip(keyPath), member.Key), member.Value)
	}
	return nil
}

// providerEndpointMember reports whether keyPath is an endpoint member of an
// opencode2 provider entry or its options or settings table.
func providerEndpointMember(keyPath []string, node *configdecode.TransferValue) bool {
	if len(keyPath) == 0 {
		return false
	}
	if keyPath[0] != keyProvider && keyPath[0] != keyProviders {
		return false
	}
	entryMember := len(keyPath) == 3
	optionMember := len(keyPath) == 4 && (keyPath[2] == keyOptions || keyPath[2] == keySettings)
	if !entryMember && !optionMember {
		return false
	}
	return readback.EndpointHost(keyPath[len(keyPath)-1], node.Scalar) != ""
}

// comparedPath reports whether policy's write-back compares the path; the root
// is never compared as a whole.
func comparedPath(policy TransferPolicy, keyPath []string) bool {
	// gomutants:disable-next-line EXPRESSION_REMOVE,CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="no policy has a row that spells the root path, so Compare answers none for it"
	return len(keyPath) > 0 && policy.Compare(keyPath) != CompareNone && policy.Compare(keyPath) != CompareElements
}

// comparedElements are the element digests of a list the policy compares by
// element; nil for any other node.
func comparedElements(policy TransferPolicy, keyPath []string, node *configdecode.TransferValue) []string {
	if !comparesElements(policy.Compare(keyPath)) {
		return nil
	}
	return elementDigests(node)
}

// comparesElements reports whether mode compares a list by its elements.
func comparesElements(mode CompareMode) bool { return mode == CompareAppend || mode == CompareElements }

// elementDigests returns the sorted, distinct digests of an array's elements.
func elementDigests(node *configdecode.TransferValue) []string {
	var digests []string
	for _, element := range node.Elements {
		// An element was encoded with its array, so it encodes alone.
		value, _ := valueDigest(element)
		digests = append(digests, value)
	}
	slices.Sort(digests)
	return slices.Compact(digests)
}

// Equal reports whether both fingerprints record the same nodes.
func (f EffectFingerprint) Equal(other EffectFingerprint) bool {
	return maps.EqualFunc(f, other, func(entry, otherEntry FingerprintEntry) bool {
		return entry.Value == otherEntry.Value && entry.Fixed == otherEntry.Fixed &&
			entry.Endpoint == otherEntry.Endpoint && slices.Equal(entry.Elements, otherEntry.Elements)
	})
}

// HeldPaths returns the path digest of each node of document the user patterns
// cover, sorted: the paths the write-back must still find. The fingerprint holds
// no names, so a leaf removed below a subtree pattern is told only by these.
func HeldPaths(document *configdecode.TransferDocument, patterns []keypattern.Pattern) []string {
	if document == nil {
		return nil
	}
	set := keypattern.NewSet(patterns)
	held := map[string]bool{}
	var walk func(keyPath []string, node *configdecode.TransferValue)
	walk = func(keyPath []string, node *configdecode.TransferValue) {
		for _, member := range node.Members {
			memberPath := append(slices.Clip(keyPath), member.Key)
			container := member.Value.Kind == configdecode.TransferObject ||
				member.Value.Kind == configdecode.TransferArray
			if set.Match(memberPath, container) {
				held[pathDigest(memberPath)] = true
			}
			walk(memberPath, member.Value)
		}
	}
	walk(nil, document.Root)
	return slices.Sorted(maps.Keys(held))
}

// lacksHeld reports whether a digest of held is missing from present.
func lacksHeld(held []string, present map[string]bool) bool {
	return slices.ContainsFunc(held, func(digest string) bool { return !present[digest] })
}

// lacksFixed reports whether the baseline holds a path marked fixed that
// present, a set of path digests, lacks.
func (f EffectFingerprint) lacksFixed(present map[string]bool) bool {
	for path, entry := range f {
		if entry.Fixed && !present[path] {
			return true
		}
	}
	return false
}

// Holds reports whether the baseline holds a node at keyPath.
func (f EffectFingerprint) Holds(keyPath []string) bool {
	_, held := f[pathDigest(keyPath)]
	return held
}

// MissingEndpoint reports whether document lacks an endpoint member the
// baseline recorded.
func (f EffectFingerprint) MissingEndpoint(document *configdecode.TransferDocument) bool {
	var root *configdecode.TransferValue
	if document != nil {
		root = document.Root
	}
	present := map[string]bool{}
	indexDocumentPaths(nil, root, present)
	for path, entry := range f {
		if entry.Endpoint && !present[path] {
			return true
		}
	}
	return false
}

func indexDocumentPaths(keyPath []string, node *configdecode.TransferValue, present map[string]bool) {
	if node == nil {
		return
	}
	present[pathDigest(keyPath)] = true
	for _, member := range node.Members {
		indexDocumentPaths(append(slices.Clip(keyPath), member.Key), member.Value, present)
	}
}

// Compare compares the candidate's node at keyPath, nil when the candidate
// lacks it, with the baseline's.
func (f EffectFingerprint) Compare(keyPath []string, node *configdecode.TransferValue) (NodeComparison, error) {
	baseline, held := f[pathDigest(keyPath)]
	switch {
	case node == nil && held:
		return NodeChanged, nil
	case node == nil:
		return NodeEqual, nil // gomutants:disable RETURN_ZERO reason="NodeEqual is the zero NodeComparison"
	case !held:
		return NodeAbsent, nil
	}
	candidate, err := valueDigest(node)
	if err != nil {
		return NodeChanged, err
	}
	if candidate != baseline.Value {
		return NodeChanged, nil
	}
	return NodeEqual, nil // gomutants:disable RETURN_ZERO reason="NodeEqual is the zero NodeComparison"
}

// pathDigest hashes a decoded key path through its JSON encoding, which keeps
// "a.b" and ["a", "b"] apart.
func pathDigest(keyPath []string) string {
	if keyPath == nil {
		keyPath = []string{}
	}
	encoded, _ := json.Marshal(keyPath) // a []string always encodes
	return digest(encoded)
}

// valueDigest hashes a node's canonical JSON encoding, member order included.
func valueDigest(node *configdecode.TransferValue) (string, error) {
	encoded, err := configdecode.Encode(&configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: node})
	if err != nil {
		return "", fmt.Errorf("fingerprint a config node: %w", err)
	}
	return digest(encoded), nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
