package token

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"turnstile/internal/config"
)

func testKeys() []config.SigningKey {
	return []config.SigningKey{
		{ID: "k2", Secret: []byte("second-signing-key-at-least-32-bytes-long")},
		{ID: "k1", Secret: []byte("first-signing-key-at-least-32-bytes-long!")},
	}
}

func TestTicketPassNonceRoundTripAndTamper(t *testing.T) {
	kr, err := NewKeyRing(testKeys())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	did := NewDeviceID()
	didHash := DeviceHash(did)
	otherHash := DeviceHash(NewDeviceID())

	// Ticket round-trip.
	tk, err := kr.SignTicket("results-day", 42, didHash, now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := kr.VerifyTicket(tk, "results-day", didHash, now.Add(time.Hour), 6*time.Hour)
	if err != nil || c.S != 42 {
		t.Fatalf("VerifyTicket = %+v, err=%v", c, err)
	}

	// Tamper payload (change seq without updating signature).
	parts := strings.Split(tk, ".")
	rawJSON, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var m map[string]any
	_ = json.Unmarshal(rawJSON, &m)
	m["s"] = 1
	tamperedBytes, _ := json.Marshal(m)
	tampered := "v1." + base64.RawURLEncoding.EncodeToString(tamperedBytes) + "." + parts[2]
	if _, err := kr.VerifyTicket(tampered, "results-day", didHash, now, 6*time.Hour); err == nil {
		t.Fatal("expected tampered ticket rejection")
	}

	// Wrong event & wrong device.
	if _, err := kr.VerifyTicket(tk, "other-event", didHash, now, 6*time.Hour); err == nil {
		t.Fatal("expected wrong event rejection")
	}
	if _, err := kr.VerifyTicket(tk, "results-day", otherHash, now, 6*time.Hour); err == nil {
		t.Fatal("expected device mismatch rejection")
	}

	// Pass cannot be used as ticket; pass checks exp and idle.
	ps, err := kr.SignPass(PassClaims{
		E:    "results-day",
		Sid:  kr.DeriveSID("results-day", 42, didHash),
		D:    didHash,
		Iat:  now.Unix(),
		Exp:  now.Add(30 * time.Minute).Unix(),
		Seen: now.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kr.VerifyTicket(ps, "results-day", didHash, now, 6*time.Hour); err == nil {
		t.Fatal("expected pass rejected as ticket")
	}
	if _, err := kr.VerifyPass(ps, "results-day", didHash, now.Add(5*time.Minute), 10*time.Minute); err != nil {
		t.Fatalf("valid pass rejected: %v", err)
	}
	if _, err := kr.VerifyPass(ps, "results-day", didHash, now.Add(11*time.Minute), 10*time.Minute); err == nil {
		t.Fatal("expected idle pass expiration")
	}

	// Nonce round-trip and expiry.
	nc, err := kr.SignNonce("results-day", NewRandomID(), didHash, 16, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kr.VerifyNonce(nc, "results-day", didHash, now.Add(time.Minute)); err != nil {
		t.Fatalf("VerifyNonce: %v", err)
	}
	if _, err := kr.VerifyNonce(nc, "results-day", didHash, now.Add(3*time.Minute)); err == nil {
		t.Fatal("expected expired nonce rejection")
	}

	// Key rotation: token signed by old k1 still verifies when k2 is primary.
	oldKR, _ := NewKeyRing([]config.SigningKey{testKeys()[1]})
	oldTk, _ := oldKR.SignTicket("results-day", 99, didHash, now)
	if _, err := kr.VerifyTicket(oldTk, "results-day", didHash, now, 6*time.Hour); err != nil {
		t.Fatalf("rotated key verification failed: %v", err)
	}
}
