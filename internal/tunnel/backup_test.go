package tunnel

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validBackup() BackupHeader {
	return BackupHeader{
		Storage:     Storage{Endpoint: "s3.example.com", Secure: true, Bucket: "b", AccessKey: "a", SecretKey: "s"},
		Recipient:   "age1pq1qqqq",
		Volumes:     []BackupVolume{{Volume: "shop_db", Key: "kaze/x/shop_db/1.tar.zst.age"}},
		Mode:        BackupWhileRunning,
		HelperImage: "busybox:1.37",
	}
}

func TestBackupHeader_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		change  func(h *BackupHeader)
		isValid bool
	}{
		{name: "valid", change: func(*BackupHeader) {}, isValid: true},
		{name: "no bucket", change: func(h *BackupHeader) { h.Storage.Bucket = "" }},
		{name: "not an age key", change: func(h *BackupHeader) { h.Recipient = "ssh-ed25519 x" }},
		{name: "no volumes", change: func(h *BackupHeader) { h.Volumes = nil }},
		{name: "bad volume", change: func(h *BackupHeader) { h.Volumes[0].Volume = "../etc" }},
		{name: "unknown mode", change: func(h *BackupHeader) { h.Mode = "freeze" }},
		{name: "command without container", change: func(h *BackupHeader) { h.Mode = BackupRunCommand; h.Command = "pg_dump" }},
		{
			name: "command",
			change: func(h *BackupHeader) {
				h.Mode, h.Container, h.Command = BackupRunCommand, "shop-db-1", "pg_dumpall > /data/dump.sql"
			},
			isValid: true,
		},
		{name: "bad image", change: func(h *BackupHeader) { h.HelperImage = "a b" }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			header := validBackup()
			test.change(&header)

			err := header.Validate()
			if test.isValid {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrInvalidBackup)
			}
		})
	}
}

func TestRestoreHeader_Validate(t *testing.T) {
	t.Parallel()

	header := RestoreHeader{
		Storage:     validBackup().Storage,
		Identity:    "AGE-SECRET-KEY-PQ-1XYZ",
		Key:         "k",
		Volume:      "shop_db",
		HelperImage: "busybox:1.37",
	}
	require.NoError(t, header.Validate())

	header.Identity = "age1pq1qqqq"
	require.ErrorIs(t, header.Validate(), ErrInvalidBackup)
}

func TestBackupResult_RoundTrip(t *testing.T) {
	t.Parallel()

	var buffer bytes.Buffer

	sent := BackupResult{Volumes: []VolumeResult{{Volume: "a", Size: 42}, {Volume: "b", Error: "no such volume"}}}
	require.NoError(t, WriteBackupResult(&buffer, sent))

	got, err := ReadBackupResult(&buffer)
	require.NoError(t, err)
	assert.Equal(t, sent, got)

	buffer.Reset()
	require.NoError(t, WriteRestoreResult(&buffer, RestoreResult{Error: strings.Repeat("x", maxBackupResultBytes)}))

	restored, err := ReadRestoreResult(&buffer)
	require.NoError(t, err)
	assert.Contains(t, restored.Error, "agent's log")
}
