// Package service provides a centralized service factory for database operations.
//
// Usage:
//
//	// Initialize the factory with a database pool
//	pool, err := pgxpool.New(context.Background(), databaseURL)
//	if err != nil {
//		log.Fatal(err)
//	}
//	factory := service.NewFactory(pool)
//
//	// Each service call creates a fresh querier instance
//	tagService := factory.Tag()
//	tag, err := tagService.FindByID(ctx, tagID)
//
//	userService := factory.User()
//	user, err := userService.FindByID(ctx, userID)
package service

import (
	"context"
	"fmt"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stashapp/stash-box/internal/email"
	"github.com/stashapp/stash-box/internal/image/croptemplate"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/authored"
	"github.com/stashapp/stash-box/internal/service/award"
	"github.com/stashapp/stash-box/internal/service/badge"
	"github.com/stashapp/stash-box/internal/service/collage"
	"github.com/stashapp/stash-box/internal/service/completion"
	"github.com/stashapp/stash-box/internal/service/directory"
	"github.com/stashapp/stash-box/internal/service/draft"
	"github.com/stashapp/stash-box/internal/service/edit"
	"github.com/stashapp/stash-box/internal/service/elo"
	"github.com/stashapp/stash-box/internal/service/federation"
	"github.com/stashapp/stash-box/internal/service/fingerprint"
	"github.com/stashapp/stash-box/internal/service/identification"
	"github.com/stashapp/stash-box/internal/service/image"
	"github.com/stashapp/stash-box/internal/service/imagetype"
	"github.com/stashapp/stash-box/internal/service/instance"
	"github.com/stashapp/stash-box/internal/service/invite"
	"github.com/stashapp/stash-box/internal/service/mod_audit"
	"github.com/stashapp/stash-box/internal/service/notification"
	"github.com/stashapp/stash-box/internal/service/performer"
	"github.com/stashapp/stash-box/internal/service/quest"
	"github.com/stashapp/stash-box/internal/service/recommend"
	"github.com/stashapp/stash-box/internal/service/review"
	"github.com/stashapp/stash-box/internal/service/scene"
	"github.com/stashapp/stash-box/internal/service/site"
	"github.com/stashapp/stash-box/internal/service/streak"
	"github.com/stashapp/stash-box/internal/service/studio"
	"github.com/stashapp/stash-box/internal/service/tag"
	"github.com/stashapp/stash-box/internal/service/theme"
	"github.com/stashapp/stash-box/internal/service/trust"
	"github.com/stashapp/stash-box/internal/service/user"
	"github.com/stashapp/stash-box/internal/service/usertoken"
	"github.com/stashapp/stash-box/internal/webhook"
)

// Factory provides access to all services with centralized database connection management
type Factory struct {
	db       *pgxpool.Pool
	withTxn  queries.WithTxnFunc
	emailMgr *email.Manager

	cropTemplates *croptemplate.Loader
}

// NewFactory creates a new service factory with the given database pool and email manager
func NewFactory(pool *pgxpool.Pool, emailMgr *email.Manager) *Factory {
	return &Factory{
		db:            pool,
		withTxn:       createWithTxnFunc(pool),
		emailMgr:      emailMgr,
		cropTemplates: croptemplate.NewLoader(),
	}
}

// Completion returns a CompletionService instance
func (f *Factory) Completion() *completion.Service {
	return completion.NewService(queries.New(f.db))
}

// Quest returns a QuestService instance.
//
// The name resolver is injected rather than imported because the completion
// service deliberately does not know about names -- it scores fields, and pulling
// entity names into it would make every score query load a join it does not need.
// So the quest package asks through a closure, and the factory is the one place
// that knows how to resolve a name for each type.
func (f *Factory) Quest() *quest.Service {
	return quest.NewService(f.Completion(), f.resolveEntityName)
}

// Authored returns an AuthoredService instance.
func (f *Factory) Authored() *authored.Service {
	return authored.NewService(queries.New(f.db), f.withTxn, f.Completion())
}

// resolveEntityName is the name lookup a quest's item carries.
//
// A missing name is not an error the quest layer should see: the id is still
// actionable and the name is only a display convenience, so a lookup failure
// yields ("", nil) and the item renders without a name rather than the quest
// failing to generate. A deleted or renamed entity is the ordinary case, not an
// exception.
func (f *Factory) resolveEntityName(ctx context.Context, entityType quest.EntityType, id uuid.UUID) (string, error) {
	q := queries.New(f.db)
	switch entityType {
	case completion.EntityPerformer:
		row, err := q.FindPerformer(ctx, id)
		if err != nil {
			return "", nil
		}
		return row.Name, nil
	case completion.EntityScene:
		row, err := q.FindScene(ctx, id)
		if err != nil {
			return "", nil
		}
		// Title is nullable -- an unidentified scene is exactly the case the
		// identification board exists for -- so it becomes an empty name rather
		// than a dereference of NULL.
		if row.Title == nil {
			return "", nil
		}
		return *row.Title, nil
	case completion.EntityStudio:
		row, err := q.FindStudio(ctx, id)
		if err != nil {
			return "", nil
		}
		return row.Name, nil
	case completion.EntitySite:
		// Sites have no single-row finder by bare id: the lookup the rest of the
		// codebase uses goes through the name index. Rather than reach past the
		// service layer into a different query just to decorate a quest item, the
		// site case resolves to an empty name -- which is what the quest already
		// renders when a name is unavailable, and the id is still actionable.
		//
		// Recorded as a gap rather than hidden: a site quest's items will read
		// "unnamed site #4821" until this is filled, and filling it properly
		// means deciding whether to add a by-id finder or resolve sites through
		// the site service.
		return "", nil
	case completion.EntityTag:
		row, err := q.FindTag(ctx, id)
		if err != nil {
			return "", nil
		}
		return row.Name, nil
	default:
		return "", nil
	}
}

// Identification returns an IdentificationService instance
func (f *Factory) Identification() *identification.Service {
	return identification.NewService(queries.New(f.db), f.withTxn)
}

// Collage returns a CollageService instance
func (f *Factory) Collage() *collage.Service {
	return collage.NewService(queries.New(f.db), f.withTxn)
}

// Elo returns an EloService instance
func (f *Factory) Elo() *elo.Elo {
	return elo.NewElo(queries.New(f.db), f.withTxn)
}

// Tag returns a TagService instance
func (f *Factory) Tag() *tag.Tag {
	return tag.NewTag(queries.New(f.db), f.withTxn)
}

// Theme returns the theme's governance service with persistence attached.
//
// SPEC 7.25.5. The Store is built here rather than in the resolver so that "is persistence
// wired" has exactly one answer in the codebase. A Service built by New() with no store still
// works -- the seven guards are pure policy -- but its proposals, delegations and audit trail
// live in process memory and a restart discards them, which breaks SPEC 7.25.5 guard 7. So the
// resolvers get the wired one.
//
// NewStore errors only on a nil querier, and f.db is never nil after NewFactory. The error is
// deliberately NOT swallowed: returning a nil *Service would turn a wiring mistake into a nil
// dereference at the first request, with nothing pointing at the cause.
func (f *Factory) Theme() (*theme.Service, error) {
	store, err := theme.NewStore(queries.New(f.db))
	if err != nil {
		return nil, fmt.Errorf("building the theme store: %w", err)
	}
	return theme.New().WithStore(store), nil
}

// Recommend returns a RecommendService instance.
//
// The querier is passed through because it is the only way to read a voter's trust inputs.
// Computing a trust weight without it would mean reimplementing elo.VoterWeight's rules, and a
// reimplemented trust weight can disagree with the one elo uses when recording a vote -- which
// would make an explanation disagree with the score it explains.
//
// Theme is built here rather than taken as a parameter so the recommender always sees the
// CURRENT theme: a recommender constructed against a stale vector would rank against taste the
// operator has already changed.
func (f *Factory) Recommend() (*recommend.Recommender, error) {
	themeService, err := f.Theme()
	if err != nil {
		return nil, err
	}
	return recommend.New(f.Elo(), themeService, queries.New(f.db))
}

// Directory returns the instance finder's service (SPEC 7.25.7).
//
// The error propagates rather than being swallowed, like Theme() and Recommend(): a nil
// *Service would turn a wiring mistake into a nil dereference at the first request, with
// nothing pointing at the cause.
func (f *Factory) Directory() (*directory.Service, error) {
	return directory.New(queries.New(f.db))
}

// Performer returns a PerformerService instance
func (f *Factory) Performer() *performer.Performer {
	return performer.NewPerformer(queries.New(f.db), f.withTxn)
}

// Scene returns a SceneService instance
func (f *Factory) Scene() *scene.Scene {
	return scene.NewScene(queries.New(f.db), f.withTxn)
}

// Studio returns a StudioService instance
func (f *Factory) Studio() *studio.Studio {
	return studio.NewStudio(queries.New(f.db), f.withTxn)
}

// User returns a UserService instance
func (f *Factory) User() *user.User {
	return user.NewUser(queries.New(f.db), f.withTxn, f.emailMgr)
}

// UserToken returns a UserTokenService instance
func (f *Factory) UserToken() *usertoken.UserToken {
	return usertoken.NewUserToken(queries.New(f.db), f.withTxn)
}

// Site returns a SiteService instance
func (f *Factory) Site() *site.Site {
	return site.NewSite(queries.New(f.db), f.withTxn)
}

// Edit returns an EditService instance
func (f *Factory) Edit() *edit.Edit {
	return edit.NewEdit(queries.New(f.db), f.withTxn, trust.NewTrust(queries.New(f.db), f.withTxn))
}

// Image returns an ImageService instance
func (f *Factory) Image() *image.Image {
	return image.NewImage(queries.New(f.db), f.withTxn)
}

// ImageType returns an ImageTypeService instance
func (f *Factory) ImageType() *imagetype.ImageType {
	return imagetype.NewImageType(queries.New(f.db), f.withTxn)
}

// Draft returns a DraftService instance
func (f *Factory) Draft() *draft.Draft {
	return draft.NewDraft(queries.New(f.db), f.withTxn)
}

// Notification returns a NotificationService instance
func (f *Factory) Notification() *notification.Notification {
	return notification.NewNotification(queries.New(f.db), f.withTxn)
}

func (f *Factory) Invite() *invite.Invite {
	return invite.NewInvite(queries.New(f.db), f.withTxn)
}

// Trust returns a TrustService instance
// Webhook returns a webhook.Service instance.
//
// Built lazily off the shared queries handle, like every other accessor here, because the
// webhook service is stateless apart from its queries and an http.Client it can be given
// later (WithClient, WithClock) for tests and for a configured transport.
func (f *Factory) Webhook() *webhook.Service {
	return webhook.NewService(queries.New(f.db))
}

// Award returns an AwardService instance.
//
// The webhook service is attached here, and this is the ONLY place the two are wired:
// before this, webhook.Service was fully implemented and completely unreachable --
// constructed by nothing, enqueued by nothing, dispatched by nothing. A service that
// exists and is never built is a feature that reads as done.
func (f *Factory) Award() *award.Service {
	return award.NewService(f.Trust(), f.Webhook())
}

// Review returns a review service instance.
func (f *Factory) Review() *review.Service {
	return review.NewService(queries.New(f.db))
}

// Streak returns a user's activity streak service.
func (f *Factory) Streak() *streak.Service {
	return streak.NewService(queries.New(f.db))
}

// Badges returns a user's derived badges.
//
// Not a method on the badge package because Derive is a PURE function of the
// rollup and needs no service of its own -- it takes trust.Totals and returns
// badges. The factory method is here so a resolver has one way to reach it that
// does not involve constructing the rollup by hand, and so the trust service it
// reads is the same object the rest of the app uses.
func (f *Factory) Badges(ctx context.Context, userID uuid.UUID) ([]badge.Badge, error) {
	totals, err := f.Trust().TotalsFor(ctx, userID)
	if err != nil {
		return nil, err
	}
	return badge.Derive(totals), nil
}

func (f *Factory) Trust() *trust.Trust {
	return trust.NewTrust(queries.New(f.db), f.withTxn)
}

// ModAudit returns a ModAuditService instance
func (f *Factory) ModAudit() *mod_audit.ModAuditService {
	return mod_audit.NewModAuditService(queries.New(f.db))
}

// Fingerprint returns a Fingerprint clustering service instance
func (f *Factory) Fingerprint() *fingerprint.Fingerprint {
	return fingerprint.New(queries.New(f.db))
}

// Federation returns the peer registry service instance.
//
// The second argument is a nil Resolver, which NewService deliberately replaces
// with the default resolver. That is the right wiring here because this is
// production: the registry must resolve DNS to decide whether a peer is safe to
// dial, and the injectable resolver exists so the REBINDING case is testable,
// not so production can run without resolution.
//
// Passing nil rather than importing net.DefaultResolver at the call site keeps
// the one place that knows how a live resolver is built inside the federation
// package, where ValidateBaseURL and netResolver live together.
func (f *Factory) Federation() *federation.Service {
	return federation.NewService(queries.New(f.db), nil)
}

// Instance returns the instance-identity and peer-relationship service (Phase 4
// Steps 1-2).
//
// One service covering both, because relationship rows reference instance rows
// and splitting them would mean two accessors holding the same pool for what is
// one small package.
//
// No resolver argument here, unlike Federation(): nothing in this package dials
// anything. The write-time address guard belongs to the federation package, and a
// second resolver here would be a second thing to keep in sync.
func (f *Factory) Instance() *instance.Service {
	return instance.NewService(queries.New(f.db))
}

// CropTemplates returns the shared crop template loader.
func (f *Factory) CropTemplates() *croptemplate.Loader {
	return f.cropTemplates
}
