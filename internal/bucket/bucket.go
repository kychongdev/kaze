// Package bucket reads and writes backups in S3-compatible storage, and
// packs them: a tar file, compressed with zstd and encrypted with age.
//
// Both Kaze and the agent use it. The agent copies the volumes; Kaze
// checks a destination when it is saved and deletes old backups.
package bucket

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// partSize is the size of each part of an upload. The agent holds one part
// in memory; 10,000 parts make the largest backup about 160 GB.
const partSize = 16 << 20

// checkKey is the object a check writes and deletes again.
const checkKey = ".kaze-check"

// ErrNotFound is returned when a backup is not in the storage.
var ErrNotFound = errors.New("bucket: backup not found")

// Bucket is one S3-compatible bucket.
type Bucket struct {
	client *minio.Client
	name   string
}

// Option changes how a Bucket connects, for tests.
type Option func(*minio.Options)

// WithTransport sets the HTTP transport.
func WithTransport(transport http.RoundTripper) Option {
	return func(o *minio.Options) { o.Transport = transport }
}

// Open returns the bucket storage names. It does not connect yet.
func Open(storage tunnel.Storage, opts ...Option) (*Bucket, error) {
	options := &minio.Options{
		Creds:  credentials.NewStaticV4(storage.AccessKey, storage.SecretKey, ""),
		Secure: storage.Secure,
		Region: storage.Region,
	}

	for _, opt := range opts {
		opt(options)
	}

	client, err := minio.New(storage.Endpoint, options)
	if err != nil {
		return nil, fmt.Errorf("bucket: %w", err)
	}

	return &Bucket{client: client, name: storage.Bucket}, nil
}

// Put stores what r reads at key and returns how many bytes that was.
func (b *Bucket) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	info, err := b.client.PutObject(ctx, b.name, key, r, -1, minio.PutObjectOptions{
		ContentType: "application/octet-stream",
		PartSize:    partSize,
	})
	if err != nil {
		return 0, fmt.Errorf("bucket: storing %s: %w", key, err)
	}

	return info.Size, nil
}

// Get reads the object at key.
func (b *Bucket) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	object, err := b.client.GetObject(ctx, b.name, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("bucket: reading %s: %w", key, err)
	}

	// GetObject does not ask yet; Stat does, and says whether it is there.
	if _, err := object.Stat(); err != nil {
		_ = object.Close()

		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, ErrNotFound
		}

		return nil, fmt.Errorf("bucket: reading %s: %w", key, err)
	}

	return object, nil
}

// Size returns how big the object at key is, or ErrNotFound when it is not
// there. An upload that did not complete leaves no object.
func (b *Bucket) Size(ctx context.Context, key string) (int64, error) {
	info, err := b.client.StatObject(ctx, b.name, key, minio.StatObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return 0, ErrNotFound
		}

		return 0, fmt.Errorf("bucket: looking for %s: %w", key, err)
	}

	return info.Size, nil
}

// Delete removes the object at key. An object that is not there is no
// error.
func (b *Bucket) Delete(ctx context.Context, key string) error {
	if err := b.client.RemoveObject(ctx, b.name, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("bucket: deleting %s: %w", key, err)
	}

	return nil
}

// Check writes a small object under prefix and deletes it again, to show
// that the bucket can be reached with the keys given.
func (b *Bucket) Check(ctx context.Context, prefix string) error {
	key := Join(prefix, checkKey)

	if _, err := b.Put(ctx, key, strings.NewReader("kaze")); err != nil {
		return err
	}

	return b.Delete(ctx, key)
}

// Join puts the parts of a key together with slashes, without empty parts.
func Join(parts ...string) string {
	kept := make([]string, 0, len(parts))

	for _, part := range parts {
		if part = strings.Trim(part, "/"); part != "" {
			kept = append(kept, part)
		}
	}

	return strings.Join(kept, "/")
}

// Describe says in words why talking to the storage failed. The words hold
// no keys.
func Describe(err error) string {
	if errors.Is(err, ErrNotFound) {
		return "The backup is not in the storage anymore."
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return "The storage did not answer in time."
	}

	response := minio.ToErrorResponse(err)

	switch response.Code {
	case "":
	case "NoSuchBucket":
		return "The bucket does not exist."
	case "AccessDenied", "AllAccessDisabled":
		return "The storage refused the keys: access denied."
	case "InvalidAccessKeyId":
		return "The storage does not know the access key."
	case "SignatureDoesNotMatch":
		return "The storage refused the secret key."
	case "AuthorizationHeaderMalformed":
		return "The storage expects another region: " + response.Message
	default:
		if response.Message != "" {
			return "The storage said: " + response.Message
		}

		return "The storage said: " + response.Code
	}

	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		return "The storage's address is not known: " + dnsErr.Name
	}

	if opErr, ok := errors.AsType[*net.OpError](err); ok && opErr.Op == "dial" {
		return "The storage could not be reached: " + opErr.Err.Error()
	}

	return "The storage could not be reached: " + err.Error()
}
