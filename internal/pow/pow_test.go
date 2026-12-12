package pow

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
	"turnstile/internal/config"
)

func TestDifficultyFormulaAndBounds(t *testing.T) {
	v := New(config.PoWConfig{
		Enabled:          true,
		BaseBits:         16,
		MaxBits:          22,
		BaselineJoinRate: 50,
	})
	if got := v.Difficulty(0); got != 16 {
		t.Fatalf("joinRate=0 -> %d, want 16", got)
	}
	if got := v.Difficulty(50); got != 16 {
		t.Fatalf("joinRate=50 -> %d, want 16", got)
	}
	if got := v.Difficulty(100); got != 17 {
		t.Fatalf("joinRate=100 -> %d, want 17", got)
	}
	if got := v.Difficulty(200); got != 18 {
		t.Fatalf("joinRate=200 -> %d, want 18", got)
	}
	if got := v.Difficulty(100000); got != 22 {
		t.Fatalf("joinRate=100000 -> %d, want 22", got)
	}

	off := New(config.PoWConfig{Enabled: false, BaseBits: 16, MaxBits: 22, BaselineJoinRate: 50})
	if got := off.Difficulty(1000); got != 0 {
		t.Fatalf("disabled PoW -> %d, want 0", got)
	}
}

func TestSolveAndVerifyVectors(t *testing.T) {
	if !Verify("abc", 0, 0) {
		t.Fatalf("0 bits should always verify")
	}
	if Verify("abc", 0, 257) || Verify("", 0, 8) {
		t.Fatalf("invalid bits or empty challenge verified")
	}
	for _, bits := range []int{1, 8, 12, 16} {
		sol := Solve("turnstile-vec", bits)
		if !Verify("turnstile-vec", sol, bits) {
			t.Fatalf("failed to verify own solution at bits=%d", bits)
		}
	}
	// Exact NIST-like digest check for "abc:0".
	sum := sha256.Sum256([]byte("abc:0"))
	wantZero := 0
	for b := 1; b <= 16; b++ {
		if HasLeadingZeroBits(sum[:], b) {
			wantZero = b
		} else {
			break
		}
	}
	if !Verify("abc", 0, wantZero) || Verify("abc", 0, wantZero+1) {
		t.Fatalf("boundary leading-zero check mismatch at %d bits", wantZero)
	}
}

func TestJSSHA256ParityWithNode(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}

	jsPath, err := filepath.Abs(filepath.Join("..", "room", "web", "sha256.js"))
	if err != nil {
		t.Fatal(err)
	}

	inputs := make([]string, 1000)
	inputs[0] = ""
	inputs[1] = "abc"
	inputs[2] = "abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"
	inputs[3] = "utf8-check-é-λ-🚀"
	for i := 4; i < len(inputs); i++ {
		var buf [24]byte
		_, _ = rand.Read(buf[:])
		inputs[i] = hex.EncodeToString(buf[:i%24]) + ":" + string(rune('0'+i%10))
	}

	inJSON, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}

	script := `
const fs = require("fs");
require(process.argv[1]);
const inputs = JSON.parse(fs.readFileSync(0, "utf8"));
const out = inputs.map(s => Buffer.from(globalThis.turnstileSHA256(s)).toString("hex"));
process.stdout.write(JSON.stringify(out));
`
	cmd := exec.Command(nodeBin, "-e", script, jsPath) //nolint:gosec // invokes local node binary with fixed test script
	cmd.Stdin = bytes.NewReader(inJSON)
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node parity run failed: %v\n%s", err, string(outBytes))
	}

	var hexOut []string
	if err := json.Unmarshal(outBytes, &hexOut); err != nil {
		t.Fatalf("decode node output: %v", err)
	}
	if len(hexOut) != len(inputs) {
		t.Fatalf("got %d digests, want %d", len(hexOut), len(inputs))
	}
	for i, s := range inputs {
		sum := sha256.Sum256([]byte(s))
		want := hex.EncodeToString(sum[:])
		if hexOut[i] != want {
			t.Fatalf("mismatch at index %d (%q): js=%s go=%s", i, s, hexOut[i], want)
		}
	}
}
