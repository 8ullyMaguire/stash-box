package frontend

import (
	"embed"
	"io/fs"
)

// The compiled-in web UI, and a committed stand-in for it.
//
// `//go:embed build` on a missing directory is a MODULE-LOAD error, not a package
// compile error, so on a clean clone it did not merely fail the build: `go list ./...`
// returned ZERO packages, which made every script that enumerates packages see an empty
// set, and `make generate` could not bootstrap. SPEC §2.2 records this; item #12 is the fix.
//
// `all:` is load-bearing on both patterns and was measured, not guessed. Without it, a
// directory holding only a dot-prefixed file fails the pattern with "contains no
// embeddable files" — dotfiles are skipped for EMBEDDING but still counted for the
// pattern match. With it, the clone compiles.
//
// A build tag was the other candidate and is worse: a `//go:build`-tagged sibling
// compiles an empty FS, but the tag must then be passed on every build, test and codegen
// invocation forever, and the default case still fails. A tag moves the failure onto
// whoever forgets it.
var (
	//go:embed all:build
	builtFS embed.FS

	//go:embed all:placeholder
	placeholderFS embed.FS
)

// PlaceholderIndex is the committed stand-in for a built UI.
//
// It names the problem and the fix, because a blank page with no explanation is the
// failure mode this file exists to remove: an operator who has never run the frontend
// build otherwise sees a server that starts, serves 200, and shows nothing.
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

// sentinelFile keeps the `all:build` pattern satisfiable in a tree with no frontend build.
// It is dot-prefixed so it is never served as part of the UI, and `make ui` re-creates it
// only when it is missing, so it never coexists with a real index.html.
const sentinelFile = "build/.stashbox-placeholder"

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
// Counting files would call a half-built directory "built", and `index.html` is the file
// the server actually reads.
func Built() bool {
	_, err := builtFS.ReadFile("build/index.html")
	return err == nil
}

func init() {
	if sub, err := fs.Sub(builtFS, "build"); err == nil && Built() {
		FS = sub
		return
	}
	if sub, err := fs.Sub(placeholderFS, "placeholder"); err == nil {
		FS = sub
	}
}
