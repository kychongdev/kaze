package bucket

import (
	"errors"
	"fmt"
	"io"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"
)

// Extension ends the key of every backup: a tar file, compressed with zstd
// and encrypted with age. It can be opened without Kaze:
//
//	age -d -i key.txt backup.tar.zst.age | zstd -d | tar -x
const Extension = ".tar.zst.age"

// ErrWrongKey is returned when a backup cannot be decrypted with the key
// given.
var ErrWrongKey = errors.New("bucket: the backup was encrypted with another key")

// NewKey makes an age key pair: the identity opens backups, the recipient
// encrypts them. The keys are age's hybrid post-quantum ones, which age 1.3
// and later open.
func NewKey() (identity, recipient string, err error) {
	key, err := age.GenerateHybridIdentity()
	if err != nil {
		return "", "", fmt.Errorf("bucket: making a key: %w", err)
	}

	return key.String(), key.Recipient().String(), nil
}

// RecipientOf returns the public key of an identity.
func RecipientOf(identity string) (string, error) {
	key, err := age.ParseHybridIdentity(identity)
	if err != nil {
		return "", fmt.Errorf("bucket: %w", err)
	}

	return key.Recipient().String(), nil
}

// Packer compresses and encrypts what is written to it. Close it to finish
// the file; closing does not close the writer under it.
type Packer struct {
	compressor *zstd.Encoder
	encryptor  io.WriteCloser
}

// Pack returns a Packer that writes to w for recipient.
func Pack(w io.Writer, recipient string) (*Packer, error) {
	parsed, err := age.ParseHybridRecipient(recipient)
	if err != nil {
		return nil, fmt.Errorf("bucket: %w", err)
	}

	encryptor, err := age.Encrypt(w, parsed)
	if err != nil {
		return nil, fmt.Errorf("bucket: starting encryption: %w", err)
	}

	compressor, err := zstd.NewWriter(encryptor, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return nil, fmt.Errorf("bucket: starting compression: %w", err)
	}

	return &Packer{compressor: compressor, encryptor: encryptor}, nil
}

func (p *Packer) Write(b []byte) (int, error) {
	n, err := p.compressor.Write(b)
	if err != nil {
		return n, fmt.Errorf("bucket: compressing: %w", err)
	}

	return n, nil
}

// Close finishes the compression and the encryption.
func (p *Packer) Close() error {
	if err := p.compressor.Close(); err != nil {
		return fmt.Errorf("bucket: finishing compression: %w", err)
	}

	if err := p.encryptor.Close(); err != nil {
		return fmt.Errorf("bucket: finishing encryption: %w", err)
	}

	return nil
}

// Unpack returns what Pack wrote to r, decrypted with identity and
// decompressed. Close the result when done; it does not close r.
func Unpack(r io.Reader, identity string) (io.ReadCloser, error) {
	parsed, err := age.ParseHybridIdentity(identity)
	if err != nil {
		return nil, fmt.Errorf("bucket: %w", err)
	}

	decrypted, err := age.Decrypt(r, parsed)
	if err != nil {
		if _, ok := errors.AsType[*age.NoIdentityMatchError](err); ok {
			return nil, ErrWrongKey
		}

		return nil, fmt.Errorf("bucket: starting decryption: %w", err)
	}

	decompressor, err := zstd.NewReader(decrypted)
	if err != nil {
		return nil, fmt.Errorf("bucket: starting decompression: %w", err)
	}

	return decompressor.IOReadCloser(), nil
}
