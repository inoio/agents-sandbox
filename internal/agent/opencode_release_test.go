package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
)

// overrideReleasesURL swaps opencodeGitHubReleasesURL for the duration of a
// test. It returns a restore func.
func overrideReleasesURL(url string) func() {
	orig := opencodeGitHubReleasesURL
	opencodeGitHubReleasesURL = url
	return func() { opencodeGitHubReleasesURL = orig }
}

// releasePages serves a list-of-releases response per page number, keyed by the
// request's page query parameter.
func releasePages(t *testing.T, pages map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, ok := pages[r.URL.Query().Get("page")]
		if !ok {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLatestVersionSelectsNewestStableV1(t *testing.T) {
	var accept, userAgent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept")
		userAgent = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"tag_name":"v2.4.4"},
			{"tag_name":"v1.21.0","draft":true},
			{"tag_name":"v1.20.0-beta.1","prerelease":true},
			{"tag_name":"v1.20.0-beta.2"},
			{"tag_name":"v1.not-semver"},
			{"tag_name":"process-daemon-v0.6.0"},
			{"tag_name":"v1.19.6"},
			{"tag_name":"v1.19.5"}
		]`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(overrideReleasesURL(srv.URL))

	got, err := latestOpenCodeVersion(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.19.6" {
		t.Errorf("LatestVersion() = %q, want %q", got, "1.19.6")
	}
	if accept != "application/json" {
		t.Errorf("Accept header = %q, want application/json", accept)
	}
	if userAgent != "agents-sandbox" {
		t.Errorf("User-Agent header = %q, want agents-sandbox", userAgent)
	}
}

func TestLatestVersionPagesToFindV1(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		w.Header().Set("Content-Type", "application/json")
		switch page {
		case "1":
			_, _ = w.Write([]byte(`[{"tag_name":"v2.4.4"},{"tag_name":"v2.4.3"}]`))
		case "2":
			_, _ = w.Write([]byte(`[{"tag_name":"v1.19.6"}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(overrideReleasesURL(srv.URL))

	got, err := latestOpenCodeVersion(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.19.6" {
		t.Errorf("LatestVersion() = %q, want %q", got, "1.19.6")
	}
	if want := []string{"1", "2"}; fmt.Sprint(pages) != fmt.Sprint(want) {
		t.Errorf("scanned pages = %v, want %v", pages, want)
	}
}

func TestLatestVersionStableOrderingIgnoresPrereleases(t *testing.T) {
	srv := releasePages(t, map[string]string{
		"1": `[
			{"tag_name":"v2.4.4"},
			{"tag_name":"v1.20.0-beta.1","prerelease":true},
			{"tag_name":"v1.19.6-beta.1","prerelease":true},
			{"tag_name":"v1.19.6"}
		]`,
	})
	t.Cleanup(overrideReleasesURL(srv.URL))

	got, err := latestOpenCodeVersion(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.19.6" {
		t.Errorf("LatestVersion() = %q, want %q", got, "1.19.6")
	}
}

func TestLatestVersionReportsNoStableV1(t *testing.T) {
	srv := releasePages(t, map[string]string{
		"1": `[{"tag_name":"v2.4.4"}]`,
	})
	t.Cleanup(overrideReleasesURL(srv.URL))

	_, err := latestOpenCodeVersion(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no stable 1.x release") {
		t.Fatalf("error = %v, want a no-stable-v1 error", err)
	}
}

func TestLatestVersionFindsV1OnTheLastScannedPage(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		w.Header().Set("Content-Type", "application/json")
		if page == "10" {
			_, _ = w.Write([]byte(`[{"tag_name":"v1.19.6"}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"tag_name":"v2.4.4"}]`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(overrideReleasesURL(srv.URL))

	got, err := latestOpenCodeVersion(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "1.19.6" {
		t.Errorf("LatestVersion() = %q, want %q", got, "1.19.6")
	}
	if len(pages) != 10 {
		t.Errorf("scanned %d pages, want 10 (the release page bound)", len(pages))
	}
}

func TestLatestVersionStopsAtAnEmptyPage(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages = append(pages, r.URL.Query().Get("page"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(overrideReleasesURL(srv.URL))

	if _, err := latestOpenCodeVersion(context.Background()); err == nil {
		t.Fatal("expected an error when no 1.x release is published")
	}
	if want := []string{"1"}; fmt.Sprint(pages) != fmt.Sprint(want) {
		t.Errorf("scanned pages = %v, want %v", pages, want)
	}
}

func TestLatestVersionScansAtMostThePageBound(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages = append(pages, r.URL.Query().Get("page"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tag_name":"v2.4.4"}]`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(overrideReleasesURL(srv.URL))

	if _, err := latestOpenCodeVersion(context.Background()); err == nil {
		t.Fatal("expected an error when only 2.x releases are published")
	}
	if len(pages) != 10 {
		t.Errorf("scanned %d pages, want the 10-page bound", len(pages))
	}
}

func TestOpencodeReleasesPageURL(t *testing.T) {
	tests := []struct {
		name string
		base string
		page int
		want string
	}{
		{
			name: "no query",
			base: "https://api.github.com/releases",
			page: 2,
			want: "https://api.github.com/releases?page=2",
		},
		{
			name: "existing query",
			base: "https://api.github.com/releases?per_page=100",
			page: 3,
			want: "https://api.github.com/releases?per_page=100&page=3",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := opencodeReleasesPageURL(tc.base, tc.page); got != tc.want {
				t.Errorf("opencodeReleasesPageURL(%q, %d) = %q, want %q", tc.base, tc.page, got, tc.want)
			}
		})
	}
}

func TestLatestVersionPropagatesRequestError(t *testing.T) {
	t.Cleanup(overrideReleasesURL("http://127.0.0.1:1"))

	_, err := latestOpenCodeVersion(context.Background())
	if _, ok := errors.AsType[*url.Error](err); !ok {
		t.Fatalf("error %v does not wrap the transport cause", err)
	}
}

func TestLatestVersionBuildRequestError(t *testing.T) {
	t.Cleanup(overrideReleasesURL("://bad"))

	_, err := latestOpenCodeVersion(context.Background())
	if _, ok := errors.AsType[*url.Error](err); !ok {
		t.Fatalf("error %v does not wrap the request-building cause", err)
	}
}

func TestLatestVersionNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(overrideReleasesURL(srv.URL))

	_, err := latestOpenCodeVersion(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unexpected status") {
		t.Fatalf("error = %v, want an unexpected-status error", err)
	}
}

func TestLatestVersionDecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(overrideReleasesURL(srv.URL))

	_, err := latestOpenCodeVersion(context.Background())
	if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
		t.Fatalf("error %v does not wrap the *json.SyntaxError cause", err)
	}
}

func TestNewerThan(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want bool
	}{
		{name: "newer", a: "1.1.0", b: "1.0.0", want: true},
		{name: "older", a: "1.0.0", b: "1.1.0", want: false},
		{name: "equal", a: "1.0.0", b: "1.0.0", want: false},
		{name: "v-prefix a", a: "v1.1.0", b: "1.0.0", want: true},
		{name: "v-prefix b", a: "1.1.0", b: "v1.0.0", want: true},
		{name: "prerelease not newer", a: "1.0.0-beta.1", b: "1.0.0", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := newerOpenCodeThan(tc.a, tc.b)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("NewerThan(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestNewerThanInvalidVersion(t *testing.T) {
	for _, pair := range [][2]string{{"not-a-version", "1.0.0"}, {"1.0.0", "not-a-version"}} {
		newer, err := newerOpenCodeThan(pair[0], pair[1])
		if newer {
			t.Errorf("newerOpenCodeThan(%q, %q) = true on a parse error, want false", pair[0], pair[1])
		}
		if !errors.Is(err, semver.ErrInvalidSemVer) {
			t.Fatalf("error %v does not wrap semver.ErrInvalidSemVer", err)
		}
	}
}
