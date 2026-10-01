package api

import (
	"context"
	"fmt"

	"github.com/stashapp/stash-box/internal/models"
)

// verifyReasonValues is the one place the GraphQL enum and the service vocabulary meet.
//
// gqlgen generates VerifyReasonCodeEnum with UPPER_SNAKE members, because that is this
// schema's convention, and the service validates against the LOWER_SNAKE values it stores
// in the column. Mapping the two here -- rather than in the service, rather than by
// lowercasing at the call site -- means there is exactly one translation, it is total
// (every generated member has an entry, so a new enum value fails to compile until it is
// mapped rather than silently submitting an empty reason), and the service keeps the
// vocabulary its CHECK constraint and its queries already speak.
var verifyReasonValues = map[models.VerifyReasonCodeEnum]string{
	models.VerifyReasonCodeEnumNotPubliclyKnowable: models.VerifyReasonNotPubliclyKnowable,
	models.VerifyReasonCodeEnumNotYetLooked:        models.VerifyReasonNotYetLooked,
}

// verifyReasonValue maps a wire reason to the service's value.
//
// The unknown case is a REFUSAL, not a default. Returning not_publicly_knowable for an
// unrecognised code would let a client that sends a typo assert "there is nothing here"
// and have it believed -- the exact failure SPEC 7.24.1's closed vocabulary exists to
// prevent, and the same direction of error as an unknown code suppressing nothing.
func verifyReasonValue(code models.VerifyReasonCodeEnum) (string, error) {
	v, ok := verifyReasonValues[code]
	if !ok {
		return "", fmt.Errorf("unknown verify reason code: %q", code)
	}
	return v, nil
}

// VerifyEdit submits a verified-unknown assertion as a PENDING edit.
//
// It is an edit, not a moderator field, which is the whole of 7.24.1's adaptation: the
// assertion lands pending like any other edit, a vote accepts or rejects it, and a
// curator's trust level governs it. There is deliberately no moderator-only sibling —
// a path that let a moderator write an assertion directly is the farm 7.24.1 refuses, and
// an entry point that exists only for elevated roles is how it gets reintroduced.
//
// The notification is fired on the same terms as every other edit create, so an assertion
// reaches the review queue the way a rename does.
func (r *mutationResolver) VerifyEdit(ctx context.Context, input models.VerifyUnknownInput) (*models.Edit, error) {
	reason, err := verifyReasonValue(input.Reason)
	if err != nil {
		return nil, err
	}

	edit, err := r.services.Edit().CreateVerifyEdit(ctx, models.VerifyEditInput{
		// The entity type travels as the edit's own TARGET TYPE, and as the LOWER_SNAKE
		// string the service validates against. models.VerifyEditInput.EntityType is a
		// string rather than completion.Field's type because models cannot import
		// completion (completion -> queries -> models is a cycle, and the build says so);
		// so this is the second of exactly two places that translate the type, and the
		// service normalises it once more before storing.
		EntityType: verifyEntityTypeValue(input.EntityType),
		EntityID:   input.EntityID,
		Field:      input.Field,
		ReasonCode: reason,
		Comment:    input.Comment,
	})
	if err == nil {
		go r.services.Notification().OnCreateEdit(context.Background(), edit)
	}
	return edit, err
}

// verifyEntityTypeValue lowers a wire TargetTypeEnum to the service's spelling.
//
// The one place a mutation maps a GraphQL enum to the service's vocabulary for this
// feature. It is here rather than in the service because a GraphQL enum is an API-layer
// concept and the service should not have to know one exists.
func verifyEntityTypeValue(t models.TargetTypeEnum) string {
	switch t {
	case models.TargetTypeEnumPerformer:
		return "performer"
	case models.TargetTypeEnumScene:
		return "scene"
	case models.TargetTypeEnumStudio:
		return "studio"
	case models.TargetTypeEnumTag:
		return "tag"
	default:
		// An unmapped target type is refused by the service, which validates the
		// entity type against what the completion scorer measures. Returning the raw
		// value keeps that refusal there, where the error can name the field, instead
		// of failing here with no context.
		return string(t)
	}
}
