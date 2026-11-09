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
	v := NewTOTP("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	v.now = func() time.Time { return time.Unix(1234567890, 0) }

	require.ErrorIs(t, v.Validate("000000"), ErrInvalidTOTP)
	require.NoError(t, v.Validate("005924"))
}

func TestTOTPValidateUsesInjectedClock(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	v := NewTOTP("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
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
	v.now = func() time.Time { return time.Unix(1234567890, 0) }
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

func TestTOTPRFC6238SHA1Vectors(t *testing.T) {
	// RFC 6238 Appendix B uses eight digits. The account profile keeps the
	// same SHA1 counter and truncates to its supported six decimal digits.
	for _, tc := range []struct {
		unix int64
		code string
	}{
		{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"},
		{1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"},
	} {
		t.Run(fmt.Sprint(tc.unix), func(t *testing.T) {
			v := NewTOTP("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
			v.now = func() time.Time { return time.Unix(tc.unix, 0) }
			code, err := v.GenerateCode()
			require.NoError(t, err)
			require.Equal(t, tc.code, code)
			step, err := v.MatchedStep(tc.code)
			require.NoError(t, err)
			require.Equal(t, tc.unix/30, step)
		})
	}
}

func TestTOTPClockWindowBoundaries(t *testing.T) {
	const step int64 = 1234567890 / 30
	start := time.Unix(step*30, 0)
	for _, tc := range []struct {
		name   string
		offset time.Duration
		ok     bool
	}{
		{"before_future_window", -30*time.Second - time.Nanosecond, false},
		{"future_window_start", -30 * time.Second, true},
		{"before_current_step", -time.Nanosecond, true},
		{"current_step_start", 0, true},
		{"current_step_end", 30*time.Second - time.Nanosecond, true},
		{"previous_window_start", 30 * time.Second, true},
		{"previous_window_end", 60*time.Second - time.Nanosecond, true},
		{"after_previous_window", 60 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := NewTOTP("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
			v.now = func() time.Time { return start.Add(tc.offset) }
			matched, err := v.MatchedStep("005924")
			if !tc.ok {
				require.ErrorIs(t, err, ErrInvalidTOTP)
				return
			}
			require.NoError(t, err)
			require.Equal(t, step, matched, "persist the code's step, not the verifier's clock step")
			require.NoError(t, v.Validate("005924"))
		})
	}
}

func TestTOTPFixedProfileAgainstOtherGenerators(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	now := time.Unix(1234567890, 0)
	for _, tc := range []struct {
		period uint
		digits otp.Digits
		ok     bool
	}{
		{30, otp.DigitsSix, true}, {15, otp.DigitsSix, false},
		{60, otp.DigitsSix, false}, {30, otp.DigitsEight, false},
	} {
		t.Run(fmt.Sprintf("period_%d_digits_%d", tc.period, tc.digits), func(t *testing.T) {
			code, err := totp.GenerateCodeCustom(secret, now, totp.ValidateOpts{
				Period: tc.period, Digits: tc.digits, Algorithm: otp.AlgorithmSHA1,
			})
			require.NoError(t, err)
			v := NewTOTP(secret)
			v.now = func() time.Time { return now }
			if tc.ok {
				require.NoError(t, v.Validate(code))
			} else {
				require.ErrorIs(t, v.Validate(code), ErrInvalidTOTP)
			}
		})
	}
	// This timestamp puts nonstandard counters outside the accepted window.
	// It does not claim that a short decimal code encodes its period: codes
	// from other periods can coincide with a valid standard-window code.
}

func TestTOTPRejectsMalformedCodes(t *testing.T) {
	v := NewTOTP("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	v.now = func() time.Time { return time.Unix(1234567890, 0) }
	for _, code := range []string{"", "00592", "0005924", "89005924", " 005924", "005924 ", "abcdef", "００５９２４", "000000"} {
		t.Run(code, func(t *testing.T) {
			_, err := v.MatchedStep(code)
			require.ErrorIs(t, err, ErrInvalidTOTP)
			require.ErrorIs(t, v.Validate(code), ErrInvalidTOTP)
		})
	}
}
