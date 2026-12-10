package alerts

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/cleanup"
)

// NotifyCleanupFailed tells channels that a cleanup plan's run failed, the
// way NotifyDeployFailed tells them about a deploy.
func (s *Service) NotifyCleanupFailed(ctx context.Context, channelIDs []uuid.UUID, failure cleanup.Failure) {
	s.notifyPlanFailed(ctx, channelIDs, Notification{
		State:      StateCleanupFailed,
		Kind:       StateCleanupFailed,
		ServerID:   failure.ServerID,
		ServerName: failure.ServerName,
		Message:    failure.Message,
		StartedAt:  s.now(),
		URL:        s.link("/cleanup"),
		Plan:       failure.PlanName,
	})
}

// notifyPlanFailed delivers a note about a plan's failed run to channels.
func (s *Service) notifyPlanFailed(ctx context.Context, channelIDs []uuid.UUID, note Notification) {
	rows, err := s.queries.ListAlertChannelsByIDs(ctx, channelIDs)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "listing the channels of a plan", slog.String("kind", note.Kind), slog.Any("error", err))
		}

		return
	}

	for _, row := range rows {
		config, err := s.openConfig(row.ConfigEnc)
		if err == nil {
			err = s.deliverWithRetries(ctx, row.Kind, config, note)
		}

		if err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "plan failure not delivered",
				slog.String("channel_id", row.ID.String()),
				slog.String("kind", row.Kind),
				slog.String("note", note.Kind),
				slog.Any("error", err),
			)
		}
	}
}

// cleanup.Notifier is what the cleanup service needs of alerts.
var _ cleanup.Notifier = (*Service)(nil)
