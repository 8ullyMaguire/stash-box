package models

// The VERIFY edit operation. Phase 3a (SPEC §7.24.1).
//
// # Why an assertion is an EDIT
//
// §7.24.1: "It is an edit, not a moderator field. It attaches to the existing
// edit/consensus machinery (internal/service/edit), not a parallel write path."
//
// The reason is not stylistic. "Not publicly knowable" is a LOW-RISK, HIGH-VALUE edit,
// which is exactly the description of something auto-approval should cover — so a
// curator with trust earns it by the same logic that governs every other edit. Make it
// a moderator field instead and §7.6's trust levels and §7.7's reputation stop saying
// anything about curation quality, because the cheapest and most valuable class of
// claim is then available to anyone who asks an operator.
//
// A parallel write path would fail the same way more quietly: an assertion applied
// outside consensus would never be voted on, never be revoked by a vote, and never
// leave the audit trail the edit table exists to keep.
//
// # The payload is a REASON CODE, not free text
//
// §7.24.1: "'Birthdate is not publicly knowable' and 'birthdate exists but nobody has
// looked' are different facts, and the second must stay farmable. A free-text reason
// collapses them."
//
// So VerifyEditData carries a code from a closed vocabulary, and the free-text comment
// rides in the ordinary edit comment where a reviewer can read it without any code
// needing to parse it.

import "github.com/gofrs/uuid"

// The enum's REASONING lives in graphql/schema/types/edit.graphql, as a comment on
// VERIFY. That is deliberate and it cost one regeneration to find out: gqlgen does not
// propagate a GraphQL enum's description into the generated Go, so hand-pasting the
// comment into generated_models.go loses it the next time anyone runs the generator --
// and SPEC 9.2 requires a clean `git status` after regenerating, so the paste has to
// go. The schema is the one copy that survives.
//
// The enum VALUE lives in generated_models.go beside CREATE/MODIFY/DESTROY/MERGE,
// because that is where AllOperationEnum and IsValid() live, and a constant declared
// anywhere else would have to be added to those by hand — which is exactly the
// redeclaration a build catches only if the build's status is actually checked.
//
// The value is spelled VERIFY rather than VERIFY_UNKNOWN for two reasons. LENGTH:
// 05_edits declared `operation varchar(10)`, and "VERIFY_UNKNOWN" is 14 characters, so
// the longer name would mean either an ALTER on every existing row or a truncation
// error at apply time — discovered by a failed consensus apply in production.
// MEANING: the operation says what KIND of edit this is, and which field and why live
// in the payload like every other edit's data.
//
// IsVerify reports whether this edit asserts a verified-unknown.
//
// A method rather than a comparison at the call sites, because the same question is
// asked by the apply dispatcher, the validator and the API layer, and a bare
// `== OperationEnumVerify` in three places is three places for a rename to miss.
func (e OperationEnum) IsVerify() bool {
	return e == OperationEnumVerify
}

// VerifyEditData is the payload of a VERIFY edit.
//
// It carries the ENTITY, the FIELD and the REASON, and nothing else. In particular it
// does not carry the asserting user: the edit's own user_id is the author, because the
// person who asserted a fact and the person who voted on the assertion must not be
// able to be the same record. §7.24.1's "no XP for asserting one on an entity you just
// edited" is enforced against the edit's author and the applier, not against a field
// here that a caller could set to somebody else.
type VerifyEditData struct {
	// EntityType is the kind of entity the field belongs to: performer, scene, studio
	// or tag. Matches TargetTypeEnum's spelling so the two cannot disagree about which
	// of "PERFORMER" and "performer" is canonical.
	EntityType string `json:"entity_type"`

	// Field is the BARE field name ("birthdate"), not the stored path.
	// The stored form is "<entity_type>.<field>" and is composed at the database
	// boundary, so there is exactly one place that knows both spellings.
	Field string `json:"field"`

	// ReasonCode is 'not_publicly_knowable' or 'not_yet_looked'. The two are not
	// interchangeable: the first suppresses the completion gap, the second does not and
	// stays farmable.
	ReasonCode string `json:"reason_code"`

	// SourceID is optional provenance -- a site the contributor looked at. Nullable,
	// and requiring one would push people to invent a URL, which is the fabrication
	// §7.24.1 exists to stop.
	SourceID *string `json:"source_id,omitempty"`
}

// VerifyEditInput is what a contributor submits to assert a verified-unknown.
//
// # EntityType is a string, and that is FORCED rather than chosen
//
// The type-theoretic version of this field is `completion.EntityType`, which would make
// it impossible to submit an entity type the scorer does not know. That version does not
// compile: completion imports queries, queries imports models, so models importing
// completion closes an import cycle. The build says so in as many words:
//
//	imports .../internal/models from models.go
//	imports .../internal/service/completion from verify_edit.go
//	imports .../internal/queries from service.go: import cycle not allowed
//
// So the field is a string and validateVerifyEditInput checks it, BEFORE any row is
// written -- an unknown entity type becomes a rejected request rather than a pending
// edit that nobody can apply. One validation is the whole cost, and it lives in one
// place rather than three.
type VerifyEditInput struct {
	// EntityType and EntityID say which entity's field is being asserted about.
	EntityType string    `json:"entity_type"`
	EntityID   uuid.UUID `json:"entity_id"`

	// Field is the BARE field name ("birthdate"). The stored path
	// "<entity_type>.<field>" is composed at the database boundary.
	Field string `json:"field"`

	// ReasonCode is from the closed vocabulary; an unrecognised one is refused rather
	// than defaulted. See IsValidVerifyReasonCode.
	ReasonCode string `json:"reason_code"`

	// SourceID is optional provenance, and nil is the common case.
	SourceID *string `json:"source_id,omitempty"`

	// Comment rides in the ordinary edit comment, so a reviewer reads the contributor's
	// reasoning as prose without any code needing to parse it. This is also where the
	// "no XP for asserting one on an entity you just edited" evidence belongs, if the
	// reviewer wants it.
	Comment *string `json:"comment,omitempty"`
}

// The reason codes, spelled once.
//
// These strings appear in the edit payload, in the schema's CHECK and in the scorer.
// Three places holding one value is two places too many, so the scorer's codes are
// asserted against THESE in a test rather than being compared by hand.
const (
	VerifyReasonNotPubliclyKnowable = "not_publicly_knowable"
	VerifyReasonNotYetLooked        = "not_yet_looked"
)

// AllVerifyReasonCodes is the closed vocabulary a VERIFY payload may carry.
var AllVerifyReasonCodes = []string{
	VerifyReasonNotPubliclyKnowable,
	VerifyReasonNotYetLooked,
}

// IsValidVerifyReasonCode reports whether a reason code is one this build understands.
//
// An unrecognised code is REFUSED rather than defaulted. Defaulting it to
// not_yet_looked would be safe in the sense of "nothing gets suppressed", but it would
// mean an assertion written by a newer client against a newer vocabulary is silently
// accepted and quietly means something different here. Refusing tells the contributor
// their client and the instance disagree, which is the only outcome anyone can act on.
func IsValidVerifyReasonCode(code string) bool {
	for _, c := range AllVerifyReasonCodes {
		if c == code {
			return true
		}
	}
	return false
}
