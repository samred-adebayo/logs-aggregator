// Package enroll holds what the link between agent and hub needs to know who
// is who (ADR 0036): join tokens, agent keys, their hashes, the hub's own
// certificate and the agent's key file. It never writes a secret to an error
// message.
package enroll

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	tokenPrefix = "lagg1"
	secretLen   = 43 // base64url characters of 32 random bytes
	fpLen       = 64 // hex characters of a SHA-256 hash

	// MaxHost is the longest host name the hub accepts, in bytes.
	MaxHost = 255
)

// The reasons the hub refuses an agent. A caller tells them apart with
// errors.Is.
var (
	ErrTokenUnknown = errors.New("join token not recognised")
	ErrTokenUsed    = errors.New("join token already used")
	ErrTokenExpired = errors.New("join token expired")
	ErrHostTaken    = errors.New("this host already has an enrolled agent; revoke it first with `hub revoke <host>`")
	ErrKeyUnknown   = errors.New("agent key not recognised")
	ErrRevoked      = errors.New("agent revoked")
)

func random() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NewToken makes a join token for the hub whose certificate has the given
// fingerprint. It returns the whole token, to print, and its secret part, of
// which the hub keeps only the hash.
func NewToken(fingerprint string) (token, secret string, err error) {
	if !isFingerprint(fingerprint) {
		return "", "", errors.New("fingerprint is not 64 hex characters")
	}
	if secret, err = random(); err != nil {
		return "", "", err
	}
	return tokenPrefix + "." + secret + "." + fingerprint, secret, nil
}

// ParseToken splits a join token into its secret and the hub's fingerprint.
// Its errors never quote the input.
func ParseToken(s string) (secret, fingerprint string, err error) {
	parts := strings.Split(s, ".")
	if len(parts) != 3 || parts[0] != tokenPrefix {
		return "", "", errors.New("not a join token: want lagg1.<secret>.<fingerprint>")
	}
	if len(parts[1]) != secretLen {
		return "", "", errors.New("join token has a secret of the wrong length")
	}
	if !isFingerprint(parts[2]) {
		return "", "", errors.New("join token has a fingerprint that is not 64 hex characters")
	}
	return parts[1], parts[2], nil
}

func isFingerprint(s string) bool {
	if len(s) != fpLen {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// NewKey makes an agent key: 32 random bytes in base64url.
func NewKey() (string, error) { return random() }

// Hash is the SHA-256 of a secret or key, as sent. The hub stores only this.
func Hash(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// ValidHost reports why a host name cannot be enrolled, or nil.
func ValidHost(host string) error {
	switch {
	case host == "":
		return errors.New("host name is empty")
	case len(host) > MaxHost:
		return fmt.Errorf("host name is longer than %d bytes", MaxHost)
	}
	return nil
}

func sameFingerprint(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func fingerprintOf(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

// WriteFile0600 writes data to a temporary file with mode 0600 in path's
// folder, syncs it, and renames it to path, so a crash leaves the old file or
// the new one.
func WriteFile0600(path string, data []byte) error {
	return WriteFile0600Unless(context.Background(), path, data)
}

// WriteFile0600Unless is WriteFile0600, but when ctx is done before the rename
// it leaves no new file and returns ctx's error.
func WriteFile0600Unless(ctx context.Context, path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}
