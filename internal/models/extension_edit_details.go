package models

import (
	"errors"
	"github.com/gofrs/uuid"
	"github.com/stashapp/stash-box/internal/models/validator"
	"github.com/stashapp/stash-box/pkg/utils"
	"strings"
)

// validateTagEditLengths rejects values that would overflow their column.
//
// Without this the failure surfaces at apply time as
// `pq: value too long for type character varying(255)` from a background cron
// sweep, far from the contributor who typed the value (issue #660).
func (e TagEditDetailsInput) validateTagEditLengths() error {
	if err := validator.MaxLength("name", e.Name); err != nil {
		return err
	}
	return validator.MaxLength("description", e.Description)
}

// TagEditFromDiffChecked is TagEditFromDiff with input length validation.
//
// It exists alongside TagEditFromDiff rather than changing that function's
// signature so the existing call sites and their tests keep their shape; the
// service layer calls the Checked variant.
func (e TagEditDetailsInput) TagEditFromDiffChecked(orig Tag, inputArgs utils.ArgumentsQuery) (TagEditData, error) {
	if err := e.validateTagEditLengths(); err != nil {
		return TagEditData{}, err
	}
	return e.TagEditFromDiff(orig, inputArgs), nil
}

func (e TagEditDetailsInput) TagEditFromDiff(orig Tag, inputArgs utils.ArgumentsQuery) TagEditData {
	newData := &TagEdit{}
	oldData := &TagEdit{}

	ed := editDiff{}

	if e.Name != nil || inputArgs.Field("name").IsNull() {
		oldData.Name, newData.Name = ed.string(&orig.Name, e.Name)
	}
	if e.Description != nil || inputArgs.Field("description").IsNull() {
		oldData.Description, newData.Description = ed.string(orig.Description, e.Description)
	}
	if e.CategoryID != nil || inputArgs.Field("category_id").IsNull() {
		oldData.CategoryID, newData.CategoryID = ed.nullUUID(orig.CategoryID, e.CategoryID)
	}

	return TagEditData{
		New: newData,
		Old: oldData,
	}
}

func (e TagEditDetailsInput) TagEditFromMerge(orig Tag, sources []uuid.UUID, inputArgs utils.ArgumentsQuery) TagEditData {
	data := e.TagEditFromDiff(orig, inputArgs)
	data.MergeSources = sources

	return data
}

// TagEditFromCreateChecked is TagEditFromCreate with input length validation.
func (e TagEditDetailsInput) TagEditFromCreateChecked(inputArgs utils.ArgumentsQuery) (TagEditData, error) {
	if err := e.validateTagEditLengths(); err != nil {
		return TagEditData{}, err
	}
	return e.TagEditFromCreate(inputArgs), nil
}

func (e TagEditDetailsInput) TagEditFromCreate(inputArgs utils.ArgumentsQuery) TagEditData {
	ret := e.TagEditFromDiff(Tag{}, inputArgs)

	return TagEditData{
		New: ret.New,
	}
}

// PerformerEditFromDiffChecked is PerformerEditFromDiff with input length
// validation.
func (e PerformerEditDetailsInput) PerformerEditFromDiffChecked(orig Performer, inputArgs utils.ArgumentsQuery) (*PerformerEditData, error) {
	if err := validator.MaxLength("name", e.Name); err != nil {
		return nil, err
	}
	if err := validator.MaxLength("disambiguation", e.Disambiguation); err != nil {
		return nil, err
	}
	return e.PerformerEditFromDiff(orig, inputArgs)
}

func (e PerformerEditDetailsInput) PerformerEditFromDiff(orig Performer, inputArgs utils.ArgumentsQuery) (*PerformerEditData, error) {
	if err := ValidateFuzzyString(e.Birthdate); err != nil {
		return nil, err
	}

	if err := ValidateFuzzyString(e.Deathdate); err != nil {
		return nil, err
	}

	newData := &PerformerEdit{}
	oldData := &PerformerEdit{}

	ed := editDiff{}
	if e.Name != nil || inputArgs.Field("name").IsNull() {
		oldData.Name, newData.Name = ed.string(&orig.Name, e.Name)
	}
	if e.Disambiguation != nil || inputArgs.Field("disambiguation").IsNull() {
		oldData.Disambiguation, newData.Disambiguation = ed.string(orig.Disambiguation, e.Disambiguation)
	}
	if e.Gender != nil || inputArgs.Field("gender").IsNull() {
		oldData.Gender, newData.Gender = ed.enum(orig.Gender, e.Gender)
	}
	if e.Birthdate != nil || inputArgs.Field("birthdate").IsNull() {
		oldData.Birthdate, newData.Birthdate = ed.string(orig.BirthDate, e.Birthdate)
	}
	if e.Deathdate != nil || inputArgs.Field("deathdate").IsNull() {
		oldData.Deathdate, newData.Deathdate = ed.string(orig.DeathDate, e.Deathdate)
	}
	if e.Ethnicity != nil || inputArgs.Field("ethnicity").IsNull() {
		oldData.Ethnicity, newData.Ethnicity = ed.enum(orig.Ethnicity, e.Ethnicity)
	}
	if e.Country != nil || inputArgs.Field("country").IsNull() {
		oldData.Country, newData.Country = ed.string(orig.Country, e.Country)
	}
	if e.EyeColor != nil || inputArgs.Field("eye_color").IsNull() {
		oldData.EyeColor, newData.EyeColor = ed.enum(orig.EyeColor, e.EyeColor)
	}
	if e.HairColor != nil || inputArgs.Field("hair_color").IsNull() {
		oldData.HairColor, newData.HairColor = ed.enum(orig.HairColor, e.HairColor)
	}
	if e.Height != nil || inputArgs.Field("height").IsNull() {
		oldData.Height, newData.Height = ed.int(orig.Height, e.Height)
	}
	if e.Weight != nil || inputArgs.Field("weight").IsNull() {
		oldData.Weight, newData.Weight = ed.int(orig.Weight, e.Weight)
	}

	if e.CupSize != nil || inputArgs.Field("cup_size").IsNull() {
		oldData.CupSize, newData.CupSize = ed.string(orig.CupSize, e.CupSize)
	}
	if e.BandSize != nil || inputArgs.Field("band_size").IsNull() {
		oldData.BandSize, newData.BandSize = ed.int(orig.BandSize, e.BandSize)
	}
	if e.WaistSize != nil || inputArgs.Field("waist_size").IsNull() {
		oldData.WaistSize, newData.WaistSize = ed.int(orig.WaistSize, e.WaistSize)
	}
	if e.HipSize != nil || inputArgs.Field("hip_size").IsNull() {
		oldData.HipSize, newData.HipSize = ed.int(orig.HipSize, e.HipSize)
	}

	if e.BreastType != nil || inputArgs.Field("breast_type").IsNull() {
		oldData.BreastType, newData.BreastType = ed.enum(orig.BreastType, e.BreastType)
	}
	if e.Genitals != nil || inputArgs.Field("genitals").IsNull() {
		oldData.Genitals, newData.Genitals = ed.enum(orig.Genitals, e.Genitals)
	}
	if e.PenisLength != nil || inputArgs.Field("penis_length").IsNull() {
		oldData.PenisLength, newData.PenisLength = ed.int(orig.PenisLength, e.PenisLength)
	}
	if e.CareerStartYear != nil || inputArgs.Field("career_start_year").IsNull() {
		oldData.CareerStartYear, newData.CareerStartYear = ed.int(orig.CareerStartYear, e.CareerStartYear)
	}
	if e.CareerEndYear != nil || inputArgs.Field("career_end_year").IsNull() {
		oldData.CareerEndYear, newData.CareerEndYear = ed.int(orig.CareerEndYear, e.CareerEndYear)
	}

	return &PerformerEditData{
		New: newData,
		Old: oldData,
	}, nil
}

func (e PerformerEditDetailsInput) PerformerEditFromMerge(orig Performer, sources []uuid.UUID, inputArgs utils.ArgumentsQuery) (*PerformerEditData, error) {
	data, err := e.PerformerEditFromDiff(orig, inputArgs)
	if err != nil {
		return nil, err
	}
	data.MergeSources = sources

	return data, nil
}

func (e PerformerEditDetailsInput) PerformerEditFromCreate(inputArgs utils.ArgumentsQuery) (*PerformerEditData, error) {
	ret, err := e.PerformerEditFromDiff(Performer{}, inputArgs)
	if err != nil {
		return nil, err
	}

	return &PerformerEditData{
		New: ret.New,
	}, nil
}

// StudioEditFromDiffChecked is StudioEditFromDiff with input length validation.
func (e StudioEditDetailsInput) StudioEditFromDiffChecked(orig Studio, inputArgs utils.ArgumentsQuery) (*StudioEditData, error) {
	if err := validator.MaxLength("name", e.Name); err != nil {
		return nil, err
	}
	return e.StudioEditFromDiff(orig, inputArgs)
}

func (e StudioEditDetailsInput) StudioEditFromDiff(orig Studio, inputArgs utils.ArgumentsQuery) (*StudioEditData, error) {
	newData := &StudioEdit{}
	oldData := &StudioEdit{}

	ed := editDiff{}
	if e.Name != nil || inputArgs.Field("name").IsNull() {
		oldData.Name, newData.Name = ed.string(&orig.Name, e.Name)
	}

	if e.ParentID != nil || inputArgs.Field("parent_id").IsNull() {
		oldData.ParentID, newData.ParentID = ed.nullUUID(orig.ParentStudioID, e.ParentID)
	}

	return &StudioEditData{
		New: newData,
		Old: oldData,
	}, nil
}

func (e StudioEditDetailsInput) StudioEditFromMerge(orig Studio, sources []uuid.UUID, inputArgs utils.ArgumentsQuery) (*StudioEditData, error) {
	data, err := e.StudioEditFromDiff(orig, inputArgs)
	data.MergeSources = sources

	return data, err
}

// StudioEditFromCreateChecked is StudioEditFromCreate with input length
// validation.
func (e StudioEditDetailsInput) StudioEditFromCreateChecked() (StudioEditData, error) {
	if err := validator.MaxLength("name", e.Name); err != nil {
		return StudioEditData{}, err
	}
	return e.StudioEditFromCreate(), nil
}

func (e StudioEditDetailsInput) StudioEditFromCreate() StudioEditData {
	newData := &StudioEdit{}

	ed := editDiff{}
	_, newData.Name = ed.string(nil, e.Name)
	_, newData.ParentID = ed.nullUUID(uuid.NullUUID{}, e.ParentID)

	return StudioEditData{
		New: newData,
	}
}

// SceneEditFromDiffChecked is SceneEditFromDiff with input length validation.
func (e SceneEditDetailsInput) SceneEditFromDiffChecked(orig Scene, inputArgs utils.ArgumentsQuery) (*SceneEditData, error) {
	if err := validator.MaxLength("title", e.Title); err != nil {
		return nil, err
	}
	return e.SceneEditFromDiff(orig, inputArgs)
}

func (e SceneEditDetailsInput) SceneEditFromDiff(orig Scene, inputArgs utils.ArgumentsQuery) (*SceneEditData, error) {
	if err := ValidateFuzzyString(e.Date); err != nil {
		return nil, err
	}

	newData := &SceneEdit{}
	oldData := &SceneEdit{}

	ed := editDiff{}
	if e.Title != nil || inputArgs.Field("title").IsNull() {
		oldData.Title, newData.Title = ed.string(orig.Title, e.Title)
	}
	if e.Details != nil || inputArgs.Field("details").IsNull() {
		oldData.Details, newData.Details = ed.string(orig.Details, e.Details)
	}
	if e.Date != nil || inputArgs.Field("date").IsNull() {
		oldData.Date, newData.Date = ed.string(orig.Date, e.Date)
	}
	if e.ProductionDate != nil || inputArgs.Field("production_date").IsNull() {
		oldData.ProductionDate, newData.ProductionDate = ed.string(orig.ProductionDate, e.ProductionDate)
	}
	if e.StudioID != nil || inputArgs.Field("studio_id").IsNull() {
		oldData.StudioID, newData.StudioID = ed.nullUUID(orig.StudioID, e.StudioID)
	}
	if e.Duration != nil || inputArgs.Field("duration").IsNull() {
		oldData.Duration, newData.Duration = ed.int(orig.Duration, e.Duration)
	}
	if e.Director != nil || inputArgs.Field("director").IsNull() {
		oldData.Director, newData.Director = ed.string(orig.Director, e.Director)
	}
	if e.Code != nil || inputArgs.Field("code").IsNull() {
		oldData.Code, newData.Code = ed.string(orig.Code, e.Code)
	}

	if err := applyProposals(newData, e); err != nil {
		return nil, err
	}

	return &SceneEditData{
		New: newData,
		Old: oldData,
	}, nil
}

// applyProposals stages the #25 inline-creation proposals onto the payload.
//
// ONLY ever writes to `New`, never to `Old`. The diff summary renders Old -> New, so a proposal showing
// up on both sides would read as "the studio existed and is being changed" rather than "the studio is
// being created" — which is the single most important thing a reviewer needs to know about it.
//
// `oldData` is untouched on purpose, and that also means a subsequent UPDATE edit (which diffs the
// proposal against itself) reports no change to it. That is correct: the proposal was made once, by
// the author who typed the name, and a revision that leaves it alone has not changed the proposal.
//
// REJECTED RATHER THAN PREFERRED, when both an ID and a proposal are sent for the same slot. Silently
// choosing one would let a client believe it had set a value it had not: an author whose form submits
// both (say, a stale `studio_id` left over from a previous suggestion) would get whichever branch ran
// first, and the other would vanish with no error. A scene edit is a proposal for a human to judge, so
// an ambiguous one is refused rather than guessed at.
var ErrStudioIdWithProposal = errors.New("studio_id and proposed_studio cannot both be set: the edit proposes one studio")

// ErrProposalNeedsName, because a proposal with a blank name is not a proposal: the entity would be
// created with no way for any client to refer to it, and `studios.name` / `tags.name` /
// `performers.name` are all NOT NULL. Catching it at submit time tells the author which field is wrong,
// instead of letting the edit fail at apply time on somebody else's watch.
var ErrProposalNeedsName = errors.New("a proposed studio, tag or performer needs a name")

func applyProposals(newData *SceneEdit, e SceneEditDetailsInput) error {
	// A studio is a SINGLE slot on a scene, so a proposal and an id cannot coexist. `studio_id: null`
	// is not a conflict — a client sending that is clearing the studio, which is a different edit.
	if e.ProposedStudio != nil {
		if e.StudioID != nil {
			return ErrStudioIdWithProposal
		}
		name := strings.TrimSpace(e.ProposedStudio.Name)
		if name == "" {
			return ErrProposalNeedsName
		}
		newData.ProposedStudio = &StudioProposal{
			Name: name,
			Urls: trimAll(e.ProposedStudio.Urls),
		}
	}

	// Tags and performers are LISTS on a scene, so a proposal is ADDITIVE with the ids: a scene may
	// name several tags and only one of them be new. Both are nil-checked rather than length-checked,
	// because gqlgen leaves an unsent list nil and an explicitly-empty one non-nil — and an author who
	// submits an empty list is proposing nothing either way, so both correctly stage nothing.
	for _, proposal := range e.ProposedTags {
		name := strings.TrimSpace(proposal.Name)
		if name == "" {
			return ErrProposalNeedsName
		}
		staged := TagProposal{Name: name}
		if proposal.Description != nil {
			staged.Description = *proposal.Description
		}
		newData.ProposedTags = append(newData.ProposedTags, staged)
	}

	for _, proposal := range e.ProposedPerformers {
		name := strings.TrimSpace(proposal.Name)
		if name == "" {
			return ErrProposalNeedsName
		}
		staged := PerformerProposal{
			Name:    name,
			Aliases: trimAll(proposal.Aliases),
			Urls:    trimAll(proposal.Urls),
		}
		if proposal.Gender != nil {
			gender := string(*proposal.Gender)
			staged.Gender = &gender
		}
		newData.ProposedPerformers = append(newData.ProposedPerformers, staged)
	}

	return nil
}

// trimAll drops empty entries AND surrounding whitespace, rather than trimming each in place and
// keeping the blanks. A form that submits a row the author cleared sends "", and an alias of "" in a
// proposal would create a performer whose alias column holds an empty string — which #90's own query
// has to NULLIF around to avoid matching every such performer. A URL is no different.
func trimAll(in []string) []string {
	var out []string
	for _, value := range in {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (e SceneEditDetailsInput) SceneEditFromMerge(orig Scene, sources []uuid.UUID, inputArgs utils.ArgumentsQuery) (*SceneEditData, error) {
	data, err := e.SceneEditFromDiff(orig, inputArgs)
	if err != nil {
		return nil, err
	}
	data.MergeSources = sources

	return data, nil
}

func (e SceneEditDetailsInput) SceneEditFromCreate(inputArgs utils.ArgumentsQuery) (*SceneEditData, error) {
	ret, err := e.SceneEditFromDiff(Scene{}, inputArgs)
	if err != nil {
		return nil, err
	}

	return &SceneEditData{
		New: ret.New,
	}, nil
}
