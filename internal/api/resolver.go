package api

import (
	"context"
	"encoding/json"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service"
	"github.com/stashapp/stash-box/internal/service/access"
)

type Resolver struct {
	services service.Factory
}

func NewResolver(fac service.Factory) *Resolver {
	return &Resolver{
		services: fac,
	}
}

func (r *Resolver) Mutation() models.MutationResolver {
	return &mutationResolver{r}
}

// IdentificationQuery carries `sourceLinks`, which takes the image address as an
// argument (SPEC §8). See gqlgen.yml: a bound field's arguments are parsed and
// then ignored, so the field is force-resolved.
func (r *Resolver) IdentificationQuery() models.IdentificationQueryResolver {
	return &identificationQueryResolver{r}
}
func (r *Resolver) Edit() models.EditResolver {
	return &editResolver{r}
}
func (r *Resolver) EditComment() models.EditCommentResolver {
	return &editCommentResolver{r}
}
func (r *Resolver) EditVote() models.EditVoteResolver {
	return &editVoteResolver{r}
}
func (r *Resolver) Performer() models.PerformerResolver {
	return &performerResolver{r}
}
func (r *Resolver) PerformerEdit() models.PerformerEditResolver {
	return &performerEditResolver{r}
}
func (r *Resolver) StudioEdit() models.StudioEditResolver {
	return &studioEditResolver{r}
}
func (r *Resolver) TagEdit() models.TagEditResolver {
	return &tagEditResolver{r}
}
func (r *Resolver) SceneEdit() models.SceneEditResolver {
	return &sceneEditResolver{r}
}
func (r *Resolver) Tag() models.TagResolver {
	return &tagResolver{r}
}
func (r *Resolver) TagCategory() models.TagCategoryResolver {
	return &tagCategoryResolver{r}
}
func (r *Resolver) OntologyVersion() models.OntologyVersionResolver {
	return &ontologyVersionResolver{r}
}

func (r *Resolver) SavedSearch() models.SavedSearchResolver {
	return &savedSearchResolver{r}
}
func (r *Resolver) Image() models.ImageResolver {
	return &imageResolver{r}
}
func (r *Resolver) ImageType() models.ImageTypeResolver {
	return &imageTypeResolver{r}
}
func (r *Resolver) Studio() models.StudioResolver {
	return &studioResolver{r}
}
func (r *Resolver) Scene() models.SceneResolver {
	return &sceneResolver{r}
}
func (r *Resolver) Site() models.SiteResolver {
	return &siteResolver{r}
}
func (r *Resolver) URL() models.URLResolver {
	return &urlResolver{r}
}
func (r *Resolver) ContentSource() models.ContentSourceResolver {
	return &contentSourceResolver{r}
}

// ContentSourceBlock returns the resolver for a block row's own fields (migration 134): the id
// conversion and the operator behind the decision.
func (r *Resolver) ContentSourceBlock() models.ContentSourceBlockResolver {
	return &contentSourceBlockResolver{r}
}

// LeaderboardEntry returns the resolver for a board row's own fields.
func (r *Resolver) LeaderboardEntry() models.LeaderboardEntryResolver {
	return &leaderboardEntryResolver{r}
}

// Vouch returns the resolver for a vouch's own fields.
func (r *Resolver) Vouch() models.VouchResolver {
	return &vouchResolver{r}
}

func (r *Resolver) User() models.UserResolver {
	return &userResolver{r}
}
func (r *Resolver) InviteKey() models.InviteKeyResolver {
	return &inviteKeyResolver{r}
}
func (r *Resolver) Query() models.QueryResolver {
	return &queryResolver{r}
}
func (r *Resolver) QueryPerformersResultType() models.QueryPerformersResultTypeResolver {
	return &queryPerformerResolver{r}
}
func (r *Resolver) QueryScenesResultType() models.QueryScenesResultTypeResolver {
	return &querySceneResolver{r}
}
func (r *Resolver) QueryEditsResultType() models.QueryEditsResultTypeResolver {
	return &queryEditResolver{r}
}
func (r *Resolver) Draft() models.DraftResolver {
	return &draftResolver{r}
}
func (r *Resolver) PerformerDraft() models.PerformerDraftResolver {
	return &performerDraftResolver{r}
}
func (r *Resolver) SceneDraft() models.SceneDraftResolver {
	return &sceneDraftResolver{r}
}
func (r *Resolver) QueryExistingSceneResult() models.QueryExistingSceneResultResolver {
	return &queryExistingSceneResolver{r}
}
func (r *Resolver) QueryExistingPerformerResult() models.QueryExistingPerformerResultResolver {
	return &queryExistingPerformerResolver{r}
}
func (r *Resolver) QueryNotificationsResult() models.QueryNotificationsResultResolver {
	return &queryNotificationsResolver{r}
}
func (r *Resolver) Notification() models.NotificationResolver {
	return &notificationResolver{r}
}
func (r *Resolver) QueryModAuditsResultType() models.QueryModAuditsResultTypeResolver {
	return &queryModAuditResolver{r}
}
func (r *Resolver) ModAudit() models.ModAuditResolver {
	return &modAuditResolver{r}
}
func (r *Resolver) QueryUnorganizedImagesResultType() models.QueryUnorganizedImagesResultTypeResolver {
	return &queryUnorganizedImagesResolver{r}
}
func (r *Resolver) UnorganizedImage() models.UnorganizedImageResolver {
	return &unorganizedImageResolver{r}
}
func (r *Resolver) ClusterSceneSubmission() models.ClusterSceneSubmissionResolver {
	return &clusterSceneSubmissionResolver{r}
}

type mutationResolver struct{ *Resolver }

type queryResolver struct{ *Resolver }

func (r *queryResolver) Version(ctx context.Context) (*models.Version, error) {
	version, githash, buildstamp := GetVersion()

	return &models.Version{
		Version:   version,
		Hash:      githash,
		BuildTime: buildstamp,
		BuildType: buildtype,
	}, nil
}

func (r *queryResolver) GetConfig(ctx context.Context) (*models.StashBoxConfig, error) {
	rules := access.CurrentRules()
	return &models.StashBoxConfig{
		HostURL:                    config.GetHostURL(),
		RequireInvite:              config.GetRequireInvite(),
		RequireActivation:          config.GetRequireActivation(),
		VotePromotionThreshold:     config.GetVotePromotionThreshold(),
		VoteApplicationThreshold:   config.GetVoteApplicationThreshold(),
		VotingPeriod:               config.GetVotingPeriod(),
		MinDestructiveVotingPeriod: config.GetMinDestructiveVotingPeriod(),
		VoteCronInterval:           config.GetVoteCronInterval(),
		GuidelinesURL:              config.GetGuidelinesURL(),
		RequireSceneDraft:          config.GetRequireSceneDraft(),
		EditUpdateLimit:            config.GetEditUpdateLimit(),
		RequireTagRole:             config.GetRequireTagRole(),
		EnableGenitalAttributes:    config.GetEnableGenitalAttributes(),
		PublicAccess:               config.GetPublicAccess(),
		AccessTier:                 access.TierName(access.Current()),
		Mau:                        int(access.CurrentState().MAU),
		InstanceID:                 config.GetInstanceID(),
		AgeGate:                    rules.AgeGate,
		ActivitySignal:             rules.Signal,
		WindowDays:                 rules.WindowDays,
		TierSource:                 rules.Source,
		Bounds:                     mustPolicyJSON(access.Boundaries()),
		AccessTiers:                mustPolicyJSON(access.Policies()),
		Enforcement:                mustPolicyJSON(access.CurrentEnforcement()),
	}, nil
}

// mustPolicyJSON turns config-shaped values into a client-parseable string. A
// struct of scalars and slices cannot fail to marshal; a panic here is a broken
// invariant, not an operator error.
func mustPolicyJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
