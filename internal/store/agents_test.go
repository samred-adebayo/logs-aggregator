package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
)

var now0 = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

func h(s string) []byte { return enroll.Hash(s) }

func TestEnrollRefusals(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.AddToken(bg, h("fresh"), now0, now0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Exactly at the hour the token is expired; 1 ns before it works.
	if err := s.Enroll(bg, h("fresh"), h("k0"), "a", now0.Add(time.Hour)); !errors.Is(err, enroll.ErrTokenExpired) {
		t.Errorf("at the hour: %v", err)
	}
	if err := s.Enroll(bg, h("fresh"), h("k1"), "a", now0.Add(time.Hour-1)); err != nil {
		t.Errorf("1ns before: %v", err)
	}
	if err := s.Enroll(bg, h("fresh"), h("k2"), "b", now0); !errors.Is(err, enroll.ErrTokenUsed) {
		t.Errorf("used: %v", err)
	}
	if err := s.Enroll(bg, h("nope"), h("k3"), "b", now0); !errors.Is(err, enroll.ErrTokenUnknown) {
		t.Errorf("unknown: %v", err)
	}
	if err := s.AddToken(bg, h("t2"), now0, now0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Enroll(bg, h("t2"), h("k4"), "", now0); err == nil {
		t.Error("empty host: no error")
	}
	if err := s.Enroll(bg, h("t2"), h("k4"), strings.Repeat("a", 256), now0); err == nil {
		t.Error("long host: no error")
	}
	if err := s.Enroll(bg, h("t2"), h("k4"), "b", now0); err != nil {
		t.Errorf("token spent by a refused host name: %v", err)
	}
	host, err := s.AgentHost(bg, h("k1"))
	if err != nil || host != "a" {
		t.Errorf("AgentHost = %q, %v", host, err)
	}
	if _, err := s.AgentHost(bg, h("k0")); !errors.Is(err, enroll.ErrKeyUnknown) {
		t.Errorf("unknown key: %v", err)
	}
}

func TestEnrollHostTaken(t *testing.T) {
	s, _ := openTemp(t)
	for _, tok := range []string{"t1", "t2"} {
		if err := s.AddToken(bg, h(tok), now0, now0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Enroll(bg, h("t1"), h("k1"), "a", now0); err != nil {
		t.Fatal(err)
	}
	if err := s.Enroll(bg, h("t2"), h("k2"), "a", now0); !errors.Is(err, enroll.ErrHostTaken) {
		t.Fatalf("second agent for a host: %v", err)
	}
	if err := s.Enroll(bg, h("t2"), h("k2"), "b", now0); err != nil {
		t.Errorf("the token should still work for another host: %v", err)
	}
}

func TestEnrollOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	s1, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s1.AddToken(bg, h("once"), now0, now0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	const n = 20
	var ok, other atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := s1
			if i%2 == 1 {
				s = s2
			}
			<-start
			err := s.Enroll(bg, h("once"), h(fmt.Sprint("key", i)), fmt.Sprint("host", i), now0)
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, enroll.ErrTokenUsed):
			default:
				other.Add(1)
				t.Errorf("agent %d: %v", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if ok.Load() != 1 {
		t.Errorf("%d enrolled, want exactly 1", ok.Load())
	}
	var rows int
	if err := s1.db.QueryRow("SELECT COUNT(*) FROM agents").Scan(&rows); err != nil || rows != 1 {
		t.Errorf("agents rows = %d, %v", rows, err)
	}
}

func TestRevoke(t *testing.T) {
	s, _ := openTemp(t)
	err := s.RevokeAgent(bg, "ghost", now0)
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Errorf("unknown host: %v", err)
	}
	for i, host := range []string{"a", "b"} {
		tok := fmt.Sprint("t", i)
		s.AddToken(bg, h(tok), now0, now0.Add(time.Hour))
		if err := s.Enroll(bg, h(tok), h("key-"+host), host, now0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RevokeAgent(bg, "ghost", now0); err == nil || !strings.Contains(err.Error(), "a, b") {
		t.Errorf("the error should list the enrolled hosts: %v", err)
	}
	if err := s.RevokeAgent(bg, "a", now0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentHost(bg, h("key-a")); !errors.Is(err, enroll.ErrRevoked) {
		t.Errorf("revoked key: %v", err)
	}
	if host, err := s.AgentHost(bg, h("key-b")); err != nil || host != "b" {
		t.Errorf("other agent: %q, %v", host, err)
	}
	if err := s.RevokeAgent(bg, "a", now0); err == nil {
		t.Error("revoking twice: no error")
	}
	s.AddToken(bg, h("t9"), now0, now0.Add(time.Hour))
	if err := s.Enroll(bg, h("t9"), h("key-a2"), "a", now0); err != nil {
		t.Errorf("enrolling the host again: %v", err)
	}
	if host, err := s.AgentHost(bg, h("key-a2")); err != nil || host != "a" {
		t.Errorf("new agent: %q, %v", host, err)
	}
	if _, err := s.AgentHost(bg, h("key-a")); !errors.Is(err, enroll.ErrRevoked) {
		t.Errorf("old key after re-enrol: %v", err)
	}
}

func TestUpgradeFromV1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(oldSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(insertSQL, "h", "web", t0.UnixNano(), 1, []byte("kept"), "", "", "", "", 0, 1); err != nil {
		t.Fatal(err)
	}
	db.Close()

	var wg sync.WaitGroup
	stores := make([]*Store, 2)
	errs := make([]error, 2)
	for i := range stores {
		wg.Add(1)
		go func() { defer wg.Done(); stores[i], errs[i] = Open(path) }()
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("open %d: %v", i, e)
		}
		defer stores[i].Close()
	}
	got, err := stores[0].Last(bg, "h", "web", time.Time{}, 10)
	if err != nil || !reflect.DeepEqual(texts(got), []string{"kept"}) {
		t.Errorf("lines = %v, %v", texts(got), err)
	}
	if err := stores[1].AddToken(bg, h("x"), now0, now0.Add(time.Hour)); err != nil {
		t.Errorf("new tables: %v", err)
	}
	if v := userVersion(t, path); v != 2 {
		t.Errorf("user_version = %d", v)
	}
}
