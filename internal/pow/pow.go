// Package pow implements adaptive SHA-256 proof-of-work challenges and verification.
package pow

import (
	"crypto/sha256"
	"math"
	"strconv"
	"turnstile/internal/config"
)

// Verifier computes adaptive challenge difficulties and verifies PoW solutions.
type Verifier struct {
	cfg config.PoWConfig
}

// New constructs a PoW Verifier from cfg.
func New(cfg config.PoWConfig) *Verifier {
	return &Verifier{cfg: cfg}
}

// Difficulty returns the required leading zero bits for the observed cluster join rate.
func (v *Verifier) Difficulty(joinRate float64) int {
	if !v.cfg.Enabled || v.cfg.MaxBits <= 0 {
		return 0
	}
	base := max(0, v.cfg.BaseBits)
	maxB := max(base, v.cfg.MaxBits)
	baseline := v.cfg.BaselineJoinRate
	if baseline <= 0 {
		return base
	}
	ratio := joinRate / baseline
	if ratio <= 1.0 {
		return base
	}
	extra := int(math.Floor(math.Log2(ratio)))
	return min(maxB, base+extra)
}

// Verify checks whether SHA-256(r + ":" + strconv.FormatUint(solution, 10)) has at least bits leading zero bits.
func (v *Verifier) Verify(r string, solution uint64, bits int) bool {
	return Verify(r, solution, bits)
}

// Verify checks whether SHA-256(r + ":" + solution) has at least bits leading zero bits.
func Verify(r string, solution uint64, bits int) bool {
	if bits <= 0 {
		return true
	}
	if bits > 256 || r == "" {
		return false
	}
	msg := r + ":" + strconv.FormatUint(solution, 10)
	sum := sha256.Sum256([]byte(msg))
	return HasLeadingZeroBits(sum[:], bits)
}

// Solve finds the smallest non-negative integer solution satisfying bits leading zero bits on r.
func Solve(r string, bits int) uint64 {
	if bits <= 0 {
		return 0
	}
	for sol := uint64(0); ; sol++ {
		if Verify(r, sol, bits) {
			return sol
		}
	}
}

// HasLeadingZeroBits returns true when digest begins with at least bits zero bits (big-endian).
func HasLeadingZeroBits(digest []byte, bits int) bool {
	if bits <= 0 {
		return true
	}
	fullBytes := bits / 8
	remBits := bits % 8
	if fullBytes > len(digest) || (fullBytes == len(digest) && remBits > 0) {
		return false
	}
	for i := 0; i < fullBytes; i++ {
		if digest[i] != 0 {
			return false
		}
	}
	if remBits > 0 {
		mask := byte(0xff) << (8 - remBits)
		if digest[fullBytes]&mask != 0 {
			return false
		}
	}
	return true
}
