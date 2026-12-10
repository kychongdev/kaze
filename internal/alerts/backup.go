package alerts

import (
	"context"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/backup"
)

// NotifyBackupFailed tells channels that a backup plan's run failed, the
// way NotifyCleanupFailed tells them about a cleanup.
func (s *Service) NotifyBackupFailed(ctx context.Context, channelIDs []uuid.UUID, failure backup.Failure) {
	s.notifyPlanFailed(ctx, channelIDs, Notification{
		State:      StateBackupFailed,
		Kind:       StateBackupFailed,
		ServerID:   failure.ServerID,
		ServerName: failure.ServerName,
		Message:    failure.Message,
		StartedAt:  s.now(),
		URL:        s.link("/backups"),
		Plan:       failure.PlanName,
	})
}

// backup.Notifier is what the backup service needs of alerts.
var _ backup.Notifier = (*Service)(nil)
