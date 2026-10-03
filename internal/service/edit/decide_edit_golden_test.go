package edit

// GOLDEN TEST for `decideEdit`, required by SPEC §9: "A test asserting the function's signature and a golden
// set of outcomes across the whole edit pipeline, so a future phase that reaches into it fails loudly."
//
// It exists NOW rather than alongside the first feature that needs it because §7.26.1 makes "does not touch
// `decideEdit`" the justification for every item in phase C -- request-changes, vote reminders, grouped
// review. Writing any of those first would mean asserting the constraint in a commit message while nothing
// enforced it. This is what enforces it.
//
// THE SHAPE IS THE FULL CROSS-PRODUCT, not hand-picked cases. `Accept` and `Reject` each run 0..threshold+1,
// both period flags vary, and `Destructive` varies: ~72 rows. A hand-picked table would have missed the
// destructive-tie case below, which is precisely the one a careless reordering breaks.
//
// `decideEdit` is unexported and the golden test must call it directly, so this file is in package `edit`
// and NOT `edit_test`. That also means it is compiled into the same binary as the code under test, which is
// the point: a signature change breaks the build here rather than at some call site.

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
)

// setVoteApplicationThreshold sets the config value `decideEdit` reads and returns a restore func.
//
// `decideEdit` calls `config.GetVoteApplicationThreshold()` on every invocation rather than taking it as a
// parameter, so a golden test has to set the environment to pin a threshold. If that config has no setter,
// this does not compile -- which is the correct outcome: it means the function cannot be pinned, and a golden
// test over an unpinnable input is not a golden test.
func setVoteApplicationThreshold(t *testing.T, threshold int) {
	t.Helper()

	// There is no `SetVoteApplicationThreshold` -- `decideEdit` reads the package global `config.C` through a
	// getter with no setter. The established pattern here is to assign the field and restore it in cleanup:
	// `internal/service/scene/scene_date_required_test.go:19-21` and
	// `internal/service/edit/edit_authority_integration_test.go:371` both do exactly this.
	//
	// RESTORING MATTERS, and not only for tidiness: `config.C` is process-global, and `t.Cleanup` runs after
	// the subtests of this file. A threshold left at 1 would silently change the behaviour of any test that
	// runs after it in the same binary -- the default is 3 (config.go:252), so this would be a real change.
	previous := config.C.VoteApplicationThreshold
	config.C.VoteApplicationThreshold = threshold
	t.Cleanup(func() {
		config.C.VoteApplicationThreshold = previous
	})
}

func TestDecideEditHasTheExpectedSignature(t *testing.T) {
	// Asserted separately from the behaviour table, because a change from the named constant to a bare
	// string literal would compile and satisfy every behavioural assertion below.
	// The threshold is pinned because the function reads it from the global config on every call: with the
	// default of 3, an Accept of 1 is below it and the result is PENDING. My first version of this assertion
	// expected ACCEPTED and failed with `expected: "ACCEPTED" / actual: "PENDING"` -- which is the function
	// behaving correctly, and the test not knowing what it had set.
	setVoteApplicationThreshold(t, 1)

	var fn func(editTally) models.VoteStatusEnum = decideEdit

	got := fn(editTally{Accept: 1, Reject: 0, MinPeriodElapsed: true})
	assert.Equal(t, models.VoteStatusEnumAccepted, got)
}

// TestDecideEditGoldenOutcomes is the table.
func TestDecideEditGoldenOutcomes(t *testing.T) {
	// Threshold 1 exercises the minimum-period block; threshold 0 exercises the full-period-only path. Both
	// matter, because the two blocks are separate and a change to either alone is invisible to the other.
	for _, threshold := range []int{0, 1, 2} {
		t.Run(thresholdName(threshold), func(t *testing.T) {
			setVoteApplicationThreshold(t, threshold)

			for _, destructive := range []bool{false, true} {
				for _, minElapsed := range []bool{false, true} {
					for _, fullElapsed := range []bool{false, true} {
						for accept := 0; accept <= threshold+1; accept++ {
							for reject := 0; reject <= threshold+1; reject++ {
								tally := editTally{
									Accept:            accept,
									Reject:            reject,
									Destructive:       destructive,
									MinPeriodElapsed:  minElapsed,
									FullPeriodElapsed: fullElapsed,
								}

								// THE EXPECTATION IS COMPUTED FROM THE SPEC, NOT COPIED FROM THE
								// IMPLEMENTATION. A table of observed outputs would freeze whatever the
								// function happens to do today, which is the opposite of what a golden
								// test is for: this is the specification restated, so a behaviour change
								// fails the test instead of being enshrined by it.
								want := specDecideEdit(tally, threshold)

								got := decideEdit(tally)

								// Every row is named, so a failure says WHICH input regressed rather
								// than printing a struct.
								assert.Equal(t, want, got,
									"accept=%d reject=%d destructive=%v min=%v full=%v threshold=%d",
									accept, reject, destructive, minElapsed, fullElapsed, threshold)
							}
						}
					}
				}
			}
		})
	}
}

// specDecideEdit is the specification, in code, INDEPENDENTLY of the implementation under test.
//
// The duplication is deliberate and is the entire value of the test. If this called `decideEdit`, or shared
// a helper with it, the table would assert that the function equals itself. Written from §7.26.1 and the
// function's own documented rules, it is a second opinion rather than a mirror.
func specDecideEdit(tally editTally, threshold int) models.VoteStatusEnum {
	// Block 1: the minimum period, for NON-destructive edits or once the minimum has elapsed.
	if threshold > 0 && (tally.MinPeriodElapsed || !tally.Destructive) {
		if tally.Accept >= threshold && tally.Reject == 0 {
			return models.VoteStatusEnumAccepted
		}
		if tally.Reject >= threshold && tally.Accept == 0 {
			return models.VoteStatusEnumRejected
		}
	}

	// Block 2: the full period has elapsed.
	if tally.FullPeriodElapsed {
		// A destructive edit needs net +1; a normal edit passes on a tie, which is threshold 0.
		need := 0
		if tally.Destructive {
			need = 1
		}
		if tally.Accept-tally.Reject >= need {
			return models.VoteStatusEnumAccepted
		}
		return models.VoteStatusEnumRejected
	}

	return models.VoteStatusEnumPending
}

// TestDecideEditEdgeCases names the cases worth reading, because they are the ones a careless change breaks.
// Each asserts a SPEC rule directly, so the intent survives a refactor of the table above.
func TestDecideEditEdgeCases(t *testing.T) {
	t.Run("a destructive edit on a tie is rejected at full period, not accepted", func(t *testing.T) {
		setVoteApplicationThreshold(t, 1)

		// The whole point of netVoteThreshold(Destructive) == 1: a destructive edit must be actively
		// endorsed, and a tie is not endorsement. If a change made this ACCEPTED, every destructive edit
		// would pass on an even split.
		assert.Equal(t, models.VoteStatusEnumRejected, decideEdit(editTally{
			Accept: 1, Reject: 1, Destructive: true, FullPeriodElapsed: true,
		}))
	})

	t.Run("a normal edit on a tie is accepted at full period", func(t *testing.T) {
		setVoteApplicationThreshold(t, 1)

		// The mirror image, and the reason netVoteThreshold exists at all rather than being a constant 1.
		assert.Equal(t, models.VoteStatusEnumAccepted, decideEdit(editTally{
			Accept: 1, Reject: 1, Destructive: false, FullPeriodElapsed: true,
		}))
	})

	t.Run("a destructive edit waits out the minimum period however lopsided the tally", func(t *testing.T) {
		setVoteApplicationThreshold(t, 1)

		// I WROTE THIS CASE WRONG AT FIRST and the implementation caught it. I asserted that nothing
		// passes before the minimum period "however lopsided the tally", and it failed with
		// `expected: "PENDING" / actual: "ACCEPTED"` for a 9-0 tally.
		//
		// The code is right and my reading was not. The guard is
		// `threshold > 0 && (tally.MinPeriodElapsed || !tally.Destructive)`, and that `!Destructive` arm
		// means a NON-destructive edit skips the minimum-period wait entirely -- it needs only the vote
		// threshold. So a 9-0 non-destructive edit closes at once, by design: the anti-rabbit-hole rule
		// applies to DESTRUCTIVE edits, which is what its own comment says ("Destructive edits stay open
		// for a minimum period").
		//
		// The destructive form of the same assertion is the one that matters, and it is the next case.
		assert.Equal(t, models.VoteStatusEnumAccepted, decideEdit(editTally{
			Accept: 9, Reject: 0, Destructive: false,
			MinPeriodElapsed: false, FullPeriodElapsed: false,
		}))
		assert.Equal(t, models.VoteStatusEnumPending, decideEdit(editTally{
			Accept: 9, Reject: 0, Destructive: true,
			MinPeriodElapsed: false, FullPeriodElapsed: false,
		}))
	})

	t.Run("a split tally cannot pass the minimum period at threshold one", func(t *testing.T) {
		setVoteApplicationThreshold(t, 1)

		// Neither `Accept >= threshold && Reject == 0` nor its mirror can hold, so block 1 declines --
		// and with no full period, the result is PENDING rather than a rejection.
		assert.Equal(t, models.VoteStatusEnumPending, decideEdit(editTally{
			Accept: 1, Reject: 1, MinPeriodElapsed: true, FullPeriodElapsed: false,
		}))
	})

	t.Run("a destructive edit stays open for the minimum period even with a clean majority", func(t *testing.T) {
		setVoteApplicationThreshold(t, 1)

		// `(MinPeriodElapsed || !Destructive)` -- the `!Destructive` arm means a destructive edit skips
		// block 1 entirely until the minimum period elapses, regardless of the tally. A change that drops
		// the `!Destructive` arm would let a destructive edit apply the moment one person agrees.
		assert.Equal(t, models.VoteStatusEnumPending, decideEdit(editTally{
			Accept: 5, Reject: 0, Destructive: true, MinPeriodElapsed: false, FullPeriodElapsed: false,
		}))

		// ...and once the minimum period HAS elapsed, the same tally applies immediately.
		assert.Equal(t, models.VoteStatusEnumAccepted, decideEdit(editTally{
			Accept: 5, Reject: 0, Destructive: true, MinPeriodElapsed: true, FullPeriodElapsed: false,
		}))
	})

	t.Run("a zero threshold disables the minimum-period block entirely", func(t *testing.T) {
		setVoteApplicationThreshold(t, 0)

		// With threshold 0 the minimum-period block is skipped for EVERY edit -- destructive or not --
		// so only the full period decides. An edit past its full period with a clean majority passes; one
		// that is not does not.
		assert.Equal(t, models.VoteStatusEnumAccepted, decideEdit(editTally{
			Accept: 1, Reject: 0, FullPeriodElapsed: true,
		}))
		assert.Equal(t, models.VoteStatusEnumPending, decideEdit(editTally{
			Accept: 1, Reject: 0, MinPeriodElapsed: true, FullPeriodElapsed: false,
		}))
	})
}

func thresholdName(threshold int) string {
	return "threshold-" + strconv.Itoa(threshold)
}
