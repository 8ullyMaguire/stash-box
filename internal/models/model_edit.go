package models

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/gofrs/uuid"
)

type Edit struct {
	ID          uuid.UUID       `json:"id"`
	UserID      uuid.NullUUID   `json:"user_id"`
	TargetType  string          `json:"target_type"`
	Operation   string          `json:"operation"`
	VoteCount   int             `json:"votes"`
	Status      string          `json:"status"`
	Applied     bool            `json:"applied"`
	Data        json.RawMessage `json:"data"`
	Bot         bool            `json:"bot"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdateCount int             `json:"update_count"`
	UpdatedAt   *time.Time      `json:"updated_at"`
	ClosedAt    *time.Time      `json:"closed_at"`
}

type EditComment struct {
	ID        uuid.UUID     `json:"id"`
	EditID    uuid.UUID     `json:"edit_id"`
	UserID    uuid.NullUUID `json:"user_id"`
	CreatedAt time.Time     `json:"created_at"`
	Text      string        `json:"text"`
	UpdatedAt *time.Time    `json:"updated_at"`
	IsHidden  bool          `json:"is_hidden"`
	// Kind is what the writer is doing. It decides whether PerformerID below carries anything.
	Kind string `json:"kind"`
	// PerformerID is the structured field of the `performer_id` kind, and is NULL for every other
	// kind -- a rule the database enforces as well, so no reader has to guess.
	PerformerID uuid.NullUUID `json:"performer_id"`

	// ConfirmedAt and ConfirmedEditID record that an identification became an edit, and which one.
	// They are set together or not at all -- the schema refuses a confirmation with no edit to point
	// at -- so a reader learns both the proposal's fate and where to follow it.
	ConfirmedAt     *time.Time    `json:"confirmed_at"`
	ConfirmedEditID uuid.NullUUID `json:"confirmed_edit_id"`
	ConfirmedByID   uuid.NullUUID `json:"confirmed_by_id"`
}

type EditVote struct {
	EditID    uuid.UUID     `json:"edit_id"`
	UserID    uuid.NullUUID `json:"user_id"`
	GuestID   *string       `json:"guest_id"`
	CreatedAt time.Time     `json:"created_at"`
	Vote      string        `json:"vote"`
}

func NewEdit(id uuid.UUID, userID uuid.UUID, targetType TargetTypeEnum, input *EditInput) *Edit {
	ret := &Edit{
		ID:         id,
		UserID:     uuid.NullUUID{UUID: userID, Valid: true},
		TargetType: targetType.String(),
		Status:     VoteStatusEnumPending.String(),
		Operation:  input.Operation.String(),
	}

	if input.Bot != nil && *input.Bot {
		ret.Bot = true
	} else {
		ret.Bot = false
	}

	return ret
}

func NewEditComment(id uuid.UUID, userID uuid.UUID, edit *Edit, text string) *EditComment {
	ret := &EditComment{
		ID:     id,
		EditID: edit.ID,
		UserID: uuid.NullUUID{UUID: userID, Valid: true},
		Text:   text,
		// The constructor is the one caller that has no opinion about kinds: the mod bot's own
		// "edit application failed" note is a discussion, and saying so here keeps the query from
		// carrying a default that would be a second spelling of the same word.
		Kind: "discussion",
	}

	return ret
}

func (e *Edit) Accept() {
	e.Status = VoteStatusEnumAccepted.String()
	e.Applied = true
	now := time.Now()
	e.ClosedAt = &now
}

func (e *Edit) ImmediateAccept() {
	e.Status = VoteStatusEnumImmediateAccepted.String()
	e.Applied = true
	now := time.Now()
	e.ClosedAt = &now
}

func (e *Edit) ImmediateReject() {
	e.Status = VoteStatusEnumImmediateRejected.String()
	now := time.Now()
	e.ClosedAt = &now
}

func (e *Edit) Reject() {
	e.Status = VoteStatusEnumRejected.String()
	now := time.Now()
	e.ClosedAt = &now
}

func (e *Edit) Fail() {
	e.Status = VoteStatusEnumFailed.String()
	now := time.Now()
	e.ClosedAt = &now
}

func (e *Edit) Cancel() {
	e.Status = VoteStatusEnumCanceled.String()
	now := time.Now()
	e.ClosedAt = &now
}

func (e *Edit) SetData(data any) error {
	buffer := &bytes.Buffer{}
	encoder := json.NewEncoder(buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(data); err != nil {
		return err
	}
	e.Data = buffer.Bytes()
	return nil
}

type EditData struct {
	New          *json.RawMessage `json:"new_data,omitempty"`
	Old          *json.RawMessage `json:"old_data,omitempty"`
	MergeSources []uuid.UUID      `json:"merge_sources,omitempty"`
}

func (e *Edit) GetData() *EditData {
	data := EditData{}
	err := json.Unmarshal(e.Data, &data)
	if err != nil {
		return nil
	}
	return &data
}

func (e *Edit) GetTagData() (*TagEditData, error) {
	data := TagEditData{}
	_ = json.Unmarshal(e.Data, &data)
	return &data, nil
}

func (e *Edit) GetPerformerData() (*PerformerEditData, error) {
	data := PerformerEditData{}
	_ = json.Unmarshal(e.Data, &data)
	return &data, nil
}

func (e *Edit) GetStudioData() (*StudioEditData, error) {
	data := StudioEditData{}
	_ = json.Unmarshal(e.Data, &data)
	return &data, nil
}

func (e *Edit) GetSceneData() (*SceneEditData, error) {
	data := SceneEditData{}
	_ = json.Unmarshal(e.Data, &data)
	return &data, nil
}

func (e *Edit) IsDestructive() bool {
	if e.Operation == OperationEnumDestroy.String() || e.Operation == OperationEnumMerge.String() {
		return true
	}
	// When renaming a performer and not updating the performance aliases
	if (e.Operation == OperationEnumModify.String() || e.Operation == OperationEnumMerge.String()) && e.TargetType == TargetTypeEnumPerformer.String() {
		data, _ := e.GetPerformerData()
		if data.New.Name != nil {
			oldName := ""
			if data.Old.Name != nil {
				oldName = strings.TrimSpace(*data.Old.Name)
			}
			return oldName != *data.New.Name && !data.SetModifyAliases
		}
	}
	return false
}

type TagEdit struct {
	EditID         uuid.UUID  `json:"-"`
	Name           *string    `json:"name,omitempty"`
	Description    *string    `json:"description,omitempty"`
	AddedAliases   []string   `json:"added_aliases,omitempty"`
	RemovedAliases []string   `json:"removed_aliases,omitempty"`
	CategoryID     *uuid.UUID `json:"category_id,omitempty"`

	// The ontology change, both lists relative to the tag being edited: an added id means
	// "this tag implies that". Stored on the edit so the change is a reviewed document rather
	// than something a later reader has to reconstruct from the graph's before and after.
	AddedImplications   []uuid.UUID `json:"added_implications,omitempty"`
	RemovedImplications []uuid.UUID `json:"removed_implications,omitempty"`
}

// ContentItemEdit is the stored shape of a content-item edit.
//
// Hand-written rather than generated, like every other edit type here: `EditID` is not a
// schema field (`json:"-"`), it is the id of the edit this payload belongs to, set by the
// resolver on the way out.
//
// `Kind` is typed as the generated enum rather than a string so the schema can expose it as
// `ContentItemKind` directly -- the alternative, as TagEdit.category shows, is a field
// resolver whose only job is to translate between two representations of one value.
type ContentItemEdit struct {
	EditID      uuid.UUID        `json:"-"`
	Kind        *ContentItemKind `json:"kind,omitempty"`
	Title       *string          `json:"title,omitempty"`
	Details     *string          `json:"details,omitempty"`
	ReleaseDate *string          `json:"release_date,omitempty"`
}

func (ContentItemEdit) IsEditDetails() {}

// ContentItemEditData is what an edit to a content item stores.
type ContentItemEditData struct {
	New *ContentItemEdit `json:"new,omitempty"`
	Old *ContentItemEdit `json:"old,omitempty"`
}

func (e *Edit) GetContentItemData() (*ContentItemEditData, error) {
	data := ContentItemEditData{}
	_ = json.Unmarshal(e.Data, &data)
	return &data, nil
}

func (TagEdit) IsEditDetails() {}

type TagEditData struct {
	New          *TagEdit    `json:"new_data,omitempty"`
	Old          *TagEdit    `json:"old_data,omitempty"`
	MergeSources []uuid.UUID `json:"merge_sources,omitempty"`
}

type PerformerEdit struct {
	EditID           uuid.UUID          `json:"-"`
	Name             *string            `json:"name,omitempty"`
	Disambiguation   *string            `json:"disambiguation,omitempty"`
	AddedAliases     []string           `json:"added_aliases,omitempty"`
	RemovedAliases   []string           `json:"removed_aliases,omitempty"`
	Gender           *string            `json:"gender,omitempty"`
	AddedUrls        []URL              `json:"added_urls,omitempty"`
	RemovedUrls      []URL              `json:"removed_urls,omitempty"`
	Birthdate        *string            `json:"birthdate,omitempty"`
	Deathdate        *string            `json:"deathdate,omitempty"`
	Ethnicity        *string            `json:"ethnicity,omitempty"`
	Country          *string            `json:"country,omitempty"`
	EyeColor         *string            `json:"eye_color,omitempty"`
	HairColor        *string            `json:"hair_color,omitempty"`
	Height           *int               `json:"height,omitempty"`
	Weight           *int               `json:"weight,omitempty"`
	CupSize          *string            `json:"cup_size,omitempty"`
	BandSize         *int               `json:"band_size,omitempty"`
	WaistSize        *int               `json:"waist_size,omitempty"`
	HipSize          *int               `json:"hip_size,omitempty"`
	BreastType       *string            `json:"breast_type,omitempty"`
	Genitals         *string            `json:"genitals,omitempty"`
	PenisLength      *int               `json:"penis_length,omitempty"`
	CareerStartYear  *int               `json:"career_start_year,omitempty"`
	CareerEndYear    *int               `json:"career_end_year,omitempty"`
	AddedTattoos     []BodyModification `json:"added_tattoos,omitempty"`
	RemovedTattoos   []BodyModification `json:"removed_tattoos,omitempty"`
	AddedPiercings   []BodyModification `json:"added_piercings,omitempty"`
	RemovedPiercings []BodyModification `json:"removed_piercings,omitempty"`
	AddedImages      []uuid.UUID        `json:"added_images,omitempty"`
	RemovedImages    []uuid.UUID        `json:"removed_images,omitempty"`
	DraftID          *uuid.UUID         `json:"draft_id,omitempty"`
}

func (PerformerEdit) IsEditDetails() {}

type PerformerEditData struct {
	New              *PerformerEdit `json:"new_data,omitempty"`
	Old              *PerformerEdit `json:"old_data,omitempty"`
	MergeSources     []uuid.UUID    `json:"merge_sources,omitempty"`
	SetModifyAliases bool           `json:"modify_aliases,omitempty"`
	SetMergeAliases  bool           `json:"merge_aliases,omitempty"`
}

type StudioEdit struct {
	EditID uuid.UUID `json:"-"`
	Name   *string   `json:"name"`
	// Added and modified URLs
	AddedUrls      []URL       `json:"added_urls,omitempty"`
	RemovedUrls    []URL       `json:"removed_urls,omitempty"`
	ParentID       *uuid.UUID  `json:"parent_id,omitempty"`
	AddedImages    []uuid.UUID `json:"added_images,omitempty"`
	RemovedImages  []uuid.UUID `json:"removed_images,omitempty"`
	AddedAliases   []string    `json:"added_aliases,omitempty"`
	RemovedAliases []string    `json:"removed_aliases,omitempty"`
}

func (StudioEdit) IsEditDetails() {}

type StudioEditData struct {
	New          *StudioEdit `json:"new_data,omitempty"`
	Old          *StudioEdit `json:"old_data,omitempty"`
	MergeSources []uuid.UUID `json:"merge_sources,omitempty"`
}

type SceneEdit struct {
	EditID              uuid.UUID                  `json:"-"`
	Title               *string                    `json:"title,omitempty"`
	Details             *string                    `json:"details,omitempty"`
	AddedUrls           []URL                      `json:"added_urls,omitempty"`
	RemovedUrls         []URL                      `json:"removed_urls,omitempty"`
	Date                *string                    `json:"date,omitempty"`
	ProductionDate      *string                    `json:"production_date,omitempty"`
	StudioID            *uuid.UUID                 `json:"studio_id,omitempty"`
	AddedPerformers     []PerformerAppearanceInput `json:"added_performers,omitempty"`
	RemovedPerformers   []PerformerAppearanceInput `json:"removed_performers,omitempty"`
	AddedTags           []uuid.UUID                `json:"added_tags,omitempty"`
	RemovedTags         []uuid.UUID                `json:"removed_tags,omitempty"`
	AddedImages         []uuid.UUID                `json:"added_images,omitempty"`
	RemovedImages       []uuid.UUID                `json:"removed_images,omitempty"`
	AddedFingerprints   []FingerprintInput         `json:"added_fingerprints,omitempty"`
	RemovedFingerprints []FingerprintInput         `json:"removed_fingerprints,omitempty"`
	Duration            *int                       `json:"duration,omitempty"`
	Director            *string                    `json:"director,omitempty"`
	Code                *string                    `json:"code,omitempty"`
	DraftID             *uuid.UUID                 `json:"draft_id,omitempty"`
	// VerifiedUnknowns are per-field claims that a value is NOT obtainable (SPEC §7.24.1).
	//
	// On the edit rather than beside it, deliberately. §7.24.1 makes a verified-unknown an
	// EDIT, so it rides the existing consensus machinery and a curator with trust earns
	// auto-approval: "not publicly knowable" is a low-risk, high-value claim and gating it
	// behind a moderator-only path would hollow out the trust levels the rest of the system
	// is built on. Making it a parallel write path would have been the easier implementation
	// and would have earned nobody's trust.
	//
	// The XP exception is in internal/service/edit, at the single funnel every applied edit
	// reaches -- not here, because "no XP for a self-affirming assertion" is a trust-system
	// rule and this is a data shape.
	VerifiedUnknowns []VerifiedUnknownInput `json:"verified_unknowns,omitempty"`
}

func (SceneEdit) IsEditDetails() {}

// VerifiedUnknownInput is one field marked unanswerable, with a reason CODE and never free
// text.
//
// §7.24.1: "Birthdate is not publicly knowable" and "birthdate exists but nobody has looked"
// are DIFFERENT FACTS, and the second must stay farmable. A free-text reason collapses them,
// and collapsing them turns verified-unknown into a way to clear a completion gap without
// doing the work. The code set is in field_verification_reasons and enforced by an FK, so
// the reason cannot be misspelled into a fourth meaning either.
//
// CitationURL is optional: an assertion is a curator's judgement, not a citation. This is
// deliberately the opposite of §7.24.2's expected totals, where an unsourced total silently
// deflates every completion score on the instance.
type VerifiedUnknownInput struct {
	// Field is the jsonb key on this entity's edit struct -- "date", not "date_of_scenes".
	Field       string  `json:"field"`
	ReasonCode  string  `json:"reason_code"`
	CitationURL *string `json:"citation_url,omitempty"`
}

type SceneEditData struct {
	New          *SceneEdit  `json:"new_data,omitempty"`
	Old          *SceneEdit  `json:"old_data,omitempty"`
	MergeSources []uuid.UUID `json:"merge_sources,omitempty"`
}

type EditQuery struct {
	Filter EditQueryInput
}
