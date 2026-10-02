package directory

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// THE PRIVACY PROPERTY, asserted as an ABSENCE.
//
// SPEC §7.25.7: "the client downloads instances' published taste profiles and computes similarity
// LOCALLY, so the user's taste is never sent to anyone to obtain a match -- and the server has no
// endpoint that accepts raw quiz answers".
//
// TestTheServerHasNoEndpointThatAcceptsRawQuizAnswers is the name the spec gives this test.
//
// WHY A SOURCE SCAN RATHER THAN A BEHAVIOURAL ONE. The property is that an endpoint does not
// EXIST. There is no request to send and no response to assert on -- you cannot call the absence
// of something. So the test reads the source: the GraphQL schema and the service surface, and
// fails if anything looks like it accepts quiz answers.
//
// WHAT IT WOULD CATCH, concretely:
//   - a `QuizAnswer`/`RawQuiz`/`FingerprintSubmission` type or input in the schema;
//   - any mutation taking a per-user taste vector or a list of quiz answers;
//   - a Go method whose name and parameters together read as "here is a user's taste, store it".
//
// WHAT IT DELIBERATELY ALLOWS: `Compute` and `Publish` take an INSTANCE-WIDE aggregate profile.
// That is the whole design — a published profile is a population statistic, and §7.25.8 says only
// anonymised aggregates leave an instance. Refusing those would forbid the feature rather than
// protect the user, so the test distinguishes the two by whether the input is a single user's
// answers or an instance's aggregate.

// quizAnswerish matches an identifier that would name a per-user taste submission.
//
// Deliberately broad on the vocabulary and narrow on the SHAPE: `quiz|answer|preference|personality`
// for the thing being submitted, and it must look like a user-scoped input rather than a computed
// aggregate.
// SCOPED DELIBERATELY. My first version included `fingerprint(submission|...)` and matched
// `input FingerprintSubmission` in scene.graphql -- which is §7.24's EXISTING content-fingerprint
// feature (submitting a file's hash so the instance recognises a file it already has), not a taste
// fingerprint at all.
//
// "Fingerprint" is too weak a signal in this codebase because the word is already taken by a
// different, legitimate feature. So the taste sense has to be spelled: `taste` alongside it.
//
// THE LEADING \b IS THE BUG, and it cost two wrong diagnoses to find. \b asserts a
// boundary between a word and a NON-WORD character. In `submitQuizAnswers` the character
// before `Quiz` is `t` -- also a word character -- so there is no boundary and the
// alternation cannot match. In `QuizAnswerInput` the character after `Quiz` is `A`, same
// problem at the other end.
//
// So the most obvious violation in the whole spec -- a mutation literally named
// `submitQuizAnswers(input: QuizAnswerInput!)` -- was INVISIBLE to the one test whose entire
// purpose is to notice it. A probe printing each pattern's verdict per line settled it; two
// rounds of reasoning about which gate was at fault were both wrong.
//
// `quiz` is matched as a BARE token with no boundaries, which is what camelCase needs and
// which costs no precision: `quiz` appears in none of the legitimate identifiers
// (SubmitEdit, postIdentificationQuery, recordVote, FingerprintSubmission, answerCount,
// mergePerformers, cropImage, createDraft). `answer` keeps a trailing boundary so
// `answerCount` and `answerId` do not match while `answers:` does.
var quizAnswerish = regexp.MustCompile(
	`(?i)quiz|(taste|quiz)fingerprint|personality\w*|\banswers?\b`)

// tasteMutationNamed matches a mutation whose NAME says it receives a taste payload.
//
// Deliberately excludes `post`, `record` and `submit` on their own: this repo already has
// `postIdentificationQuery`, `recordVote` and `submitEdit`, all of which are contributions the
// spec permits. What is forbidden is a mutation that takes a USER'S TASTE, so the alternatives are
// taste vocabulary only.
var tasteMutationNamed = regexp.MustCompile(
	`(?i)^\s*(submit|send|upload|record|set)?(taste|quiz|personality)\w*\s*\(`)

// declaresSomething reports whether a line DECLARES an endpoint-ish thing.
//
// Written for GraphQL field syntax, which is `name(args): ReturnType`, plus Go method
// declarations. The three patterns I started with missed the GraphQL form entirely -- a field line
// has no `type `, and its argument list says `input:` rather than `input `.
//
// The argument-list test is deliberately loose (`name(` with a closing paren on the same line):
// a violation may be in the field NAME, in an argument TYPE, or in an argument NAME, and
// distinguishing those three is not worth the risk of missing one.
var declaresSomething = func(line string) bool {
	if regexp.MustCompile(`(?i)^(extend\s+)?(type|input|interface|enum|union|scalar)\b`).MatchString(line) {
		return true
	}
	if regexp.MustCompile(`(?i)^\s*func\s`).MatchString(line) {
		return true
	}
	// A field or mutation definition: an identifier followed by an argument list.
	return fieldDecl.MatchString(line)
}

// fieldDecl matches `name(args)` -- a GraphQL field or a Go call -- at the start of a trimmed line.
var fieldDecl = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*\(`)

func TestTheServerHasNoEndpointThatAcceptsRawQuizAnswers(t *testing.T) {
	root := repoRoot(t)

	// WALK, do not glob. `filepath.Glob` has no recursive `**`: it treats `**` as one `*`
	// within a single segment, so `graphql/schema/**/*.graphql` silently matched only ONE
	// directory level and the scan passed vacuously. Proven by mutation -- a `submitQuizAnswers`
	// mutation (the clearest §7.25.7 violation there is) left the test GREEN.
	//
	// WalkDir cannot under-match in that way, and the count assertion below turns "read nothing"
	// into a failure instead of a clean report.
	schemaFiles := graphqlFiles(t, root)
	svcFiles := goFiles(t, filepath.Join(root, "internal", "service", "directory"))

	require.NotEmpty(t, schemaFiles, "no schema files found -- a scan that reads nothing passes "+
		"vacuously, so an empty walk must fail rather than look like a clean result")
	require.NotEmpty(t, svcFiles, "no directory service files found")

	// A floor on how much was actually read. The repo has well over ten schema type files today;
	// this asserts the walk is RECURSIVE without pinning an exact count that every new type file
	// would break.
	require.GreaterOrEqualf(t, len(schemaFiles), 10,
		"only %d schema files read; the walk is not descending into graphql/schema/types", len(schemaFiles))

	for _, path := range append(schemaFiles, svcFiles...) {
		// The scanner's own file is excluded, and this is the only exclusion.
		//
		// privacy_test.go necessarily NAMES the vocabulary it searches for -- `quizAnswerish`,
		// `tasteMutationNamed`, the regex literals themselves -- so a scan that reads it reports
		// itself. A scanner that flags its own source is a scanner whose output cannot be trusted,
		// and the fix must NOT be to weaken the pattern: that pattern is what finally catches
		// `submitQuizAnswers`, after three earlier versions failed to.
		if filepath.Base(path) == "privacy_test.go" {
			continue
		}

		raw, err := os.ReadFile(path)
		require.NoErrorf(t, err, "reading %s", path)

		// Strip comments before scanning. The package doc in directory.go NAMES the privacy
		// property in prose -- "no endpoint anywhere in this package accepts raw quiz answers" --
		// and a scan that read comments would flag the very comment documenting the rule. That
		// false positive is not hypothetical: it is the first thing that happened when this test
		// was written.
		body := stripComments(string(raw), filepath.Ext(path))

		for i, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || !quizAnswerish.MatchString(trimmed) {
				continue
			}

			// A match is only REPORTED if the line declares something. Prose in a doc string is
			// stripped already; what is left is code.
			//
			// NOTE THE ORDER. My first version gated FIRST -- "only look at lines that look like a
			// declaration" -- using three patterns, and the line carrying the violation matched
			// NONE of them: a GraphQL field is `name(args): Type`, so
			// `submitQuizAnswers(input: QuizAnswerInput!): String!` has no `type `, no `input `
			// (the text is `input:`), and no leading Query/Mutation/func. The scan therefore skipped
			// precisely the line that mattered and reported clean. Proven by mutation: that
			// endpoint passed the test.
			//
			// Testing the vocabulary FIRST and the declaration shape SECOND cannot under-match,
			// because the expensive-but-complete step runs on every line.
			if !declaresSomething(trimmed) {
				continue
			}

			t.Errorf("%s:%d looks like an endpoint accepting quiz answers:\n\t%s\n\n"+
				"SPEC 7.25.7 requires that the user's taste is computed in the browser and "+
				"never sent to a server to obtain a match. An aggregate instance profile is "+
				"allowed (7.25.8); a per-user answer submission is not.",
				rel(t, root, path), i+1, trimmed)
		}
	}
}

// The aggregate path must EXIST, or this test is guarding a feature nobody built.
//
// A privacy test that passes because the whole surface is missing is a false pass, and it is the
// most likely way for this test to go wrong: someone deleting the feature turns it green.
func TestThePrivacyTestGuardsAFeatureThatActuallyExists(t *testing.T) {
	// The aggregate publish and compute surface, by name.
	assert.FileExists(t, filepath.Join(repoRoot(t), "internal", "service", "directory", "directory.go"),
		"the directory service is the thing being protected; if it is gone this whole file is "+
			"vacuous and should fail loudly")

	// And the published-profile listing a client downloads to match locally.
	src, err := os.ReadFile(filepath.Join(repoRoot(t), "internal", "service", "directory", "directory.go"))
	require.NoError(t, err)
	assert.Contains(t, string(src), "func (s *Service) PublishedProfiles",
		"the client-side match needs an endpoint that RETURNS aggregates; without it the privacy "+
			"property is satisfied by having no finder at all")
}

// No mutation anywhere in the schema may take a taste vector or a list of answers.
//
// Checked over the whole schema rather than only the directory's files, because a quiz endpoint
// added to an unrelated type file is exactly the accident this guards against.
func TestNoSchemaMutationAcceptsATasteVector(t *testing.T) {
	root := repoRoot(t)

	files := graphqlFiles(t, root)
	require.NotEmpty(t, files)
	require.GreaterOrEqualf(t, len(files), 10,
		"only %d schema files read; the walk is not descending into graphql/schema/types", len(files))

	for _, path := range files {
		raw, err := os.ReadFile(path)
		require.NoErrorf(t, err, "reading %s", path)
		body := stripComments(string(raw), filepath.Ext(path))

		// Track which block a line is in. Only a MUTATION's argument list matters: a Query
		// RETRIEVING a vector is the whole point, a mutation STORING one is the violation.
		inMutation := false
		depth := 0
		for i, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)

			if strings.HasPrefix(trimmed, "extend type Mutation") ||
				strings.HasPrefix(trimmed, "type Mutation") {
				inMutation = true
				depth = strings.Count(line, "{") - strings.Count(line, "}")
				continue
			}
			if inMutation {
				depth += strings.Count(line, "{") - strings.Count(line, "}")
				if depth <= 0 {
					inMutation = false
					continue
				}
				// An argument on a mutation that carries a per-user taste vector.
				if strings.Contains(trimmed, "(") && quizAnswerish.MatchString(trimmed) {
					t.Errorf("%s:%d a mutation argument looks like a quiz answer submission:\n\t%s",
						rel(t, root, path), i+1, trimmed)
				}
				// A mutation whose NAME is about receiving a taste payload.
				//
				// NARROWED after two false positives: the first version used
				// `submit|send|post|upload|record|answer` and matched
				// `postIdentificationQuery(` -- §7.24's identification board, a contribution that
				// §6 explicitly permits. The privacy property is about not RECEIVING a user's
				// taste, not about forbidding every verb, so the alternatives are now only those
				// that would carry taste, and only where the arguments are on the same line.
				if tasteMutationNamed.MatchString(trimmed) {
					t.Errorf("%s:%d a mutation named for receiving a taste payload:\n\t%s\n\n"+
						"the taste fingerprint is computed in the browser; the server receives "+
						"AGGREGATE profiles only.", rel(t, root, path), i+1, trimmed)
				}
			}
		}
	}
}

// ---------------------------------------------------------------- helpers

// stripComments removes line and block comments, honouring GraphQL's # and Go's // /* */.
//
// This is not a nicety. The directory package doc states the privacy rule in prose, and a naive
// scan flags the sentence documenting the rule it exists to enforce.
func stripComments(src, ext string) string {
	var b strings.Builder

	if ext == ".graphql" {
		for _, line := range strings.Split(src, "\n") {
			if i := strings.Index(line, "#"); i >= 0 {
				line = line[:i]
			}
			b.WriteString(line)
			b.WriteString("\n")
		}
		return b.String()
	}

	// Go: remove /* */ blocks then // lines. A regex approximation is sufficient HERE because the
	// only thing being protected is this test's own precision, and a mistaken comment-strip that
	// ate real code would fail the build rather than hide a violation.
	block := regexp.MustCompile(`(?s)/\*.*?\*/`)
	src = block.ReplaceAllString(src, "")
	for _, line := range strings.Split(src, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

// graphqlFiles returns every .graphql file under graphql/schema, RECURSIVELY.
//
// WalkDir rather than Glob because Glob's `**` is not recursive and silently under-matches -- see
// the note at the scan's head. Sorted so a failure message is reproducible.
func graphqlFiles(t *testing.T, root string) []string {
	t.Helper()
	return filesUnder(t, filepath.Join(root, "graphql", "schema"), ".graphql")
}

// goFiles returns every .go file in dir, non-recursively.
func goFiles(t *testing.T, dir string) []string {
	t.Helper()
	return filesUnder(t, dir, ".go")
}

// filesUnder walks dir and returns files with the given extension, sorted.
//
// Skips nothing: a hidden or dotfile in the schema directory would be as capable of declaring an
// endpoint as a visible one, and "we did not look at dotfiles" is not a privacy property.
func filesUnder(t *testing.T, dir, ext string) []string {
	t.Helper()

	var out []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ext) {
			out = append(out, path)
		}
		return nil
	})
	require.NoErrorf(t, err, "walking %s", dir)

	sort.Strings(out)
	return out
}

// repoRoot walks up from the test's directory to the module root.
//
// Derived rather than hardcoded, because a test that reads an absolute path passes on the machine
// where it was written and finds nothing anywhere else.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "no go.mod above the working directory")
		dir = parent
	}
}

func rel(t *testing.T, root, path string) string {
	t.Helper()
	r, err := filepath.Rel(root, path)
	require.NoError(t, err)
	return r
}
