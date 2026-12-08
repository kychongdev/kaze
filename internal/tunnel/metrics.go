package tunnel

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A metrics stream is opened by the agent, with no header. It carries host
// samples towards Kaze as JSON, one sample per line, for as long as the
// agent is connected. Nothing flows the other way.

// Limits of a sample. Kaze refuses a stream that breaks them.
const (
	// MaxSampleBytes caps one line of a metrics stream.
	MaxSampleBytes = 64 << 10
	// MaxSampleDisks caps the disks in one sample.
	MaxSampleDisks = 64
	// MaxSampleNets caps the network interfaces in one sample.
	MaxSampleNets = 64
	// MaxMountBytes caps the path a disk is mounted at.
	MaxMountBytes = 512
	// MaxIfaceBytes caps the name of a network interface.
	MaxIfaceBytes = 64
)

// ErrBadSample is returned for a sample that breaks the rules above or
// holds values no machine can have.
var ErrBadSample = errors.New("tunnel: bad metrics sample")

// MetricsSample is what the agent measured on its server at one moment.
// Byte counts are bytes, rates bytes per second.
type MetricsSample struct {
	// At is when the sample was taken, by the agent's clock.
	At         time.Time `json:"at"`
	CPUPercent float64   `json:"cpu_pct"`
	Load1      float64   `json:"load1"`
	Load5      float64   `json:"load5"`
	Load15     float64   `json:"load15"`
	MemUsed    uint64    `json:"mem_used"`
	MemTotal   uint64    `json:"mem_total"`
	SwapUsed   uint64    `json:"swap_used"`
	SwapTotal  uint64    `json:"swap_total"`
	// Disks are the mounted file systems that hold data.
	Disks []DiskSample `json:"disks"`
	// Nets are the network interfaces, without loopback and the ones
	// Docker makes for containers.
	Nets []NetSample `json:"nets"`
}

// DiskSample is the use of one mounted file system.
type DiskSample struct {
	Mount string `json:"mount"`
	Used  uint64 `json:"used"`
	Total uint64 `json:"total"`
}

// NetSample is the traffic of one network interface since the sample
// before.
type NetSample struct {
	Iface string `json:"iface"`
	RxBps uint64 `json:"rx_bps"`
	TxBps uint64 `json:"tx_bps"`
}

// maxStoredUint is the largest count Kaze stores: a bigint column.
const maxStoredUint = math.MaxInt64

// Validate reports whether the sample keeps the limits of the protocol. It
// returns an error wrapping ErrBadSample that says what is wrong.
func (s *MetricsSample) Validate() error {
	switch {
	case s.At.IsZero():
		return fmt.Errorf("%w: no time", ErrBadSample)
	case !isPercent(s.CPUPercent):
		return fmt.Errorf("%w: cpu percent out of range", ErrBadSample)
	case !isLoad(s.Load1) || !isLoad(s.Load5) || !isLoad(s.Load15):
		return fmt.Errorf("%w: load out of range", ErrBadSample)
	case !isStorable(s.MemUsed, s.MemTotal, s.SwapUsed, s.SwapTotal):
		return fmt.Errorf("%w: memory out of range", ErrBadSample)
	}

	if err := validateDisks(s.Disks); err != nil {
		return err
	}

	return validateNets(s.Nets)
}

func validateDisks(disks []DiskSample) error {
	if len(disks) > MaxSampleDisks {
		return fmt.Errorf("%w: too many disks", ErrBadSample)
	}

	mounts := make(map[string]bool, len(disks))

	for _, disk := range disks {
		if !isName(disk.Mount, MaxMountBytes) || mounts[disk.Mount] || !isStorable(disk.Used, disk.Total) {
			return fmt.Errorf("%w: bad disk", ErrBadSample)
		}

		mounts[disk.Mount] = true
	}

	return nil
}

func validateNets(nets []NetSample) error {
	if len(nets) > MaxSampleNets {
		return fmt.Errorf("%w: too many network interfaces", ErrBadSample)
	}

	ifaces := make(map[string]bool, len(nets))

	for _, iface := range nets {
		if !isName(iface.Iface, MaxIfaceBytes) || ifaces[iface.Iface] || !isStorable(iface.RxBps, iface.TxBps) {
			return fmt.Errorf("%w: bad network interface", ErrBadSample)
		}

		ifaces[iface.Iface] = true
	}

	return nil
}

func isPercent(value float64) bool {
	return value >= 0 && value <= 100
}

// isLoad accepts any load a real machine can show. NaN fails both tests.
func isLoad(value float64) bool {
	return value >= 0 && value < 1e6
}

func isStorable(values ...uint64) bool {
	for _, value := range values {
		if value > maxStoredUint {
			return false
		}
	}

	return true
}

// isName accepts text a database column can hold and a person can read:
// valid UTF-8 without control characters. A NUL byte is valid UTF-8, yet
// PostgreSQL refuses it, and one such name would fail the whole batch it
// is written with.
func isName(name string, maxBytes int) bool {
	if name == "" || len(name) > maxBytes || !utf8.ValidString(name) {
		return false
	}

	return !strings.ContainsFunc(name, unicode.IsControl)
}

// WriteSample sends one sample as one line, in one Write.
func WriteSample(w io.Writer, sample *MetricsSample) error {
	line, err := json.Marshal(sample)
	if err != nil {
		return fmt.Errorf("encoding metrics sample: %w", err)
	}

	if len(line) >= MaxSampleBytes {
		return fmt.Errorf("%w: sample is too large", ErrBadSample)
	}

	if _, err := w.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("writing metrics sample: %w", err)
	}

	return nil
}

// SampleReader reads the samples of a metrics stream.
type SampleReader struct {
	scanner *bufio.Scanner
}

// NewSampleReader returns a reader of the samples sent on r.
func NewSampleReader(r io.Reader) *SampleReader {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 4<<10), MaxSampleBytes)

	return &SampleReader{scanner: scanner}
}

// Read returns the next sample. It returns io.EOF when the stream ended
// after a whole line, an error wrapping errProtocol for a line that is not
// a sample, and one wrapping ErrBadSample for a sample that breaks the
// limits.
func (r *SampleReader) Read() (MetricsSample, error) {
	if !r.scanner.Scan() {
		if err := r.scanner.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				return MetricsSample{}, fmt.Errorf("%w: metrics sample is too large", errProtocol)
			}

			return MetricsSample{}, fmt.Errorf("reading metrics sample: %w", err)
		}

		return MetricsSample{}, io.EOF
	}

	var sample MetricsSample
	if err := json.Unmarshal(r.scanner.Bytes(), &sample); err != nil {
		return MetricsSample{}, fmt.Errorf("%w: metrics sample is not json: %w", errProtocol, err)
	}

	if err := sample.Validate(); err != nil {
		return MetricsSample{}, err
	}

	return sample, nil
}
