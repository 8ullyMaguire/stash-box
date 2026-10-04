package frontend

import (
	"embed"
	"io/fs"
	"path"
)

// The compiled-in web UI, and a committed stand-in for it.
//
// `//go:embed build` on a missing directory is a MODULE-LOAD error, not a package compile
// error, so on a clean clone it did not merely fail the build: `go list ./...` returned
// ZERO packages, which made every script that enumerates packages see an empty set, and
// `make generate` could not bootstrap. SPEC §2.2 records this; item #12 is the fix.
//
// `all:` on both patterns is load-bearing and was measured, not guessed. Without it a
// directory holding only a dot-prefixed file fails with "contains no embeddable files":
// dotfiles are skipped for EMBEDDING but still counted for the pattern match. With it the
// clone compiles -- and the sentinel becomes part of the embedded set, which is why it is
// filtered out of the served filesystem below rather than assumed absent.
//
// A build tag was the other candidate and is worse: a `//go:build`-tagged sibling compiles
// an empty FS, but the tag must then be passed on every build, test and codegen invocation
// forever, and the default case still fails. A tag moves the failure onto whoever forgets it.
var (
	//go:embed all:build
	builtFS embed.FS

	//go:embed all:placeholder
	placeholderFS embed.FS
)

// PlaceholderIndex is the committed stand-in for a built UI.
//
// It names the problem and the fix, because a blank page with no explanation is the failure
// mode this file exists to remove: an operator who has never run the frontend build
// otherwise sees a server that starts, serves 200, and shows nothing.
const PlaceholderIndex = `<!doctype html>
<html lang="en">
  <meta charset="utf-8">
  <title>stash-box &#8212; UI not built</title>
  <body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;line-height:1.5">
    <h1>The web UI has not been built</h1>
    <p>This binary was compiled without the frontend. The GraphQL API is fully
       available at <a href="/graphql">/graphql</a>, and login is at
       <a href="/login">/login</a>.</p>
    <p>To serve the real interface, build it and rebuild:</p>
    <pre>cd frontend &amp;&amp; pnpm install &amp;&amp; pnpm build</pre>
  </body>
</html>
`

const (
	// sentinelFile keeps the `all:build` pattern satisfiable in a tree with no frontend
	// build. git cannot track an empty directory, so build/ has to arrive with a file in
	// it; this is that file. vite empties the directory on every run -- including
	// dotfiles, measured twice -- so the `ui` target in the Makefile copies it back.
	sentinelFile = "build/.stashbox-placeholder"

	// sentinelName is sentinelFile's base name. Within the SERVED tree the sentinel is at
	// the root, because the served filesystem is already rooted at build/.
	sentinelName = ".stashbox-placeholder"
)

// FS is what the server serves: the real build when one was compiled in, and the
// placeholder when one was not.
//
// It is an fs.FS rather than an embed.FS because that fallback is now possible, so the
// routing layer must not assume the bytes came from a compiler.
var FS fs.FS

// Built reports whether the compiled-in UI is a real build rather than the placeholder.
//
// It reads the INDEX rather than counting files: a real build is identified by having an
// index.html, which is the one thing a build always emits and the placeholder never does.
// Counting files would call a half-built directory "built", and index.html is the file the
// server actually reads.
func Built() bool {
	_, ok := selectUI(builtFS)
	return ok
}

// withoutSentinel hides the embed sentinel from the served tree.
//
// A wrapper rather than a filtered copy: the build is megabytes, and copying it to strip
// one file would double the size of every binary. The wrapper denies exactly one path and
// passes everything else through untouched.
type withoutSentinel struct{ fs.FS }

func (w withoutSentinel) Open(name string) (fs.File, error) {
	if path.Base(name) == sentinelName {
		return nil, fs.ErrNotExist
	}
	return w.FS.Open(name)
}

// dirLister is the optional interface an fs.FS may implement for directory listings.
// It is asserted rather than assumed: the plain fs.FS interface has no ReadDir, and
// http.FileServer uses one only when the wrapped FS offers it. Dropping the method
// therefore degrades that one path to a 404 rather than breaking the build, which is why
// the filter has to work through an assertion.
type dirLister interface {
	ReadDir(name string) ([]fs.DirEntry, error)
}

func (w withoutSentinel) ReadDir(name string) ([]fs.DirEntry, error) {
	dl, ok := w.FS.(dirLister)
	if !ok {
		return nil, fs.ErrNotExist
	}
	entries, err := dl.ReadDir(name)
	if err != nil {
		return nil, err
	}
	kept := entries[:0]
	for _, e := range entries {
		if e.Name() == sentinelName {
			continue
		}
		kept = append(kept, e)
	}
	return kept, nil
}

// selectUI decides which filesystem to serve from an arbitrary built tree.
//
// The parameter is fs.FS rather than embed.FS for the same reason it is a function at all:
// only fs.FS can be handed a testing/fstest.MapFS, so only fs.FS makes both answers
// reachable from a test without needing two real builds.
//
// It is a function rather than inline init() so BOTH branches are reachable from a test.
// With the choice buried in init(), every test in this package runs in whatever state the
// developer's tree happens to be in — measured: a mutant hardcoding this to `true`
// SURVIVED, because the tree had a real build and the placeholder branch was never taken.
func selectUI(built fs.FS) (fs.FS, bool) {
	if _, err := fs.Stat(built, "build/index.html"); err != nil {
		return nil, false
	}
	sub, err := fs.Sub(built, "build")
	if err != nil {
		return nil, false
	}
	return withoutSentinel{sub}, true
}

func init() {
	if ui, ok := selectUI(builtFS); ok {
		FS = ui
		return
	}
	if sub, err := fs.Sub(placeholderFS, "placeholder"); err == nil {
		FS = withoutSentinel{sub}
	}
}
