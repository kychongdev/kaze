package tunnel

import (
	"bytes"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validSample() MetricsSample {
	return MetricsSample{
		At:         time.Date(2026, 12, 8, 10, 0, 5, 0, time.UTC),
		CPUPercent: 12.5,
		Load1:      0.5,
		Load5:      0.4,
		Load15:     0.3,
		MemUsed:    2 << 30,
		MemTotal:   8 << 30,
		SwapTotal:  1 << 30,
		Disks:      []DiskSample{{Mount: "/", Used: 10 << 30, Total: 50 << 30}},
		Nets:       []NetSample{{Iface: "eth0", RxBps: 1200, TxBps: 300}},
	}
}

func TestMetricsSamples_RoundTrip(t *testing.T) {
	t.Parallel()

	var wire bytes.Buffer

	first := validSample()
	second := validSample()
	second.At = second.At.Add(5 * time.Second)
	second.Disks = nil

	require.NoError(t, WriteSample(&wire, &first))
	require.NoError(t, WriteSample(&wire, &second))

	reader := NewSampleReader(&wire)

	got, err := reader.Read()
	require.NoError(t, err)
	assert.Equal(t, first, got)

	got, err = reader.Read()
	require.NoError(t, err)
	assert.True(t, second.At.Equal(got.At))
	assert.Empty(t, got.Disks)

	_, err = reader.Read()
	assert.ErrorIs(t, err, io.EOF)
}

func TestSampleReader_RefusesWhatIsNotASample(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		wire string
		want error
	}{
		{name: "not json", wire: "hello\n", want: errProtocol},
		{name: "too long", wire: `{"x":"` + strings.Repeat("a", MaxSampleBytes) + "\"}\n", want: errProtocol},
		{name: "no time", wire: `{"cpu_pct":1}` + "\n", want: ErrBadSample},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := NewSampleReader(strings.NewReader(test.wire)).Read()
			assert.ErrorIs(t, err, test.want)
		})
	}
}

func TestMetricsSample_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(sample *MetricsSample)
	}{
		{name: "cpu above 100", change: func(s *MetricsSample) { s.CPUPercent = 100.1 }},
		{name: "cpu not a number", change: func(s *MetricsSample) { s.CPUPercent = math.NaN() }},
		{name: "negative load", change: func(s *MetricsSample) { s.Load5 = -1 }},
		{name: "memory beyond a bigint", change: func(s *MetricsSample) { s.MemTotal = math.MaxUint64 }},
		{name: "disk without a mount", change: func(s *MetricsSample) { s.Disks[0].Mount = "" }},
		{name: "same mount twice", change: func(s *MetricsSample) { s.Disks = append(s.Disks, s.Disks[0]) }},
		{name: "long interface name", change: func(s *MetricsSample) { s.Nets[0].Iface = strings.Repeat("e", MaxIfaceBytes+1) }},
		// PostgreSQL refuses a NUL byte in text, and one refused row would
		// fail the whole batch it is written with.
		{name: "nul byte in a mount", change: func(s *MetricsSample) { s.Disks[0].Mount = "/da\x00ta" }},
		{name: "newline in a mount", change: func(s *MetricsSample) { s.Disks[0].Mount = "/data\n" }},
		{name: "nul byte in an interface", change: func(s *MetricsSample) { s.Nets[0].Iface = "eth\x000" }},
		{name: "same interface twice", change: func(s *MetricsSample) { s.Nets = append(s.Nets, s.Nets[0]) }},
		{name: "too many disks", change: func(s *MetricsSample) {
			s.Disks = make([]DiskSample, MaxSampleDisks+1)
		}},
	}

	sample := validSample()
	require.NoError(t, sample.Validate())

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			sample := validSample()
			test.change(&sample)
			assert.ErrorIs(t, sample.Validate(), ErrBadSample)
		})
	}
}
