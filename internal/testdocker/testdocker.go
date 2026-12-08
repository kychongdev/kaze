//go:build integration

// Package testdocker gives integration tests a Docker daemon of their own.
//
// The tests create, change and prune Docker objects. They must never do
// that to the daemon of the machine they run on, so one Docker-in-Docker
// container is started per test binary and thrown away afterwards.
package testdocker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	// image is the newest Docker Engine major version Kaze is tested with.
	image   = "docker:29-dind"
	apiPort = "2375/tcp"

	startTimeout = 3 * time.Minute
	pingInterval = 250 * time.Millisecond
)

// Daemon is a running Docker-in-Docker container.
type Daemon struct {
	container *testcontainers.DockerContainer
	host      string
}

// Start runs a Docker daemon in a container and waits until it answers.
// Call it from TestMain and Stop it when the tests are done.
func Start(ctx context.Context) (*Daemon, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()

	dind, err := testcontainers.Run(
		ctx,
		image,
		// An empty certificate directory makes the image serve the API
		// without TLS. The port is only published on this machine and the
		// daemon lives for one test run.
		testcontainers.WithEnv(map[string]string{"DOCKER_TLS_CERTDIR": ""}),
		// Saying so explicitly skips the 15 seconds the daemon otherwise
		// waits to make its warning about that seen.
		testcontainers.WithCmd("--tls=false"),
		testcontainers.WithExposedPorts(apiPort),
		// A daemon cannot create containers without these rights.
		testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.Privileged = true
		}),
		testcontainers.WithWaitStrategyAndDeadline(startTimeout, wait.ForListeningPort(apiPort)),
	)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("starting docker-in-docker container: %w", err),
			testcontainers.TerminateContainer(dind),
		)
	}

	daemon := &Daemon{container: dind}

	if err := daemon.connect(ctx); err != nil {
		return nil, errors.Join(err, daemon.Stop())
	}

	return daemon, nil
}

// Host returns the daemon's address, such as tcp://127.0.0.1:32768.
func (d *Daemon) Host() string {
	return d.host
}

// Stop removes the container and everything the tests created in it.
func (d *Daemon) Stop() error {
	if err := testcontainers.TerminateContainer(d.container); err != nil {
		return fmt.Errorf("stopping docker-in-docker container: %w", err)
	}

	return nil
}

// connect works out the daemon's address and waits until it answers: the
// port is open a moment before the daemon is ready.
func (d *Daemon) connect(ctx context.Context) error {
	endpoint, err := d.container.PortEndpoint(ctx, apiPort, "tcp")
	if err != nil {
		return fmt.Errorf("reading docker-in-docker address: %w", err)
	}

	d.host = endpoint

	docker, err := client.New(client.WithHost(endpoint))
	if err != nil {
		return fmt.Errorf("creating docker client: %w", err)
	}

	defer func() {
		// Nothing was sent that a close error could lose.
		_ = docker.Close()
	}()

	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	for {
		if _, err := docker.Ping(ctx, client.PingOptions{}); err == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for docker-in-docker: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
