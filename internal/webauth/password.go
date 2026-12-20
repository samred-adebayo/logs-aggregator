// Package webauth decides who may read the hub's page and API (ADR 0037): the
// password file, the sessions of the browsers that logged in, and the waits
// after wrong passwords. It never writes a password, a hash or a session to an
// error message.
package webauth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
)

const (
	// rounds makes each guess at a stolen hash slow. A file may ask for more
	// than this, up to maxRounds, but never for fewer.
	rounds    = 600_000
	maxRounds = 10_000_000
	scheme    = "pbkdf2-sha256"
	saltLen   = 16
	keyLen    = sha256.Size

	// MinPassword is the shortest password, in characters. MaxPassword is the
	// longest, in bytes, so that it always fits in a login request.
	MinPassword = 12
	MaxPassword = 1024
)

// Hash is what the hub knows about the password: enough to check one, not
// enough to read it.
type Hash struct {
	rounds    int
	salt, key []byte
}

// CheckPassword reports why a password cannot be used, or nil. Its errors
// never quote it.
func CheckPassword(password string) error {
	switch {
	case !utf8.ValidString(password):
		return errors.New("the password is not valid UTF-8 text")
	case strings.ContainsFunc(password, unicode.IsControl):
		// Such as a Tab, or an arrow key pressed while typing unseen.
		return errors.New("the password holds a key that can't be typed into the login page, such as Tab or an arrow")
	case utf8.RuneCountInString(password) < MinPassword:
		return fmt.Errorf("the password is too short: use at least %d characters", MinPassword)
	case len(password) > MaxPassword:
		return fmt.Errorf("the password is too long: use at most %d bytes", MaxPassword)
	}
	return nil
}

// HashPassword hashes a password with a new random salt.
func HashPassword(password string) (Hash, error) {
	if err := CheckPassword(password); err != nil {
		return Hash{}, err
	}
	h := Hash{rounds: rounds, salt: make([]byte, saltLen)}
	if _, err := rand.Read(h.salt); err != nil {
		return Hash{}, fmt.Errorf("random bytes: %w", err)
	}
	var err error
	h.key, err = h.derive(password)
	return h, err
}

func (h Hash) derive(password string) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, h.salt, h.rounds, keyLen)
}

// matches reports whether password is the one that was hashed.
func (h Hash) matches(password string) bool {
	key, err := h.derive(password)
	return err == nil && len(h.key) == keyLen && subtle.ConstantTimeCompare(key, h.key) == 1
}

// The file holds one line: pbkdf2-sha256$600000$<salt>$<key>, in base64.
func (h Hash) line() string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s\n", scheme, h.rounds, b64.EncodeToString(h.salt), b64.EncodeToString(h.key))
}

func parseHash(s string) (Hash, bool) {
	parts := strings.Split(strings.TrimSpace(s), "$")
	if len(parts) != 4 || parts[0] != scheme {
		return Hash{}, false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < rounds || n > maxRounds {
		return Hash{}, false
	}
	b64 := base64.RawStdEncoding.Strict()
	salt, err1 := b64.DecodeString(parts[2])
	key, err2 := b64.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(salt) < saltLen || len(key) != keyLen {
		return Hash{}, false
	}
	return Hash{rounds: n, salt: salt, key: key}, true
}

// readHash reads a password file and what its mode allows.
func readHash(path string) (Hash, os.FileMode, error) {
	// Before opening it: opening a pipe would wait for ever.
	if info, err := os.Stat(path); err != nil {
		return Hash{}, 0, fmt.Errorf("password file: %w", err)
	} else if !info.Mode().IsRegular() {
		return Hash{}, 0, fmt.Errorf("password file %s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return Hash{}, 0, fmt.Errorf("password file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Hash{}, 0, fmt.Errorf("password file: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return Hash{}, 0, fmt.Errorf("password file: %w", err)
	}
	h, ok := parseHash(string(data))
	if !ok {
		return Hash{}, 0, fmt.Errorf("%s is not a password file, or is a damaged one; make a new one with `hub password`, at another path", path)
	}
	return h, info.Mode().Perm(), nil
}

// Load reads the password file. It refuses a file that every user of the
// machine can read or replace.
func Load(path string) (Hash, error) {
	h, mode, err := readHash(path)
	if err != nil {
		return Hash{}, err
	}
	if mode&0o007 != 0 {
		return Hash{}, fmt.Errorf("password file %s is open to every user of this machine (mode %04o); run `chmod 600 %s`", path, mode, path)
	}
	return h, nil
}

// CheckReplaceable reports why Save must not write to path, or nil. It lets a
// password file be replaced, and nothing else: a slip such as the path of the
// store or of the hub's key would destroy that file.
func CheckReplaceable(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_, _, err := readHash(path)
	return err
}

// Save writes the password file with mode 0600, in place of the one before.
// When ctx ends first, it changes nothing and returns ctx's error.
func Save(ctx context.Context, path string, h Hash) error {
	if err := CheckReplaceable(path); err != nil {
		return err
	}
	if err := enroll.WriteFile0600Unless(ctx, path, []byte(h.line())); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("password file %s: %w", path, err)
	}
	return nil
}
