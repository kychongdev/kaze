package alerts

import (
	"net/url"
	"time"

	"github.com/kychongdev/kaze/internal/store"
)

// dateFormat is how a certificate's last day is written.
const dateFormat = "2 Jan 2006"

// readCheck judges a rule about an uptime check by what the check found
// last.
func readCheck(rule Rule, check store.ListUptimeChecksForAlertsRow, now time.Time) reading {
	switch rule.Kind {
	case RuleCheckDown:
		return readCheckDown(check)
	case RuleCertExpiring:
		return readCert(rule, check, now)
	default:
		return reading{}
	}
}

func readCheckDown(check store.ListUptimeChecksForAlertsRow) reading {
	switch valueOf(check.State) {
	case "down":
		message := "down"
		if check.LastError != nil {
			message += ": " + *check.LastError
		}

		return reading{isKnown: true, isBreaching: true, message: message}
	case "up":
		return reading{isKnown: true, message: "up again"}
	default:
		// Not checked yet since it was made, changed or turned on.
		return reading{}
	}
}

func readCert(rule Rule, check store.ListUptimeChecksForAlertsRow, now time.Time) reading {
	if check.CertExpiresAt == nil || rule.ThresholdDays == nil {
		return reading{}
	}

	expires := *check.CertExpiresAt
	left := expires.Sub(now)
	what := "the certificate"

	if host := hostOf(check); host != "" {
		what += " of " + host
	}

	day := expires.UTC().Format(dateFormat)

	switch {
	case left <= 0:
		return reading{isKnown: true, isBreaching: true, message: what + " ran out on " + day}
	case left < time.Duration(*rule.ThresholdDays)*24*time.Hour:
		return reading{isKnown: true, isBreaching: true, message: what + " runs out in " + spanWords(left) + ", on " + day}
	default:
		return reading{isKnown: true, message: what + " runs until " + day}
	}
}

func hostOf(check store.ListUptimeChecksForAlertsRow) string {
	if check.Url == nil {
		return ""
	}

	parsed, err := url.Parse(*check.Url)
	if err != nil {
		return ""
	}

	return parsed.Hostname()
}

func valueOf(value *string) string {
	if value == nil {
		return ""
	}

	return *value
}
