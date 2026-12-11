package alerts

import (
	"fmt"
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
	default:
		return reading{}
	}
}

func readDown(item containerwatch.Container, now time.Time) reading {
	switch {
	case item.IsRunning:
		return reading{isKnown: true, message: "running again"}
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

func timesWords(count int) string {
	if count == 1 {
		return "once"
	}

	return fmt.Sprintf("%d times", count)
}
