package auth

import (
	"fmt"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
)

func TestGenerateTOTPKeyReturnsEncodableSecret(t *testing.T) {
	key, err := GenerateTOTPKey("alice@example.com")
	require.NoError(t, err)
	require.NotEmpty(t, key.Secret())
	require.NotEmpty(t, key.AccountName())
	require.Contains(t, key.Issuer(), totpIssuer)
	require.Contains(t, key.URL(), "otpauth://totp/")
}

func TestTOTPValidateAcceptsCodeFromGeneratedKey(t *testing.T) {
	key, err := GenerateTOTPKey("alice@example.com")
	require.NoError(t, err)

	v := NewTOTP(key.Secret())
	code, err := v.GenerateCode()
	require.NoError(t, err)
	require.NoError(t, v.Validate(code))
}

func TestTOTPValidateRejectsWrongCode(t *testing.T) {
	key, err := GenerateTOTPKey("alice@example.com")
	require.NoError(t, err)

	v := NewTOTP(key.Secret())
	code, err := v.GenerateCode()
	require.NoError(t, err)

	require.ErrorIs(t, v.Validate("000000"), ErrInvalidTOTP)
	require.NoError(t, v.Validate(code))
}

func TestTOTPValidateUsesInjectedClock(t *testing.T) {
	key, err := GenerateTOTPKey("alice@example.com")
	require.NoError(t, err)
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	v := NewTOTP(key.Secret())
	v.now = func() time.Time { return t0 }

	code, err := v.GenerateCode()
	require.NoError(t, err)
	require.NoError(t, v.Validate(code))

	// One period of slack on either side of the generation time is accepted.
	v.now = func() time.Time { return t0.Add(29 * time.Second) }
	require.NoError(t, v.Validate(code))

	v.now = func() time.Time { return t0.Add(61 * time.Second) }
	require.ErrorIs(t, v.Validate(code), ErrInvalidTOTP)
}

func TestTOTPGenerateCodeMatchesLibrary(t *testing.T) {
	key, err := GenerateTOTPKey("bob@example.com")
	require.NoError(t, err)

	v := NewTOTP(key.Secret())
	code, err := v.GenerateCode()
	require.NoError(t, err)

	libraryCode, err := totp.GenerateCodeCustom(key.Secret(), v.now(), totp.ValidateOpts{
		Period:    defaultTOTPPeriodSec,
		Digits:    otp.Digits(defaultTOTPDigits),
		Algorithm: otp.AlgorithmSHA1,
	})
	require.NoError(t, err)
	require.Equal(t, libraryCode, code)
}

func TestQRCodePNGEncodesPNGBytes(t *testing.T) {
	key, err := GenerateTOTPKey("alice@example.com")
	require.NoError(t, err)

	qr, err := QRCodePNG(key, 256, 256)
	require.NoError(t, err)
	require.NotEmpty(t, qr)
}

// Enrollment, generation, validation and replay counters share ONE account
// format. There are no caller-specific period/digits options to silently ignore.
func TestTOTPFixedPeriodDigitsAndCounter(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for _, seconds := range []int64{29, 30, 59, 60, 1234567890} {
		t.Run(fmt.Sprint(seconds), func(t *testing.T) {
			now := time.Unix(seconds, 0)
			v := NewTOTP(secret)
			v.now = func() time.Time { return now }
			code, err := v.GenerateCode()
			require.NoError(t, err)
			require.Len(t, code, 6)
			expected, err := totp.GenerateCodeCustom(secret, now, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
			require.NoError(t, err)
			require.Equal(t, expected, code)
			step, err := v.MatchedStep(code)
			require.NoError(t, err)
			require.Equal(t, seconds/30, step)
			eight, err := totp.GenerateCodeCustom(secret, now, totp.ValidateOpts{Period: 30, Digits: otp.DigitsEight, Algorithm: otp.AlgorithmSHA1})
			require.NoError(t, err)
			require.ErrorIs(t, v.Validate(eight), ErrInvalidTOTP)
		})
	}
	key, err := GenerateTOTPKey("format@example.com")
	require.NoError(t, err)
	require.EqualValues(t, 30, key.Period())
	require.Equal(t, otp.DigitsSix, key.Digits())
}
