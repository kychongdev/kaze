//go:build integration

// Package tests3 gives integration tests S3-compatible storage of their
// own: an S3 mock in a container, thrown away afterwards.
package tests3

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/kychongdev/kaze/internal/tunnel"
)

const (
	image        = "adobe/s3mock:5.2.0"
	port         = "9090/tcp"
	startTimeout = 2 * time.Minute
	// The mock takes any keys.
	accessKey = "test-access"
	secretKey = "test-secret"
)

// Server is a running S3 mock.
type Server struct {
	container *testcontainers.DockerContainer
	endpoint  string
}

// Start runs the mock and waits until it answers. Call it from TestMain
// and Stop it when the tests are done.
func Start(ctx context.Context) (*Server, error) {
	mock, err := testcontainers.Run(ctx, image,
		testcontainers.WithExposedPorts(port),
		testcontainers.WithWaitStrategyAndDeadline(startTimeout, wait.ForHTTP("/").WithPort(port).WithStatusCodeMatcher(func(int) bool { return true })),
	)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("starting s3 mock: %w", err), testcontainers.TerminateContainer(mock))
	}

	endpoint, err := mock.PortEndpoint(ctx, port, "")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("reading s3 mock address: %w", err), testcontainers.TerminateContainer(mock))
	}

	return &Server{container: mock, endpoint: endpoint}, nil
}

// Stop removes the container and what was stored in it.
func (s *Server) Stop() error {
	if err := testcontainers.TerminateContainer(s.container); err != nil {
		return fmt.Errorf("stopping s3 mock: %w", err)
	}

	return nil
}

// Endpoint is the host and port of the mock, such as 127.0.0.1:32770.
func (s *Server) Endpoint() string {
	return s.endpoint
}

// Bucket makes a bucket with the given name and returns the storage
// settings that reach it.
func (s *Server) Bucket(ctx context.Context, name string) (tunnel.Storage, error) {
	storage := tunnel.Storage{Endpoint: s.endpoint, Bucket: name, AccessKey: accessKey, SecretKey: secretKey, Region: "us-east-1"}

	client, err := s.Client()
	if err != nil {
		return storage, err
	}

	if err := client.MakeBucket(ctx, name, minio.MakeBucketOptions{Region: "us-east-1"}); err != nil {
		return storage, fmt.Errorf("making bucket %s: %w", name, err)
	}

	return storage, nil
}

// Keys lists every key in a bucket under prefix.
func (s *Server) Keys(ctx context.Context, bucket, prefix string) ([]string, error) {
	client, err := s.Client()
	if err != nil {
		return nil, err
	}

	var keys []string

	for object := range client.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if object.Err != nil {
			return nil, fmt.Errorf("listing %s: %w", bucket, object.Err)
		}

		if !strings.HasSuffix(object.Key, "/") {
			keys = append(keys, object.Key)
		}
	}

	return keys, nil
}

// Client returns a client of the mock.
func (s *Server) Client() (*minio.Client, error) {
	client, err := minio.New(s.endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Region: "us-east-1",
	})
	if err != nil {
		return nil, fmt.Errorf("s3 mock client: %w", err)
	}

	return client, nil
}
