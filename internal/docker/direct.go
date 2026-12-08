package docker

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

// Direct is a Connector for one server whose Docker daemon Kaze reaches
// directly, without an agent. It exists for development and tests.
//
// security: the daemon behind it is under Kaze's full control, so Direct
// answers for exactly one server ID and is offline for every other. The app
// refuses to start it outside development.
type Direct struct {
	client   *client.Client
	serverID uuid.UUID
}

// Offline is a Connector that reaches no server at all. Kaze uses it until
// servers can connect, so every Docker operation answers ErrOffline.
type Offline struct{}

// The compiler checks that both can be used as a Connector.
var (
	_ Connector = (*Direct)(nil)
	_ Connector = Offline{}
)

// NewDirect returns a connector that serves serverID from the daemon at
// host, such as unix:///var/run/docker.sock. It does not connect yet.
func NewDirect(host string, serverID uuid.UUID) (*Direct, error) {
	dockerClient, err := client.New(client.WithHost(host))
	if err != nil {
		return nil, fmt.Errorf("creating docker client: %w", err)
	}

	return &Direct{client: dockerClient, serverID: serverID}, nil
}

// Client implements Connector.
func (d *Direct) Client(_ context.Context, serverID uuid.UUID) (*client.Client, error) {
	if serverID != d.serverID {
		return nil, ErrOffline
	}

	return d.client, nil
}

// Close releases the connections to the daemon.
func (d *Direct) Close() error {
	if err := d.client.Close(); err != nil {
		return fmt.Errorf("closing docker client: %w", err)
	}

	return nil
}

// Client implements Connector.
func (Offline) Client(context.Context, uuid.UUID) (*client.Client, error) {
	return nil, ErrOffline
}
