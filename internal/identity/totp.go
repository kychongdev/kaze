package identity

import (
	"crypto/subtle"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

const (
	totpIssuer = "Kaze"
	// totpPeriod is how many seconds one code lasts.
	totpPeriod = 30
	// totpSkew is how many periods before and after the current one are also
	// accepted, to allow for clocks that are slightly off.
	totpSkew = 1
	// totpDigits is the length of a code.
	totpDigits = 6
)

// newTOTPSecret creates a base32 secret for an account.
func newTOTPSecret(accountEmail string) (string, error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      totpIssuer,
		AccountName: accountEmail,
		Period:      totpPeriod,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return "", fmt.Errorf("generating totp secret: %w", err)
	}

	return key.Secret(), nil
}

// totpURL returns the otpauth URL that authenticator apps read from a QR code.
func totpURL(secret, accountEmail string) string {
	query := url.Values{}
	query.Set("secret", secret)
	query.Set("issuer", totpIssuer)
	query.Set("algorithm", "SHA1")
	query.Set("digits", strconv.Itoa(totpDigits))
	query.Set("period", strconv.Itoa(totpPeriod))

	u := url.URL{
		Scheme:   "otpauth",
		Host:     "totp",
		Path:     "/" + totpIssuer + ":" + accountEmail,
		RawQuery: query.Encode(),
	}

	return u.String()
}

// matchTOTP checks a code against the secret at time now. It returns the time
// step the code belongs to; the caller stores it so the same code cannot be
// accepted twice. isMatch is false when the code is wrong.
func matchTOTP(secret, code string, now time.Time) (step int64, isMatch bool, err error) {
	if len(code) != totpDigits {
		return 0, false, nil
	}

	opts := totp.ValidateOpts{
		Period:    totpPeriod,
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	}
	current := now.Unix() / totpPeriod

	// Every candidate is checked even after a match, so the time taken does
	// not show which step matched.
	for offset := int64(-totpSkew); offset <= totpSkew; offset++ {
		candidate := current + offset

		want, err := totp.GenerateCodeCustom(secret, time.Unix(candidate*totpPeriod, 0), opts)
		if err != nil {
			return 0, false, fmt.Errorf("generating totp code: %w", err)
		}

		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			step, isMatch = candidate, true
		}
	}

	return step, isMatch, nil
}
