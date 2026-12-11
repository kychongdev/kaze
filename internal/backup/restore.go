package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kychongdev/kaze/internal/audit"
	"github.com/kychongdev/kaze/internal/fleet"
	"github.com/kychongdev/kaze/internal/serverjob"
	"github.com/kychongdev/kaze/internal/store"
	"github.com/kychongdev/kaze/internal/tunnel"
)

// RestoreAuditAction is what a restore is written to the audit log as when
// it ends.
const RestoreAuditAction = "volume.restore"

// Backup is one backup of one volume, as it is in the storage.
type Backup struct {
	ID            uuid.UUID
	DestinationID uuid.UUID
	PlanID        *uuid.UUID
	RunID         *uuid.UUID
	ServerID      *uuid.UUID
	ServerName    string
	GroupID       *uuid.UUID
	Volume        string
	Key           string
	Size          int64
	CreatedAt     time.Time
}

// Filter narrows down ListBackups.
type Filter struct {
	AllGroups bool
	GroupIDs  []uuid.UUID
	PlanID    *uuid.UUID
	ServerID  *uuid.UUID
	BeforeID  *uuid.UUID
	Limit     int
}

// Restore is a backup copied into a volume.
type Restore struct {
	ID         uuid.UUID
	BackupID   *uuid.UUID
	FromVolume string
	FromServer string
	ServerID   *uuid.UUID
	ServerName string
	GroupID    *uuid.UUID
	Volume     string
	Overwrite  bool
	UserID     *uuid.UUID
	StartedAt  time.Time
	// EndedAt is nil while the restore goes on.
	EndedAt *time.Time
	Size    int64
	Error   *string
}

// RestoreParams say where a backup goes.
type RestoreParams struct {
	BackupID uuid.UUID
	ServerID uuid.UUID
	Volume   string
	// Overwrite replaces what an existing volume holds.
	Overwrite bool
}

// ListBackups returns backups, newest first.
func (s *Service) ListBackups(ctx context.Context, filter Filter) ([]Backup, error) {
	params := store.ListBackupsParams{
		AllGroups: filter.AllGroups,
		GroupIds:  filter.GroupIDs,
		PlanID:    filter.PlanID,
		ServerID:  filter.ServerID,
		MaxRows:   pageSize(filter.Limit),
	}

	if params.GroupIds == nil {
		params.GroupIds = []uuid.UUID{}
	}

	if filter.BeforeID != nil {
		before, err := s.queries.GetBackup(ctx, *filter.BeforeID)
		if err != nil {
			return nil, notFoundOr(err, "getting backup")
		}

		params.BeforeCreatedAt = &before.CreatedAt
		params.BeforeID = &before.ID
	}

	rows, err := s.queries.ListBackups(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("listing backups: %w", err)
	}

	backups := make([]Backup, 0, len(rows))
	for _, row := range rows {
		backups = append(backups, toBackup(row))
	}

	return backups, nil
}

// GetBackup returns one backup.
func (s *Service) GetBackup(ctx context.Context, id uuid.UUID) (Backup, error) {
	row, err := s.queries.GetBackup(ctx, id)
	if err != nil {
		return Backup{}, notFoundOr(err, "getting backup")
	}

	return toBackup(row), nil
}

// StartRestore starts copying a backup into a volume of a server, and
// returns at once. The restore goes on after ctx ends; ListRestores says
// how it went.
func (s *Service) StartRestore(ctx context.Context, params RestoreParams, userID *uuid.UUID) (Restore, error) {
	params.Volume = strings.TrimSpace(params.Volume)
	if !volumePattern.MatchString(params.Volume) {
		return Restore{}, invalid("Enter a volume name: letters, digits, dots, dashes and underscores.")
	}

	backup, err := s.queries.GetBackup(ctx, params.BackupID)
	if err != nil {
		return Restore{}, notFoundOr(err, "getting backup")
	}

	server, err := s.fleet.GetServer(ctx, params.ServerID)
	if errors.Is(err, fleet.ErrServerNotFound) {
		return Restore{}, invalid("The server does not exist anymore.")
	}

	if err != nil {
		return Restore{}, fmt.Errorf("getting the server of a restore: %w", err)
	}

	if err := s.canRestoreOn(server.ID); err != nil {
		return Restore{}, err
	}

	done, err := s.holdForRestore(server.ID, params.Overwrite)
	if err != nil {
		return Restore{}, err
	}

	isHandedOn := false

	defer func() {
		if !isHandedOn {
			done()
		}
	}()

	_, storage, identity, err := s.openDestination(ctx, backup.DestinationID)
	if err != nil {
		return Restore{}, err
	}

	row, err := s.queries.StartBackupRestore(ctx, store.StartBackupRestoreParams{
		ID:         uuid.Must(uuid.NewV7()),
		BackupID:   &backup.ID,
		FromVolume: backup.Volume,
		FromServer: backup.ServerName,
		ServerID:   &server.ID,
		ServerName: server.Name,
		GroupID:    &server.GroupID,
		Volume:     params.Volume,
		Overwrite:  params.Overwrite,
		UserID:     userID,
	})
	if store.IsUniqueViolation(err) {
		return Restore{}, invalid("A restore into this volume is going on. Wait for it to end.")
	}

	if err != nil {
		return Restore{}, fmt.Errorf("writing down a restore: %w", err)
	}

	restore := toRestore(row)
	header := tunnel.RestoreHeader{
		Storage:     storage,
		Identity:    identity,
		Key:         backup.ObjectKey,
		Volume:      params.Volume,
		Overwrite:   params.Overwrite,
		HelperImage: s.helperImage,
	}

	isHandedOn = true

	s.workers.Go(func() {
		defer done()

		s.restore(context.WithoutCancel(ctx), restore, header)
	})

	return restore, nil
}

// holdForRestore keeps a server for a restore: no backup run copies a
// volume while it is written, and no cleanup runs. A restore that
// replaces a volume stops its containers, so it keeps Compose actions off
// the server too. Call done when the restore ends.
func (s *Service) holdForRestore(serverID uuid.UUID, stopsContainers bool) (done func(), err error) {
	if !s.claim(serverID, false) {
		return nil, invalid("A backup or another restore is running on this server. Try again when it is done.")
	}

	ended, isStarted := s.startJob(serverID, stopsContainers)
	if !isStarted {
		s.release(serverID)

		if s.jobs.HeldBy(serverID) == serverjob.Cleanup {
			return nil, invalid("A cleanup is running on this server. Try again when it is done.")
		}

		return nil, invalid("A Compose action is running on this server, and replacing a volume stops its containers. Try again when it is done.")
	}

	return func() {
		ended()
		s.release(serverID)
		s.wakeUp()
	}, nil
}

// canRestoreOn says why a server cannot take a restore now.
func (s *Service) canRestoreOn(serverID uuid.UUID) error {
	version, isConnected := s.agents.Protocol(serverID)

	switch {
	case !isConnected:
		return invalid("The server's agent is not connected.")
	case version < tunnel.ProtocolBackups:
		return invalid(reasonTooOld)
	}

	return nil
}

// restore runs one restore on its agent and writes down how it ended.
func (s *Service) restore(ctx context.Context, restore Restore, header tunnel.RestoreHeader) {
	ctx, cancel := context.WithTimeout(ctx, s.runLimit)
	defer cancel()

	result, err := askAgent(ctx, func() (net.Conn, error) {
		return s.agents.OpenRestore(ctx, *restore.ServerID, header)
	}, tunnel.ReadRestoreResult)

	var reason *string

	switch {
	case err != nil:
		words := s.reasonOf(ctx, err)
		reason = &words
	case result.Error != "":
		words := capitalize(result.Error)
		reason = &words
	}

	row, err := s.queries.FinishBackupRestore(context.WithoutCancel(ctx), store.FinishBackupRestoreParams{
		ID:    restore.ID,
		Size:  result.Size,
		Error: reason,
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "writing down how a restore ended", slog.Any("error", err))

		return
	}

	ended := toRestore(row)

	outcome := audit.ResultOK
	detail := map[string]any{
		"volume":      ended.Volume,
		"overwrite":   ended.Overwrite,
		"from_volume": ended.FromVolume,
		"from_server": ended.FromServer,
		"size":        ended.Size,
	}

	if reason != nil {
		outcome = audit.ResultError
		detail["error"] = *reason
	}

	s.audit.Record(context.WithoutCancel(ctx), audit.Entry{
		UserID:   ended.UserID,
		Action:   RestoreAuditAction,
		GroupID:  ended.GroupID,
		ServerID: ended.ServerID,
		Target:   "volume:" + ended.Volume,
		Detail:   detail,
		Result:   outcome,
	})
}

// ListRestores returns the restores of the groups given, newest first.
func (s *Service) ListRestores(ctx context.Context, allGroups bool, groupIDs []uuid.UUID, limit int) ([]Restore, error) {
	if groupIDs == nil {
		groupIDs = []uuid.UUID{}
	}

	rows, err := s.queries.ListBackupRestores(ctx, store.ListBackupRestoresParams{
		AllGroups: allGroups,
		GroupIds:  groupIDs,
		MaxRows:   pageSize(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("listing restores: %w", err)
	}

	restores := make([]Restore, 0, len(rows))
	for _, row := range rows {
		restores = append(restores, toRestore(row))
	}

	return restores, nil
}

// GetRestore returns one restore.
func (s *Service) GetRestore(ctx context.Context, id uuid.UUID) (Restore, error) {
	row, err := s.queries.GetBackupRestore(ctx, id)
	if err != nil {
		return Restore{}, notFoundOr(err, "getting restore")
	}

	return toRestore(row), nil
}

func toBackup(row store.Backup) Backup {
	return Backup{
		ID:            row.ID,
		DestinationID: row.DestinationID,
		PlanID:        row.PlanID,
		RunID:         row.RunID,
		ServerID:      row.ServerID,
		ServerName:    row.ServerName,
		GroupID:       row.GroupID,
		Volume:        row.Volume,
		Key:           row.ObjectKey,
		Size:          row.Size,
		CreatedAt:     row.CreatedAt,
	}
}

func toRestore(row store.BackupRestore) Restore {
	return Restore{
		ID:         row.ID,
		BackupID:   row.BackupID,
		FromVolume: row.FromVolume,
		FromServer: row.FromServer,
		ServerID:   row.ServerID,
		ServerName: row.ServerName,
		GroupID:    row.GroupID,
		Volume:     row.Volume,
		Overwrite:  row.Overwrite,
		UserID:     row.UserID,
		StartedAt:  row.StartedAt,
		EndedAt:    row.EndedAt,
		Size:       row.Size,
		Error:      row.Error,
	}
}
