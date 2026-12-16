package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
)

// Every method here takes hashes (enroll.Hash), never a token secret or an
// agent key, so the store file holds none.

// AddToken records a join token by its hash.
func (s *Store) AddToken(ctx context.Context, hash []byte, now, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO join_tokens (hash, created_at, expires_at) VALUES (?, ?, ?)`,
		hash, now.UnixNano(), expires.UnixNano())
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	return nil
}

const useTokenSQL = `UPDATE join_tokens SET used_at = ? WHERE hash = ? AND used_at IS NULL AND expires_at > ?`

// Enroll spends a join token and adds an agent for host, in one transaction.
// It returns one of the enroll errors when it refuses; then nothing changed,
// so a token refused for a taken host can still be used. An invalid host name
// is refused before the token is touched.
func (s *Store) Enroll(ctx context.Context, tokenHash, keyHash []byte, host string, now time.Time) error {
	if err := enroll.ValidHost(host); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	defer tx.Rollback()
	// The UPDATE comes first, so the transaction takes the write lock before it
	// reads anything: of many callers with one token exactly one changes a row.
	ts := now.UnixNano()
	res, err := tx.ExecContext(ctx, useTokenSQL, ts, tokenHash, ts)
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	if n == 0 {
		var used sql.NullInt64
		var expires int64
		err := tx.QueryRowContext(ctx, `SELECT used_at, expires_at FROM join_tokens WHERE hash = ?`, tokenHash).Scan(&used, &expires)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return enroll.ErrTokenUnknown
		case err != nil:
			return fmt.Errorf("store %s: %w", s.path, err)
		case used.Valid:
			return enroll.ErrTokenUsed
		default:
			return enroll.ErrTokenExpired
		}
	}
	var taken int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM agents WHERE host = ? AND revoked_at IS NULL`, host).Scan(&taken)
	switch {
	case err == nil:
		return enroll.ErrHostTaken // rolled back: the token stays usable
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agents (key_hash, host, enrolled_at) VALUES (?, ?, ?)`, keyHash, host, ts); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	return nil
}

// AgentHost finds the agent by the hash of its key in one query. It returns
// the host, or enroll.ErrRevoked, or enroll.ErrKeyUnknown, which covers a wrong
// key and an unknown agent alike.
func (s *Store) AgentHost(ctx context.Context, keyHash []byte) (string, error) {
	var host string
	var revoked sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT host, revoked_at FROM agents WHERE key_hash = ?`, keyHash).Scan(&host, &revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", enroll.ErrKeyUnknown
	case err != nil:
		return "", fmt.Errorf("store %s: %w", s.path, err)
	case revoked.Valid:
		return "", enroll.ErrRevoked
	}
	return host, nil
}

// RevokeAgent shuts out the active agent of host. When there is none, the
// error lists the enrolled hosts.
func (s *Store) RevokeAgent(ctx context.Context, host string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET revoked_at = ? WHERE host = ? AND revoked_at IS NULL`, now.UnixNano(), host)
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	} else if n > 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT host FROM agents WHERE revoked_at IS NULL`)
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return fmt.Errorf("store %s: %w", s.path, err)
		}
		hosts = append(hosts, h)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	sort.Strings(hosts)
	list := "none"
	if len(hosts) > 0 {
		list = strings.Join(hosts, ", ")
	}
	return fmt.Errorf("no enrolled agent for host %q; enrolled hosts: %s", host, list)
}
