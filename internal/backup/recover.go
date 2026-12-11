package backup

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"github.com/kychongdev/kaze/internal/bucket"
	"github.com/kychongdev/kaze/internal/store"
)

// RecoverInterrupted records the backups that the runs EndInterrupted
// ended had stored before Kaze stopped. Run calls it first; tests call it
// themselves.
func (s *Service) RecoverInterrupted(ctx context.Context) {
	s.runningMu.Lock()
	rows := s.interrupted
	s.interrupted = nil
	s.runningMu.Unlock()

	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}

		if row.DestinationID == nil {
			continue
		}

		place := runPlace{
			runID:         row.ID,
			planID:        row.PlanID,
			serverID:      row.ServerID,
			serverName:    row.ServerName,
			groupID:       row.GroupID,
			destinationID: *row.DestinationID,
		}

		if err := json.Unmarshal(row.Planned, &place.planned); err != nil || len(place.planned) == 0 {
			continue
		}

		found := s.findStored(ctx, place)

		var size int64
		for _, backup := range found {
			size += backup.size
		}

		if size > 0 {
			if err := s.queries.AddBackupRunSize(ctx, store.AddBackupRunSizeParams{ID: row.ID, Size: size}); err != nil {
				s.logger.ErrorContext(ctx, "adding the backups found to an interrupted run", slog.Any("error", err))
			}
		}
	}
}

// findStored looks in the storage for the backups a run asked for and
// that are not written down yet, and writes down those that are there:
// an object exists only once its upload completed. The planned volumes
// come from place, or from the run when place has none.
func (s *Service) findStored(ctx context.Context, place runPlace) []made {
	ctx = context.WithoutCancel(ctx)

	if len(place.planned) == 0 {
		row, err := s.queries.GetBackupRun(ctx, place.runID)
		if err != nil {
			s.logger.ErrorContext(ctx, "reading what a backup run asked for", slog.Any("error", err))

			return nil
		}

		if err := json.Unmarshal(row.Planned, &place.planned); err != nil {
			return nil
		}
	}

	known, err := s.queries.ListBackupKeysOfRun(ctx, &place.runID)
	if err != nil {
		s.logger.ErrorContext(ctx, "listing the backups of a run", slog.Any("error", err))

		return nil
	}

	_, storage, _, err := s.openDestination(ctx, place.destinationID)
	if err != nil {
		s.logger.ErrorContext(ctx, "opening a destination to find stored backups", slog.Any("error", err))

		return nil
	}

	open, err := bucket.Open(storage)
	if err != nil {
		return nil
	}

	var found []made

	for _, volume := range place.planned {
		if slices.Contains(known, volume.Key) {
			continue
		}

		lookup, cancel := context.WithTimeout(ctx, deleteTimeout)
		size, err := open.Size(lookup, volume.Key)

		cancel()

		if errors.Is(err, bucket.ErrNotFound) {
			continue
		}

		if err != nil {
			s.logger.WarnContext(ctx, "looking for a stored backup", slog.String("volume", volume.Volume), slog.Any("error", err))

			continue
		}

		backup := made{volume: volume.Volume, key: volume.Key, size: size}
		if err := s.addBackup(ctx, place, backup); err != nil {
			s.logger.ErrorContext(ctx, "writing down a backup found in the storage", slog.Any("error", err))

			continue
		}

		found = append(found, backup)
	}

	return found
}
