package frontend

import (
	"io/fs"
	"strings"
	"testing"
)

// TestTheEmbeddedFSServesAnIndex is the gate for SPEC §2.2 / item #12.
//
// The defect it guards is a MODULE-LOAD failure: `//go:embed build` on a missing
// directory means `go list ./...` returns ZERO packages, so every script that enumerates
// packages sees an empty set and `make generate` cannot bootstrap. A unit test cannot
// observe that directly — by the time a test runs, the module has loaded either way.
//
// So it asserts the property the fix provides, from inside a package that only compiles
// because the fix is in place:
//
//   - FS is non-nil and ROOTED, so a caller reads "index.html" rather than
//     "build/index.html". The old contract leaked the embed prefix into the API layer.
//   - the index is present and is either a real build or the self-explaining placeholder.
//     Nothing else is acceptable: those are the only two things this package serves.
func TestTheEmbeddedFSServesAnIndex(t *testing.T) {
	if FS == nil {
		t.Fatal("frontend.FS is nil; the server would serve nothing and say nothing")
	}

	index, err := fs.ReadFile(FS, "index.html")
	if err != nil {
		t.Fatalf("frontend.FS must be rooted so index.html is readable directly, got: %v", err)
	}
	if len(index) == 0 {
		t.Fatal("index.html is empty; the server would serve a blank page")
	}

	body := string(index)
	if body != PlaceholderIndex && !strings.Contains(body, "<html") && !strings.Contains(body, "<!doctype") {
		t.Fatalf("index.html is neither the placeholder nor an HTML document: %.80q", body)
	}
}

// TestBuiltAgreesWithWhatIsServed is what makes Built() worth having.
//
// Built() and the served FS come from the same embedded bytes, so they must never
// disagree. The state this rules out is the one that ships a server lying to its
// operator: a real build present, placeholder served, or the reverse.
func TestBuiltAgreesWithWhatIsServed(t *testing.T) {
	served, err := fs.ReadFile(FS, "index.html")
	if err != nil {
		t.Fatalf("reading the served index: %v", err)
	}

	servesPlaceholder := string(served) == PlaceholderIndex
	if Built() == servesPlaceholder {
		t.Fatalf("Built()=%v but the served index isPlaceholder=%v — Built must describe the bytes actually served",
			Built(), servesPlaceholder)
	}
}

// TestThePlaceholderExplainsItself guards the failure the placeholder exists to remove: a
// server that starts, serves 200, and shows an operator a blank page.
func TestThePlaceholderExplainsItself(t *testing.T) {
	for _, want := range []string{"not been built", "pnpm build"} {
		if !strings.Contains(PlaceholderIndex, want) {
			t.Errorf("PlaceholderIndex must mention %q so an operator can fix it; it does not", want)
		}
	}
}

// TestTheSentinelIsNotServed pins why the sentinel is dot-prefixed.
//
// It exists only to keep the `all:build` pattern satisfiable, so exposing it at any path
// under FS would be a new, undocumented route through the static file server.
func TestTheSentinelIsNotServed(t *testing.T) {
	for _, p := range []string{sentinelFile, ".stashbox-placeholder", "build/.stashbox-placeholder"} {
		if _, err := fs.Stat(FS, p); err == nil {
			t.Errorf("%s must not be reachable through FS; it exists only to satisfy the embed pattern", p)
		}
	}
}
