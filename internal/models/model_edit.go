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
	// #3: classifies this comment as a rejection. nil for an ordinary comment -- an author replying, a
	// moderator explaining an accept -- and nil ALSO for a rejection whose author declined to pick one.
	// Those are different states, and the SPEC puts the weight on the TEXT: §7.26.4 says a required
	// comment "matters more than the canned list, because the comment is what the author reads". So the
	// reason is structure and the text is the requirement.
	RejectReason *string    `json:"reject_reason,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at"`
	IsHidden     bool       `json:"is_hidden"`
}

type EditVote struct {
	EditID    uuid.UUID     `json:"edit_id"`
	UserID    uuid.NullUUID `json:"user_id"`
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
	// #25: entities this edit PROPOSES creating, because the author referenced a studio/tag/performer
	// by name that does not exist yet. Staged as data rather than as nested edit rows because the join
	// tables (`studio_edits`, `tag_edits`, `performer_edits`) carry NOT NULL foreign keys to the entity
	// being edited — migration 05 — so there is no way to point an edit row at something not yet
	// created. See NewSceneProposal in internal/service/edit/scene.go.
	ProposedStudio     *StudioProposal     `json:"proposed_studio,omitempty"`
	ProposedTags       []TagProposal       `json:"proposed_tags,omitempty"`
	ProposedPerformers []PerformerProposal `json:"proposed_performers,omitempty"`
	Director           *string             `json:"director,omitempty"`
	Code               *string             `json:"code,omitempty"`
	DraftID            *uuid.UUID          `json:"draft_id,omitempty"`
}

func (SceneEdit) IsEditDetails() {}

type SceneEditData struct {
	New          *SceneEdit  `json:"new_data,omitempty"`
	Old          *SceneEdit  `json:"old_data,omitempty"`
	MergeSources []uuid.UUID `json:"merge_sources,omitempty"`
}

// #25. A proposal to CREATE an entity, staged on the scene edit that needs it.
//
// NAME AND URLS ARE THE WHOLE PROPOSAL, deliberately. A studio is `name` + `urls`; a tag is `name` +
// `description`; a performer is `name` + `aliases` + `urls` + `gender`. Each Proposal type therefore
// carries only the fields its own entity has, rather than a union or a generic "attributes" bag — a
// generic bag would let a client propose a description for a studio, which has no such column, and the
// failure would surface at apply time as a panic or a dropped field.
//
// `Names` IS A LIST because an author can plausibly type two studios that both do not exist, and making
// them abandon the form to submit twice is the friction this item exists to remove.
type StudioProposal struct {
	Name string   `json:"name"`
	Urls []string `json:"urls,omitempty"`
}

type TagProposal struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type PerformerProposal struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
	Urls    []string `json:"urls,omitempty"`
	Gender  *string  `json:"gender,omitempty"`
}

type EditQuery struct {
	Filter EditQueryInput
}
