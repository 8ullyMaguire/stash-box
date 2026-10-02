//go:build integration

package api_test

// PUBLIC ACCESS: the anonymous read surface must not panic, and must not leak.
//
// WHY THIS FILE MATTERS MORE THAN THE auth PACKAGE TESTS. Those prove IsRole GRANTS READ to an anonymous
// caller, which is where the design rests. Everything BELOW the directive had never been asked to cope with
// a user who does not exist, and enabling public access is exactly what makes it reachable. The deployed
// instance proved this the hard way: an anonymous queryScenes returned an internal system error, a nil
// pointer dereference, and its own stack named internal/service/scene/query.go:24.
//
// AND WORSE THAN THE PANIC: a few @hasRole(READ) queries are labelled READ while acting on the CURRENT USER.
// findDrafts is Draft().FindByUser(ctx, user.ID); queryNotifications passes currentUser.ID straight into the
// service with no ownership filter. A nil-safe fix there would have returned ANOTHER ACCOUNT'S DATA. So the
// property under test is not "no panic" -- it is no panic AND no per-account data.

import (
	"context"
	"net/http"
	"testing"

	"github.com/99designs/gqlgen/client"
	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/stashapp/stash-box/internal/api"
	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/dataloader"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
)

// anonymous turns the flag on for one test and restores it. Without the restore, one test would leave every
// later test in this package running against a public instance.
func anonymous(t *testing.T) {
	t.Helper()
	previous := config.C.PublicAccess
	config.C.PublicAccess = true
	t.Cleanup(func() { config.C.PublicAccess = previous })
}

// sceneBrowseInput is the minimal SceneQueryInput an anonymous visitor would send.
//
// A MAP rather than a generated struct, because gqlgen decodes into the keys the schema names and a map says
// so directly. It also keeps the test honest about what a browser actually sends -- the wire shape -- rather
// than the Go shape, which is a pointer-heavy thing no client ever sees.
func sceneBrowseInput() map[string]any {
	return map[string]any{"per_page": 5}
}

// An ANONYMOUS scene browse must return data. This is the exact request that panicked in production.
//
// Post and not MustPost: MustPost panics on a GraphQL error, and the failure being hunted here is itself a
// panic surfaced as an error, so MustPost would convert a reportable failure into an unreportable one.
func TestAnAnonymousSceneBrowseReturnsData(t *testing.T) {
	anonymous(t)

	// TWO RUNNERS, ON PURPOSE. The fixture is created through an admin because that is how the data comes to
	// exist -- a registered user contributed it -- and a visitor arrives afterwards to read it. One anonymous
	// runner cannot both set up and read, and using it for the fixture made three of these tests fail on
	// their own setup with an error about something unrelated.
	_, err := asAdmin(t).createTestScene(nil)
	require.NoError(t, err, "a scene to browse, created by a contributor")

	runner := asAnonymous(t)

	var resp struct {
		QueryScenes struct {
			Scenes []struct {
				ID          string  `json:"id"`
				Title       string  `json:"title"`
				ReleaseDate *string `json:"release_date"`
			}
		} `json:"queryScenes"`
	}

	postErr := runner.client.Post(`
		query AnonymousBrowse($input: SceneQueryInput!) {
			queryScenes(input: $input) { scenes { id title release_date } }
		}
	`, &resp, client.Var("input", sceneBrowseInput()))

	require.NoError(t, postErr,
		"anonymous read failed. TWO DIFFERENT FAILURES LAND HERE and `Post` returns both through one value: "+
			"a nil dereference (with public_access on, every @hasRole(READ) query is reachable with no user, "+
			"so GetCurrentUser(ctx).ID below the directive panics -- the service log names the frame), or a "+
			"DECODER error, which is this test's own response struct being wrong and says nothing about the "+
			"server. Read which one the message is before chasing a bug that is not there.")

	assert.NotEmpty(t, resp.QueryScenes.Scenes,
		"the browse must return actual scenes: satisfying the directive and then rendering an empty page is "+
			"still a failure for the visitor")
}

// The COUNT half of the same browse. QueryForPerformer and QueryCountForPerformer are separate functions with
// the identical fault, and a real client sends both -- fixing only the list would leave the panic one query
// away.
func TestAnAnonymousSceneCountDoesNotPanic(t *testing.T) {
	anonymous(t)

	_, err := asAdmin(t).createTestScene(nil)
	require.NoError(t, err)

	runner := asAnonymous(t)

	var resp struct {
		QueryScenes struct {
			Count int
		} `json:"queryScenes"`
	}

	postErr := runner.client.Post(`
		query AnonymousCount($input: SceneQueryInput!) {
			queryScenes(input: $input) { count }
		}
	`, &resp, client.Var("input", sceneBrowseInput()))

	require.NoError(t, postErr, "the count half of an anonymous browse must not panic")
	assert.Positive(t, resp.QueryScenes.Count, "and it must count the scene that was just created")
}

// THE LEAK TEST, and the reason this file exists rather than a panic-only test.
//
// findDrafts is @hasRole(READ) and returns Draft().FindByUser(ctx, user.ID). An anonymous caller must be
// REFUSED. An empty list would be wrong twice over: it asserts that nobody has drafts here, and it is the
// shape a naive uuid.Nil fix produces -- so this test is what separates refused from silently-answered-the-
// wrong-question.
func TestAnAnonymousCallerCannotListDrafts(t *testing.T) {
	anonymous(t)
	runner := asAnonymous(t)

	// A draft that DOES exist, so "empty because there are none" is not available as a false pass. Created by
	// an admin for the reason above: the fixture needs an identity to exist at all.
	_, err := asAdmin(t).createTestScene(nil)
	require.NoError(t, err)

	var resp struct {
		FindDrafts *[]struct {
			ID string
		} `json:"findDrafts"`
	}

	postErr := runner.client.Post(`query { findDrafts { id } }`, &resp)

	require.Error(t, postErr,
		"findDrafts returns the CURRENT user drafts and carries @hasRole(READ). With public_access on an "+
			"anonymous caller clears that directive, so this MUST be refused -- an empty list would disclose "+
			"that drafts exist and is exactly what a nil-UUID fix would return")
	assert.Contains(t, postErr.Error(), "not authorized",
		"and the refusal must be the authorization one, not a not-found or an internal error")
}

// The same argument for notifications, which are per-account with NO ownership filter downstream: whatever
// the service returns for the ID it is handed is the response.
func TestAnAnonymousCallerCannotReadNotifications(t *testing.T) {
	anonymous(t)
	runner := asAnonymous(t)

	var resp struct {
		QueryNotifications *struct {
			Count int
		} `json:"queryNotifications"`
	}

	postErr := runner.client.Post(`
		query AnonymousNotifications($input: QueryNotificationsInput!) {
			queryNotifications(input: $input) { count }
		}
	`, &resp, client.Var("input", map[string]any{"per_page": 5}))

	require.Error(t, postErr,
		"notifications are per-account and the service applies no ownership filter, so an anonymous caller "+
			"must be refused rather than handed an ID to query with")

	var unread struct {
		GetUnreadNotificationCount *struct {
			Total int
		} `json:"getUnreadNotificationCount"`
	}
	unreadErr := runner.client.Post(`query { getUnreadNotificationCount { total } }`, &unread)
	require.Error(t, unreadErr, "the unread count is per-account for the same reason")
}

// An anonymous write stays refused. The whole shape of the feature is reads yes and writes no, and a change
// that widened READ too far would show up here first.
func TestAnAnonymousWriteIsStillRefused(t *testing.T) {
	anonymous(t)
	runner := asAnonymous(t)

	var resp struct {
		TagCreate *struct {
			ID string
		} `json:"tagCreate"`
	}

	postErr := runner.client.Post(`
		mutation AnonymousWrite($input: TagCreateInput!) {
			tagCreate(input: $input) { id }
		}
	`, &resp, client.Var("input", map[string]any{"name": "anon-must-not-persist"}))

	require.Error(t, postErr, "public_access grants READ only; a write must still require an account")
	assert.Contains(t, postErr.Error(), "not authorized",
		"and with the authorization error, so a client can tell it needs to log in")
}

// asAnonymous builds a test runner with NO authenticated user: the context `server.go` produces for a request
// with no session.
//
// THE HARNESS HAS NO EXISTING WAY TO DO THIS, which is why the first version of these tests was meaningless.
// `createTestRunner` always injects `auth.ContextUser` and `auth.ContextRoles`, so `asAdmin(t)` is
// authenticated no matter what `config.C.PublicAccess` says: `findDrafts` returned an empty list instead of
// an error, and the write test was refused for want of MODIFY rather than for want of an identity. Neither
// was the property under test.
//
// A missing user is also the ONLY way to make the panic real. `config.C.PublicAccess` alone decides whether
// `IsRole` grants READ, but a context that still carries an admin never reaches the nil dereference, so a
// test that only toggles the flag is testing the directive and not the feature.
//
// STRUCTURALLY IDENTICAL to `createTestRunner` except for the two absent identity values. The dataloader
// context is kept deliberately: per-request infrastructure, not identity.
//
// Mirrors `server.go`: with no session `getUserAndRoles` returns (nil, nil, nil), so `ContextUser` is absent
// and `ContextRoles` is nil.
func asAnonymous(t *testing.T) *testRunner {
	t.Helper()

	// THE HARNESS'S OWN CONSTRUCTION, with the identity values omitted. `api.Start` is not what the tests
	// use -- it wires the full HTTP server and takes an embed.FS -- so this mirrors `createTestRunner` directly.
	// ONE factory, reused for both the resolver and the handler, exactly as createTestRunner does it.
	//
	// Calling dbtest.Factory() twice (which this helper did first) rebuilds database state twice in one test,
	// and against a shared test database that tore down the performers table underneath eight unrelated quest
	// tests. They failed with relation "performers" does not exist, which reads like a schema bug and is
	// actually a fixture bug. The harness calls it once; so does this now.
	factory := dbtest.Factory()

	resolver := api.NewResolver(*factory)
	gqlHandler := handler.NewDefaultServer(models.NewExecutableSchema(models.Config{
		Resolvers: resolver,
		Directives: models.DirectiveRoot{
			IsUserOwner: api.IsUserOwnerDirective,
			HasRole:     api.HasRoleDirective,
		},
	}))

	var handlerFunc http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {
		// NO auth.ContextUser and NO auth.ContextRoles. That absence IS the subject of this file.
		ctx := context.TODO()
		ctx = context.WithValue(ctx, dataloader.GetLoadersKey(), dataloader.GetLoaders(ctx, *factory))
		ctx = graphql.WithOperationContext(ctx, &graphql.OperationContext{})

		r = r.WithContext(ctx)
		gqlHandler.ServeHTTP(w, r)
	}

	c := client.New(handlerFunc)

	ctx := context.TODO()
	ctx = context.WithValue(ctx, dataloader.GetLoadersKey(), dataloader.GetLoaders(ctx, *factory))
	ctx = graphql.WithOperationContext(ctx, &graphql.OperationContext{})

	return &testRunner{
		t:        t,
		client:   &graphqlClient{c},
		resolver: *resolver,
		ctx:      ctx,
	}
}
