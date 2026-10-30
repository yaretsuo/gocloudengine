package auth

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

const (
	// defaultTOTPPeriod is the validity window of a TOTP code. It matches the
	// Google Authenticator default.
	defaultTOTPPeriod    = 30 * time.Second
	defaultTOTPPeriodSec = 30 // seconds; the pquerna library expects seconds here
	defaultTOTPDigits    = 6
	totpIssuer           = "gocloudengine"
)

var ErrInvalidTOTP = errors.New("invalid totp code")

// TOTP is a time-based one-time password bound to a per-user secret and
// compatible with Google Authenticator and similar clients. Enrollment and
// verification use the same parameters, so clients never drift.
type TOTP struct {
	secret string
	period time.Duration
	digits int
	now    func() time.Time
}

// NewTOTP binds a TOTP instance to a base32 secret. A non-positive period
// falls back to the default validity window.
func NewTOTP(secret string, period time.Duration) *TOTP {
	if period <= 0 {
		period = defaultTOTPPeriod
	}
	return &TOTP{
		secret: secret,
		period: period,
		digits: defaultTOTPDigits,
		now:    time.Now,
	}
}

func (t *TOTP) Now() time.Time { return t.now() }

// GenerateCode returns the current TOTP code for the bound secret.
func (t *TOTP) GenerateCode() (string, error) {
	code, err := totp.GenerateCodeCustom(t.secret, t.now(), totp.ValidateOpts{
		Period:    defaultTOTPPeriodSec,
		Digits:    otp.Digits(defaultTOTPDigits),
		Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		return "", err
	}
	return code, nil
}

// Validate checks a user-supplied code against the bound secret. One step of
// skew before or after the current time is tolerated to absorb clock drift.
func (t *TOTP) Validate(code string) error {
	valid, err := totp.ValidateCustom(code, t.secret, t.now(), totp.ValidateOpts{
		Period:    defaultTOTPPeriodSec,
		Digits:    otp.Digits(defaultTOTPDigits),
		Algorithm: otp.AlgorithmSHA1,
		Skew:      1,
	})
	if err != nil {
		return err
	}
	if !valid {
		return ErrInvalidTOTP
	}
	return nil
}

// GenerateTOTPKey creates a new TOTP key for an account. The secret is randomly
// generated and doubles as the QR enrollment payload and the login factor.
func GenerateTOTPKey(account string) (*otp.Key, error) {
	return totp.Generate(totp.GenerateOpts{
		Issuer:      totpIssuer,
		AccountName: account,
		Period:      defaultTOTPPeriodSec,
		SecretSize:  20,
		Digits:      otp.Digits(defaultTOTPDigits),
		Algorithm:   otp.AlgorithmSHA1,
	})
}

// QRCodePNG renders a TOTP key as a QR code encoded in PNG bytes.
func QRCodePNG(key *otp.Key, width, height int) ([]byte, error) {
	img, err := key.Image(width, height)
	if err != nil {
		return nil, fmt.Errorf("render totp qr code: %w", err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode totp qr code: %w", err)
	}
	return buf.Bytes(), nil
}
