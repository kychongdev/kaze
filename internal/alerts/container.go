package alerts

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/kychongdev/kaze/internal/containerwatch"
)

// readContainer checks the condition of a container rule on a container
// now. A rule that fires for a restart loop stays firing while the
// container still restarts within the rule's window.
func readContainer(rule Rule, item containerwatch.Container, now time.Time, isFiring bool) reading {
	if item.IsRemoved {
		return reading{isKnown: true, message: "removed"}
	}

	switch rule.Kind {
	case RuleContainerDown:
		return readDown(item, now)
	case RuleContainerRestarting:
		return readRestarts(rule, item, now, isFiring)
	case RuleContainerUnhealthy:
		return readHealth(item, now)
	case RuleContainerMemory, RuleContainerCPU:
		return readUsage(rule, item, now)
	default:
		return reading{}
	}
}

func readDown(item containerwatch.Container, now time.Time) reading {
	switch {
	case item.IsRunning:
		return reading{isKnown: true, message: "running again"}
	case item.IsEndUnknown:
		// Kaze did not see it end, such as after Kaze started again: an
		// open alert stays as it is, and none is opened.
		return reading{}
	case !item.HasCrashed:
		return reading{isKnown: true, message: "stopped on purpose"}
	}

	cause := fmt.Sprintf("exited with code %d", item.ExitCode)
	if item.IsOutOfMemory {
		cause = "ran out of memory"
	}

	return reading{
		isKnown:     true,
		isBreaching: true,
		since:       item.EndedAt,
		message:     fmt.Sprintf("%s and has not run for %s", cause, spanWords(now.Sub(item.EndedAt))),
	}
}

func readRestarts(rule Rule, item containerwatch.Container, now time.Time, isFiring bool) reading {
	if rule.ThresholdCount == nil {
		return reading{}
	}

	count := item.RestartsSince(now.Add(-rule.Duration))
	window := spanWords(rule.Duration)

	// After Kaze starts again it knows no restarts from before: an open
	// alert stays until Kaze has watched for the whole window.
	if isFiring && count == 0 && now.Sub(item.WatchedSince) < rule.Duration {
		return reading{}
	}

	if count >= *rule.ThresholdCount || (isFiring && count > 0) {
		return reading{
			isKnown:     true,
			isBreaching: true,
			message:     fmt.Sprintf("restarted by itself %s in the last %s", timesWords(count), window),
		}
	}

	return reading{isKnown: true, message: "no restart in the last " + window}
}

func readHealth(item containerwatch.Container, now time.Time) reading {
	switch {
	case !item.IsRunning:
		return reading{isKnown: true, message: "not running"}
	case item.Health == "unhealthy":
		return reading{
			isKnown:     true,
			isBreaching: true,
			since:       item.HealthSince,
			message:     "unhealthy for " + spanWords(now.Sub(item.HealthSince)),
		}
	case item.Health == "healthy":
		return reading{isKnown: true, message: "healthy again"}
	default:
		// Starting, or without a health check: nothing to judge.
		return reading{isKnown: true, message: "no longer unhealthy"}
	}
}

// usageMaxAge is how old a reading may be and still say something about
// now. Readings are taken every 30 seconds.
const usageMaxAge = 2 * time.Minute

func readUsage(rule Rule, item containerwatch.Container, now time.Time) reading {
	switch {
	case rule.ThresholdPct == nil:
		return reading{}
	case !item.IsRunning:
		return reading{isKnown: true, message: "stopped running"}
	case item.Usage == nil || now.Sub(item.Usage.At) > usageMaxAge:
		// Not read yet since it started, or the readings stopped.
		return reading{}
	}

	usage := *item.Usage
	what, value := cpuWords(usage), usage.CPUPercent

	if rule.Kind == RuleContainerMemory {
		value = usage.MemoryPercent()
		what = fmt.Sprintf("memory at %s of %s (%s)",
			bytesWords(usage.MemoryUsed), bytesWords(usage.MemoryLimit), formatPct(value))
	}

	threshold := *rule.ThresholdPct

	if value > threshold {
		return reading{
			isKnown:     true,
			isBreaching: true,
			message:     fmt.Sprintf("%s, above %s", what, formatPct(threshold)),
		}
	}

	return reading{
		isKnown: true,
		message: fmt.Sprintf("%s, back below %s", what, formatPct(threshold)),
	}
}

// cpuWords says what the container's CPU is at: "CPU at 97%", where 100%
// is one core, or "CPU at 97% of its limit of 2 cores".
func cpuWords(usage containerwatch.Usage) string {
	if usage.CPULimit > 0 {
		cores := "cores"
		if usage.CPULimit == 1 {
			cores = "core"
		}

		return fmt.Sprintf("CPU at %s of its limit of %s %s",
			formatPct(usage.CPUPercent), strconv.FormatFloat(usage.CPULimit, 'f', -1, 64), cores)
	}

	return "CPU at " + formatPct(usage.CPUPercent)
}

// bytesWords is a size the way people read it: "412 MiB", "1.5 GiB".
func bytesWords(size uint64) string {
	const unit = 1024

	if size < unit {
		return fmt.Sprintf("%d B", size)
	}

	value := float64(size) / unit
	name := "KiB"

	for _, next := range []string{"MiB", "GiB", "TiB"} {
		if value < unit {
			break
		}

		value /= unit
		name = next
	}

	if value >= 100 || value == math.Trunc(value) {
		return fmt.Sprintf("%.0f %s", value, name)
	}

	return fmt.Sprintf("%.1f %s", value, name)
}

func timesWords(count int) string {
	if count == 1 {
		return "once"
	}

	return fmt.Sprintf("%d times", count)
}
