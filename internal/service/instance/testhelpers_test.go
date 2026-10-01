package instance

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// readFile reads a repository file for a test that asserts on SOURCE rather than
// on runtime behaviour.
//
// Used by TestTierVocabularyMatchesTheSchemaConstraint, which compares the Go
// tier vocabulary against the CHECK in migration 97. Reading the migration file
// rather than querying a database is deliberate: the property worth protecting is
// that the two LISTS agree, and a database-backed assertion would only hold where
// a database happens to be running — green in CI, failing on a fresh checkout,
// which is the worse failure because the checkout is where a new tier gets added.
//
// os.ReadFile with a require.NoError rather than a panic, so a moved or renamed
// migration reports as a failed assertion with the path in it.
func readFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(rel)
	require.NoError(t, err, "cannot read %s: a test that asserts on source must "+
		"fail loudly when the source moves, not skip", rel)
	return string(b)
}
