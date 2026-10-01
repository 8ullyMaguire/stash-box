package cron

import (
	"context"

	"time"

	"github.com/robfig/cron/v3"
	"go.opentelemetry.io/otel"
	"golang.org/x/sync/semaphore"

	"github.com/stashapp/stash-box/internal/autocert"
	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/service"
	"github.com/stashapp/stash-box/internal/tracing"
	"github.com/stashapp/stash-box/pkg/logger"
)

const tracerName = "github.com/stashapp/stash-box/internal/cron"

// webhookDispatchBatch bounds one tick.
//
// Bounded because Dispatch delivers SERIALLY and each attempt can block on a remote
// endpoint that accepts the connection and then stalls. Unbounded, one slow endpoint
// would hold the semaphore until it finished and the queue would stop draining for
// EVERY subscriber rather than for the slow one.
//
// 100 is generous for a minute tick and small enough that a wedged endpoint delays
// the tail by seconds rather than minutes.
const webhookDispatchBatch = 100

var sem = semaphore.NewWeighted(1)

type Cron struct {
	fac service.Factory
}

// processEdits runs at set intervals and closes edits where the voting period has ended,
// either by applying the edit if enough positive votes have been cast, or by rejecting it.
func (c Cron) processEdits() {
	if !sem.TryAcquire(1) {
		logger.Debug("Edit cronjob failed to start, already running.")
		return
	}
	defer sem.Release(1)

	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.processEdits")
	defer span.End()

	closedEdits, err := c.fac.Edit().CloseCompleted(ctx)
	tracing.RecordError(span, err)
	if err != nil {
		logger.Errorf("Error processing edits: %s", err)
	}

	// Trigger notifications for all closed edits
	for _, edit := range closedEdits {
		c.fac.Notification().OnApplyEdit(ctx, edit)
	}
}

// dispatchWebhooks delivers queued webhook payloads to their endpoints.
//
// THE OTHER HALF OF GATE 10, and without it the first half is theatre. Enqueue writes
// webhook_deliveries rows; nothing else in the box ever read them, so a subscriber would
// have registered, received no error, and silently never been called -- the worst failure
// mode for a notification feature, because it looks like working.
//
// THE SEMAPHORE IS NOT DECORATIVE. The claim query is FOR UPDATE SKIP LOCKED precisely so
// TWO INSTANCES of this box do not both take the same row, which is what makes the feature
// correct on a second replica; the semaphore only stops ONE replica overlapping itself.
// Both layers are load-bearing and they are not redundant.
//
// THE INTERVAL IS 1m, matching the other minute-scale jobs. A completion notification that
// arrives an hour late is a changelog entry, so the tick has to be fast enough for the
// payload to mean anything -- and the retry backoff inside the service handles a
// subscriber that is down, so a tight tick costs nothing when things are healthy.
func (c Cron) dispatchWebhooks() {
	if !sem.TryAcquire(1) {
		logger.Debug("Webhook cronjob failed to start, already running.")
		return
	}
	defer sem.Release(1)

	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.dispatchWebhooks")
	defer span.End()

	result, err := c.fac.Webhook().Dispatch(ctx, time.Now(), webhookDispatchBatch)
	tracing.RecordError(span, err)
	if err != nil {
		logger.Errorf("Error dispatching webhooks: %s", err)
		return
	}

	// Info only when something happened. A tick that attempts nothing is the normal case
	// on a quiet box, and a line per minute for a no-op trains an operator to ignore this
	// file -- which is how a genuinely stuck queue gets missed.
	if result.Attempted > 0 {
		logger.Infof("Webhooks: attempted %d, delivered %d, retried %d, abandoned %d",
			result.Attempted, result.Delivered, result.Retried, result.Abandoned)
	}
}

func (c Cron) cleanDrafts() {
	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.cleanDrafts")
	defer span.End()

	err := c.fac.Draft().DeleteExpired(ctx)
	tracing.RecordError(span, err)
	if err != nil {
		logger.Errorf("Error cleaning drafts: %s", err)
	}
}

func (c Cron) cleanTokens() {
	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.cleanTokens")
	defer span.End()

	err := c.fac.UserToken().DestroyExpired(ctx)
	tracing.RecordError(span, err)
	if err != nil {
		logger.Errorf("Error cleaning user tokens: %s", err)
	}
}

func (c Cron) cleanInvites() {
	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.cleanInvites")
	defer span.End()

	err := c.fac.Invite().DestroyExpired(ctx)
	tracing.RecordError(span, err)
	if err != nil {
		logger.Errorf("Error cleaning invites: %s", err)
	}
}

func (c Cron) cleanNotifications() {
	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.cleanNotifications")
	defer span.End()

	err := c.fac.Notification().DestroyExpired(ctx)
	tracing.RecordError(span, err)
	if err != nil {
		logger.Errorf("Error cleaning notifications: %s", err)
	}
}

func (c Cron) refreshPopularityTrending() {
	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.refreshPopularityTrending")
	defer span.End()

	if err := c.fac.Scene().RefreshPopularityTrending(ctx); err != nil {
		tracing.RecordError(span, err)
		logger.Errorf("Error refreshing scene popularity trending: %s", err)
	}
}

func (c Cron) refreshPopularityAllTime() {
	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.refreshPopularityAllTime")
	defer span.End()

	if err := c.fac.Scene().RefreshPopularityAllTime(ctx); err != nil {
		tracing.RecordError(span, err)
		logger.Errorf("Error refreshing scene popularity all_time: %s", err)
	}
	if err := c.fac.Performer().RefreshPopularityAllTime(ctx); err != nil {
		tracing.RecordError(span, err)
		logger.Errorf("Error refreshing performer popularity all_time: %s", err)
	}
}

func (c Cron) cleanImageAudits() {
	retentionDays := config.GetImageAuditRetentionDays()
	if retentionDays <= 0 {
		return
	}

	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.cleanImageAudits")
	defer span.End()

	err := c.fac.Image().DeleteExpiredAudits(ctx, retentionDays)
	tracing.RecordError(span, err)
	if err != nil {
		logger.Errorf("Error cleaning image audit logs: %s", err)
	}
}

func (c Cron) cleanModAudits() {
	retentionDays := config.GetModAuditRetentionDays()
	if retentionDays <= 0 {
		return
	}

	ctx, span := otel.Tracer(tracerName).Start(context.Background(), "cron.cleanModAudits")
	defer span.End()

	err := c.fac.ModAudit().DeleteExpired(ctx, retentionDays)
	tracing.RecordError(span, err)
	if err != nil {
		logger.Errorf("Error cleaning mod audit logs: %s", err)
	}
}

func Init(fac service.Factory) {
	c := cron.New()
	cronJobs := Cron{fac}

	_, err := c.AddFunc("@every 5m", cronJobs.cleanDrafts)
	if err != nil {
		panic(err.Error())
	}

	_, err = c.AddFunc("@every 1m", cronJobs.cleanTokens)
	if err != nil {
		panic(err.Error())
	}

	_, err = c.AddFunc("@every 1m", cronJobs.dispatchWebhooks)
	if err != nil {
		panic(err.Error())
	}

	_, err = c.AddFunc("@every 60m", cronJobs.cleanNotifications)
	if err != nil {
		panic(err.Error())
	}

	_, err = c.AddFunc("@every 60m", cronJobs.cleanInvites)
	if err != nil {
		panic(err.Error())
	}

	_, err = c.AddFunc("@every 12h", cronJobs.cleanModAudits)
	if err != nil {
		panic(err.Error())
	}

	_, err = c.AddFunc("@every 12h", cronJobs.cleanImageAudits)
	if err != nil {
		panic(err.Error())
	}

	_, err = c.AddFunc("@every 1h", cronJobs.refreshPopularityTrending)
	if err != nil {
		panic(err.Error())
	}

	_, err = c.AddFunc("@daily", cronJobs.refreshPopularityAllTime)
	if err != nil {
		panic(err.Error())
	}

	if config.GetAutocertConfig() != nil {
		_, err = c.AddFunc("@daily", autocert.CheckAndRenew)
		if err != nil {
			panic(err.Error())
		}
	}

	interval := config.GetVoteCronInterval()
	if interval != "" {
		_, err := c.AddFunc("@every "+config.GetVoteCronInterval(), cronJobs.processEdits)
		if err != nil {
			panic(err.Error())
		}

		c.Start()
		logger.Debugf("Edit cronjob initialized to run every %s", interval)
	}
}
