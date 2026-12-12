package token

import (
	"testing"
	"time"
	"turnstile/internal/config"
)

func FuzzVerifyTokens(f *testing.F) {
	keys := []config.SigningKey{{ID: "k1", Secret: []byte("0123456789abcdef0123456789abcdef")}} //nolint:gosec // Test key.
	kr, err := NewKeyRing(keys)
	if err != nil {
		f.Fatal(err)
	}
	now := time.Unix(1700000000, 0).UTC()
	didHash := DeviceHash("dev-seed")
	validTk, _ := kr.SignTicket("results-day", 42, didHash, now)
	validPs, _ := kr.SignPass(PassClaims{E: "results-day", Sid: "s1", D: didHash, Iat: now.Unix(), Exp: now.Add(time.Hour).Unix(), Seen: now.Unix()})
	validNc, _ := kr.SignNonce("results-day", "deadbeef", didHash, 16, now.Add(time.Minute))

	f.Add(validTk, "results-day", didHash)
	f.Add(validPs, "results-day", didHash)
	f.Add(validNc, "results-day", didHash)
	f.Add("", "", "")
	f.Add("v1.bad.sig", "results-day", didHash)
	f.Add("v2.a.b.c", "results-day", didHash)
	f.Add("v1.!!!.@@@", "results-day", didHash)

	f.Fuzz(func(_ *testing.T, tok, event, dh string) {
		_, _ = kr.VerifyTicket(tok, event, dh, now, time.Hour)
		_, _ = kr.VerifyPass(tok, event, dh, now, 10*time.Minute)
		_, _ = kr.VerifyNonce(tok, event, dh, now)
	})
}
