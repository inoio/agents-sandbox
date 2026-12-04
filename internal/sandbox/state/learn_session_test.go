package state

import (
	"strings"
	"testing"
)

func TestLearnSessionDroppedFromYAMLWhenAbsent(t *testing.T) {
	data, err := marshalHomeState(
		versionedDocument[HomeState]{Schema: HomeStateSchema, Document: HomeState{HomeVolume: "vol"}},
	)
	if err != nil {
		t.Fatalf("marshalHomeState: %v", err)
	}
	if strings.Contains(string(data), "learn:") {
		t.Fatalf("an absent learn session should omit learn:\n%s", data)
	}
}
