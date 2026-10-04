package frontend

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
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

// TestSelectUIChoosesThePlaceholderWhenThereIsNoBuild is the test whose absence let a
// mutant survive.
//
// selectUI is the whole decision, so both of its answers have to be observed. A tree with
// a real index.html serves that build; a tree holding only the sentinel does not, and must
// fall through to the placeholder rather than serving a directory with no index in it.
//
// The sentinel is what makes a dotfile-only build directory legal, so the "no build" case
// is built here rather than assumed: it is exactly the shape a clean clone is in.
func TestSelectUIChoosesThePlaceholderWhenThereIsNoBuild(t *testing.T) {
	onlySentinel := fstest.MapFS{
		"build/" + sentinelName: &fstest.MapFile{Data: []byte("sentinel")},
	}

	if ui, ok := selectUI(onlySentinel); ok {
		index, _ := fs.ReadFile(ui, "index.html")
		t.Fatalf("a tree with no index.html must not be selected as the UI (Built()=true); it served %.60q", string(index))
	}
}

// TestSelectUIChoosesARealBuildWhenThereIsOne is the other half, and it is the half that
// was previously untested: every test ran against the developer's tree, so "always true"
// and "correct" were indistinguishable.
func TestSelectUIChoosesARealBuildWhenThereIsOne(t *testing.T) {
	withBuild := fstest.MapFS{
		"build/index.html":  &fstest.MapFile{Data: []byte("<!doctype html><html></html>")},
		"build/assets/a.js": &fstest.MapFile{Data: []byte("console.log(1)")},
	}

	ui, ok := selectUI(withBuild)
	if !ok {
		t.Fatal("a tree with build/index.html must be selected as the UI")
	}
	index, err := fs.ReadFile(ui, "index.html")
	if err != nil {
		t.Fatalf("the selected UI must be ROOTED at build/, so index.html reads directly: %v", err)
	}
	if !strings.Contains(string(index), "<html") {
		t.Fatalf("expected the real index, got %.60q", string(index))
	}
	if _, err := fs.ReadFile(ui, "assets/a.js"); err != nil {
		t.Fatalf("assets must be readable under the served root: %v", err)
	}
}

// TestSelectUIRejectsATreeWithNoBuildDirectory covers the case that actually broke the
// module on a clean clone: `build/` absent altogether.
func TestSelectUIRejectsATreeWithNoBuildDirectory(t *testing.T) {
	if _, ok := selectUI(fstest.MapFS{}); ok {
		t.Fatal("an empty tree must not be selected as the UI")
	}
	if _, ok := selectUI(fstest.MapFS{"placeholder/index.html": &fstest.MapFile{Data: []byte("x")}}); ok {
		t.Fatal("a tree whose build/ is missing must not be selected as the UI")
	}
}

// TestTheCommittedPlaceholderFileMatchesTheConstant removes a real duplication hazard.
//
// The placeholder is defined twice on disk: as a Go constant and as the file that
// `//go:embed all:placeholder` reads. The fallback serves the FILE, and
// TestBuiltAgreesWithWhatIsServed compares against the CONSTANT, so a mismatch is not a
// cosmetic difference — Built() starts disagreeing with what is served, in exactly the
// clone this whole change exists to serve. Found by running the suite in a fresh clone,
// where it failed with Built()=false and a non-placeholder index.
//
// The constant is the definition and the file is generated from it; this test is what
// keeps them from drifting.
func TestTheCommittedPlaceholderFileMatchesTheConstant(t *testing.T) {
	onDisk, err := fs.ReadFile(placeholderFS, "placeholder/index.html")
	if err != nil {
		t.Fatalf("the committed placeholder is what a clone serves; it must be readable: %v", err)
	}
	if string(onDisk) != PlaceholderIndex {
		t.Errorf("frontend/placeholder/index.html has drifted from PlaceholderIndex in embed.go\n file: %d bytes, constant: %d bytes\n the constant is the definition; regenerate the file from it",
			len(onDisk), len(PlaceholderIndex))
	}
}
