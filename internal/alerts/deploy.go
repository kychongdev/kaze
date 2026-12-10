package alerts

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/compose"
)

// NotifyDeployFailed tells channels that a deploy hook's run failed. It
// tries each channel as an alert is tried, and logs what it could not
// deliver: nobody waits for the answer, and a failed deploy is not kept to
// be sent after a restart.
func (s *Service) NotifyDeployFailed(ctx context.Context, channelIDs []uuid.UUID, failure compose.DeployFailure) {
	rows, err := s.queries.ListAlertChannelsByIDs(ctx, channelIDs)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "listing the channels of a deploy hook", slog.Any("error", err))
		}

		return
	}

	note := Notification{
		State:      StateDeployFailed,
		Kind:       StateDeployFailed,
		ServerID:   failure.ServerID,
		ServerName: failure.ServerName,
		Message:    failure.Message,
		StartedAt:  s.now(),
		URL:        s.link("/servers/" + failure.ServerID.String() + "/compose/" + failure.Project),
		Project:    failure.Project,
		Hook:       failure.Hook,
	}

	for _, row := range rows {
		config, err := s.openConfig(row.ConfigEnc)
		if err == nil {
			err = s.deliverWithRetries(ctx, row.Kind, config, note)
		}

		if err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "deploy failure not delivered",
				slog.String("channel_id", row.ID.String()),
				slog.String("kind", row.Kind),
				slog.Any("error", err),
			)
		}
	}
}

// compose.Notifier is what the Compose service needs of alerts.
var _ compose.Notifier = (*Service)(nil)
