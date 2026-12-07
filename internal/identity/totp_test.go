package identity

import (
	"net/url"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewTOTPSecret(t *testing.T) {
	t.Parallel()

	first, err := newTOTPSecret("ada@example.com")
	require.NoError(t, err)

	second, err := newTOTPSecret("ada@example.com")
	require.NoError(t, err)

	assert.NotEqual(t, first, second)
	assert.GreaterOrEqual(t, len(first), 32, "a secret must hold at least 160 bits")
}

func TestTOTPURL(t *testing.T) {
	t.Parallel()

	raw := totpURL("JBSWY3DPEHPK3PXP", "ada+test@example.com")

	parsed, err := url.Parse(raw)
	require.NoError(t, err)

	assert.Equal(t, "otpauth", parsed.Scheme)
	assert.Equal(t, "totp", parsed.Host)
	assert.Equal(t, "/Kaze:ada+test@example.com", parsed.Path)
	assert.Equal(t, "JBSWY3DPEHPK3PXP", parsed.Query().Get("secret"))
	assert.Equal(t, "Kaze", parsed.Query().Get("issuer"))
}

func TestMatchTOTP(t *testing.T) {
	t.Parallel()

	const secret = "JBSWY3DPEHPK3PXP"

	now := time.Unix(1_800_000_015, 0) // the middle of a 30-second step
	currentStep := now.Unix() / totpPeriod

	codeAt := func(t *testing.T, at time.Time) string {
		t.Helper()

		code, err := totp.GenerateCode(secret, at)
		require.NoError(t, err)

		return code
	}

	tests := []struct {
		name         string
		code         func(t *testing.T) string
		expectedStep int64
		expected     bool
	}{
		{
			name:         "current code",
			code:         func(t *testing.T) string { t.Helper(); return codeAt(t, now) },
			expectedStep: currentStep,
			expected:     true,
		},
		{
			name:         "previous code, for a slow clock",
			code:         func(t *testing.T) string { t.Helper(); return codeAt(t, now.Add(-totpPeriod*time.Second)) },
			expectedStep: currentStep - 1,
			expected:     true,
		},
		{
			name:         "next code, for a fast clock",
			code:         func(t *testing.T) string { t.Helper(); return codeAt(t, now.Add(totpPeriod*time.Second)) },
			expectedStep: currentStep + 1,
			expected:     true,
		},
		{
			name: "code from two steps ago",
			code: func(t *testing.T) string { t.Helper(); return codeAt(t, now.Add(-2*totpPeriod*time.Second)) },
		},
		{name: "too short", code: func(*testing.T) string { return "12345" }},
		{name: "too long", code: func(*testing.T) string { return "1234567" }},
		{name: "empty", code: func(*testing.T) string { return "" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			step, isMatch, err := matchTOTP(secret, tt.code(t), now)

			require.NoError(t, err)
			assert.Equal(t, tt.expected, isMatch)
			assert.Equal(t, tt.expectedStep, step)
		})
	}
}

func TestMatchTOTP_BadSecret(t *testing.T) {
	t.Parallel()

	_, isMatch, err := matchTOTP("not base32!", "123456", time.Unix(1_800_000_015, 0))

	require.Error(t, err)
	assert.False(t, isMatch)
}
