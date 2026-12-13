package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Codes are 16 characters of Crockford base32 (80 random bits), shown as
// XXXX-XXXX-XXXX-XXXX. Input is case-insensitive, ignores dashes and spaces,
// and reads O as 0 and I or L as 1, so codes survive being read out loud.
const (
	codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	codeLen      = 16
)

// End-to-end encryption keys use the same alphabet, 26 characters (130
// random bits), so a key can be typed in like a code if it has to be. The
// join page normalizes it the same way before deriving the media key.
const e2eeKeyLen = 26

// generateCode returns a new code without dashes; formatCode adds them.
func generateCode() string { return randomBase32(codeLen) }

// generateE2EEKey returns a new end-to-end encryption key without dashes.
func generateE2EEKey() string { return randomBase32(e2eeKeyLen) }

func randomBase32(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never returns an error; it crashes the program instead
	var s strings.Builder
	for _, v := range b {
		s.WriteByte(codeAlphabet[v&31]) // 256 is a multiple of 32, so no bias
	}
	return s.String()
}

// formatCode groups a normalized code in fours for reading.
func formatCode(c string) string {
	var s strings.Builder
	for i := 0; i < len(c); i++ {
		if i > 0 && i%4 == 0 {
			s.WriteByte('-')
		}
		s.WriteByte(c[i])
	}
	return s.String()
}

// normalizeCode returns the canonical form of a typed code, or false if it
// can't be a code.
func normalizeCode(in string) (string, bool) {
	if len(in) > 64 {
		return "", false
	}
	var s strings.Builder
	for _, r := range strings.ToUpper(in) {
		switch r {
		case '-', ' ':
			continue
		case 'O':
			r = '0'
		case 'I', 'L':
			r = '1'
		}
		if r > 127 || !strings.ContainsRune(codeAlphabet, r) {
			return "", false
		}
		s.WriteRune(r)
	}
	if s.Len() != codeLen {
		return "", false
	}
	return s.String(), true
}

// hashCode is what the store keeps instead of the code. Codes have 80 bits of
// randomness, so a plain hash is enough: there's nothing to guess offline.
func hashCode(normalized string) string {
	h := sha256.Sum256([]byte("screenshare-code:" + normalized))
	return hex.EncodeToString(h[:])
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func isHexID(s string, n int) bool {
	if len(s) != 2*n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
