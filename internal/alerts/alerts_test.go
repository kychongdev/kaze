package alerts

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestFormatPct(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "90%", formatPct(90))
	assert.Equal(t, "97.5%", formatPct(97.46))
	assert.Equal(t, "100%", formatPct(99.98))
}

func TestSpanWords(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "45 seconds", spanWords(45*time.Second))
	assert.Equal(t, "1 minute", spanWords(90*time.Second))
	assert.Equal(t, "3 hours", spanWords(3*time.Hour+59*time.Minute))
	assert.Equal(t, "2 days", spanWords(50*time.Hour))
}

func TestNotificationText(t *testing.T) {
	t.Parallel()

	note := Notification{
		State:      StateFiring,
		RuleName:   "High CPU",
		ServerName: "web-1",
		Message:    "CPU at 97%, above 90% for 5 minutes",
		URL:        "https://kaze.example.com/servers/1",
	}

	assert.Equal(t, "[Kaze] web-1: High CPU", note.Subject())
	assert.Equal(t, "Alert on web-1: CPU at 97%, above 90% for 5 minutes.\nRule: High CPU.\nhttps://kaze.example.com/servers/1", note.Text())

	note.State = StateResolved
	assert.Equal(t, "[Kaze] Recovered: web-1: High CPU", note.Subject())
}

func TestTruncate(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "short", truncate("short", 10))
	assert.Equal(t, "abcd…", truncate("abcdefgh", 5))
}
