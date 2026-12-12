// Package token implements HMAC-SHA256 signed tickets, passes, PoW nonces, and device bindings.
package token

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"turnstile/internal/config"
)

// ClockSkewTolerance is applied to token timestamps across nodes (D11).
const ClockSkewTolerance = 30 * time.Second

// Token type identifiers embedded in the payload "t" field.
const (
	TypeTicket = "tk"
	TypePass   = "ps"
	TypeNonce  = "nc"
)

// InvalidError describes why a token failed verification.
type InvalidError struct {
	Type   string
	Reason string
}

func (e *InvalidError) Error() string {
	return fmt.Sprintf("invalid %s token: %s", e.Type, e.Reason)
}

func invalid(tokType, reason string) error {
	return &InvalidError{Type: tokType, Reason: reason}
}

// TicketClaims holds the payload of a waiting-room queue ticket.
type TicketClaims struct {
	T   string `json:"t"`
	E   string `json:"e"`
	S   int64  `json:"s"`
	D   string `json:"d"`
	Iat int64  `json:"iat"`
	K   string `json:"k"`
}

// PassClaims holds the payload of an admitted pass.
type PassClaims struct {
	T    string `json:"t"`
	E    string `json:"e"`
	Sid  string `json:"sid"`
	D    string `json:"d"`
	Iat  int64  `json:"iat"`
	Exp  int64  `json:"exp"`
	Seen int64  `json:"seen"`
	K    string `json:"k"`
}

// NonceClaims holds the payload of a PoW challenge nonce.
type NonceClaims struct {
	T   string `json:"t"`
	E   string `json:"e"`
	R   string `json:"r"`
	D   string `json:"d"`
	B   int    `json:"b"`
	Exp int64  `json:"exp"`
	K   string `json:"k"`
}

// KeyRing signs with its primary (first) key and verifies with any configured key.
type KeyRing struct {
	keys  []config.SigningKey
	byKID map[string][]byte
}

// NewKeyRing constructs a KeyRing from validated signing keys.
func NewKeyRing(keys []config.SigningKey) (*KeyRing, error) {
	if len(keys) == 0 {
		return nil, errors.New("at least one signing key is required")
	}
	byKID := make(map[string][]byte, len(keys))
	for _, k := range keys {
		if len(k.Secret) < 32 {
			return nil, fmt.Errorf("key %q shorter than 32 bytes", k.ID)
		}
		byKID[k.ID] = k.Secret
	}
	return &KeyRing{keys: keys, byKID: byKID}, nil
}

// NewDeviceID returns 16 random bytes encoded as base64url.
func NewDeviceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// NewRandomID returns 16 random bytes encoded as base64url (used for inactive-room pass sids and nonce r).
func NewRandomID() string {
	return NewDeviceID()
}

// DeviceHash returns the first 16 bytes of SHA-256(did), base64url-encoded.
func DeviceHash(did string) string {
	sum := sha256.Sum256([]byte(did))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

// DeriveSID deterministically derives a session ID for an admitted ticket so retries are idempotent (§6.6).
func (kr *KeyRing) DeriveSID(event string, seq int64, didHash string) string {
	mac := hmac.New(sha256.New, kr.keys[0].Secret)
	_, _ = mac.Write([]byte("sid|" + event + "|" + strconv.FormatInt(seq, 10) + "|" + didHash))
	sum := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

func (kr *KeyRing) sign(payload any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	b64 := base64.RawURLEncoding.EncodeToString(raw)
	signed := "v1." + b64
	mac := hmac.New(sha256.New, kr.keys[0].Secret)
	_, _ = mac.Write([]byte(signed))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signed + "." + sig, nil
}

func (kr *KeyRing) verifyRaw(tok, expectedType string, dst any) (string, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 || parts[0] != "v1" || parts[1] == "" || parts[2] == "" {
		return "", invalid(expectedType, "malformed")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", invalid(expectedType, "malformed")
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", invalid(expectedType, "malformed")
	}

	var head struct {
		T string `json:"t"`
		K string `json:"k"`
	}
	if err := json.Unmarshal(payloadBytes, &head); err != nil {
		return "", invalid(expectedType, "malformed")
	}
	if head.T != expectedType {
		return "", invalid(expectedType, "wrong_type")
	}
	secret, ok := kr.byKID[head.K]
	if !ok {
		return "", invalid(expectedType, "unknown_kid")
	}

	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("v1." + parts[1]))
	if !hmac.Equal(sigBytes, mac.Sum(nil)) {
		return "", invalid(expectedType, "bad_sig")
	}
	if err := json.Unmarshal(payloadBytes, dst); err != nil {
		return "", invalid(expectedType, "malformed")
	}
	return head.K, nil
}

// SignTicket creates a signed ticket token.
func (kr *KeyRing) SignTicket(event string, seq int64, didHash string, now time.Time) (string, error) {
	return kr.sign(TicketClaims{
		T:   TypeTicket,
		E:   event,
		S:   seq,
		D:   didHash,
		Iat: now.Unix(),
		K:   kr.keys[0].ID,
	})
}

// VerifyTicket validates signature, type, event, device binding, and TTL.
func (kr *KeyRing) VerifyTicket(tok, event, didHash string, now time.Time, ttl time.Duration) (TicketClaims, error) {
	var c TicketClaims
	if _, err := kr.verifyRaw(tok, TypeTicket, &c); err != nil {
		return TicketClaims{}, err
	}
	if c.E != event {
		return TicketClaims{}, invalid(TypeTicket, "wrong_event")
	}
	if c.D == "" || c.D != didHash {
		return TicketClaims{}, invalid(TypeTicket, "device_mismatch")
	}
	skewSec := int64(ClockSkewTolerance.Seconds())
	nowUnix := now.Unix()
	if c.Iat > nowUnix+skewSec {
		return TicketClaims{}, invalid(TypeTicket, "expired")
	}
	if nowUnix-c.Iat > int64(ttl.Seconds())+skewSec {
		return TicketClaims{}, invalid(TypeTicket, "expired")
	}
	return c, nil
}

// SignPass creates a signed pass token.
func (kr *KeyRing) SignPass(c PassClaims) (string, error) {
	c.T = TypePass
	c.K = kr.keys[0].ID
	return kr.sign(c)
}

// VerifyPass validates signature, type, event, device binding, absolute expiry, and idle timeout.
func (kr *KeyRing) VerifyPass(tok, event, didHash string, now time.Time, passIdle time.Duration) (PassClaims, error) {
	var c PassClaims
	if _, err := kr.verifyRaw(tok, TypePass, &c); err != nil {
		return PassClaims{}, err
	}
	if c.E != event {
		return PassClaims{}, invalid(TypePass, "wrong_event")
	}
	if c.D == "" || c.D != didHash {
		return PassClaims{}, invalid(TypePass, "device_mismatch")
	}
	skewSec := int64(ClockSkewTolerance.Seconds())
	nowUnix := now.Unix()
	if nowUnix > c.Exp+skewSec {
		return PassClaims{}, invalid(TypePass, "expired")
	}
	if nowUnix-c.Seen > int64(passIdle.Seconds())+skewSec {
		return PassClaims{}, invalid(TypePass, "idle_expired")
	}
	return c, nil
}

// SignNonce creates a signed proof-of-work challenge nonce token.
func (kr *KeyRing) SignNonce(event, r, didHash string, bits int, exp time.Time) (string, error) {
	return kr.sign(NonceClaims{
		T:   TypeNonce,
		E:   event,
		R:   r,
		D:   didHash,
		B:   bits,
		Exp: exp.Unix(),
		K:   kr.keys[0].ID,
	})
}

// VerifyNonce validates signature, type, event, device binding, and expiry.
func (kr *KeyRing) VerifyNonce(tok, event, didHash string, now time.Time) (NonceClaims, error) {
	var c NonceClaims
	if _, err := kr.verifyRaw(tok, TypeNonce, &c); err != nil {
		return NonceClaims{}, err
	}
	if c.E != event {
		return NonceClaims{}, invalid(TypeNonce, "wrong_event")
	}
	if c.D == "" || c.D != didHash {
		return NonceClaims{}, invalid(TypeNonce, "device_mismatch")
	}
	skewSec := int64(ClockSkewTolerance.Seconds())
	if now.Unix() > c.Exp+skewSec {
		return NonceClaims{}, invalid(TypeNonce, "expired")
	}
	return c, nil
}
