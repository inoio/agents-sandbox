package docslink

import "testing"

func TestPageURLComposesPage(t *testing.T) {
	got := PageURL("recipes/bare-worktrees")
	want := BaseURL + "/recipes/bare-worktrees.html"
	if got != want {
		t.Errorf("PageURL() = %q, want %q", got, want)
	}
}

func TestSectionURLComposesPageAndAnchor(t *testing.T) {
	got := SectionURL("troubleshooting", "container-engine-not-running")
	want := BaseURL + "/troubleshooting.html#container-engine-not-running"
	if got != want {
		t.Errorf("SectionURL() = %q, want %q", got, want)
	}
}

func TestSectionURLUsesTheGivenPage(t *testing.T) {
	got := SectionURL("runner-image", "the-base-image-contract")
	want := BaseURL + "/runner-image.html#the-base-image-contract"
	if got != want {
		t.Errorf("SectionURL() = %q, want %q", got, want)
	}
}
