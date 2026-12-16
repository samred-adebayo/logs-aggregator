package enroll

import (
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var tokenRE = regexp.MustCompile(`^lagg1\.[A-Za-z0-9_-]{43}\.[0-9a-f]{64}$`)

const goodFP = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestTokenRoundTrip(t *testing.T) {
	tok, secret, err := NewToken(goodFP)
	if err != nil {
		t.Fatal(err)
	}
	if !tokenRE.MatchString(tok) {
		t.Fatalf("token shape = %q", tok)
	}
	gotSecret, gotFP, err := ParseToken(tok)
	if err != nil || gotSecret != secret || gotFP != goodFP {
		t.Errorf("parse = %q, %q, %v", gotSecret, gotFP, err)
	}
	tok2, secret2, _ := NewToken(goodFP)
	if tok2 == tok || secret2 == secret {
		t.Error("two tokens are equal")
	}
	k1, err := NewKey()
	k2, _ := NewKey()
	if err != nil || len(k1) != 43 || k1 == k2 {
		t.Errorf("keys = %q, %q, %v", k1, k2, err)
	}
	if h := Hash(secret); len(h) != 32 || string(h) != string(Hash(secret)) || string(h) == string(Hash(secret2)) {
		t.Error("hash is not a stable SHA-256")
	}
}

func TestParseTokenRejects(t *testing.T) {
	sec := strings.Repeat("a", 43)
	cases := []string{
		"",
		"lagg2." + sec + "." + goodFP,
		"lagg1." + sec,
		"lagg1." + strings.Repeat("a", 10) + "." + goodFP,
		"lagg1." + sec + "." + goodFP[:10],
		"lagg1." + sec + "." + strings.Repeat("z", 64),
		"lagg1." + sec + "." + goodFP + ".extra",
		"SECRETINPUT",
	}
	for _, in := range cases {
		_, _, err := ParseToken(in)
		if err == nil {
			t.Errorf("%q: no error", in)
			continue
		}
		if in != "" && strings.Contains(err.Error(), in) {
			t.Errorf("%q: error quotes the input: %v", in, err)
		}
		if strings.Contains(err.Error(), sec) {
			t.Errorf("error holds secret: %v", err)
		}
	}
}

func TestValidHost(t *testing.T) {
	if ValidHost("vps-1") != nil || ValidHost(strings.Repeat("a", 255)) != nil {
		t.Error("good host refused")
	}
	if ValidHost("") == nil || ValidHost(strings.Repeat("a", 256)) == nil {
		t.Error("bad host accepted")
	}
}

func TestLoadOrCreateCert(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.pem")
	cert, fp, err := LoadOrCreateCert(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, %v", fi, err)
	}
	if len(fp) != 64 || fp != Fingerprint(cert.Certificate[0]) {
		t.Errorf("fingerprint = %q", fp)
	}
	x, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || x.NotAfter.Year() != 9999 {
		t.Errorf("cert = %v, %v", x, err)
	}
	before, _ := os.ReadFile(path)
	_, fp2, err := LoadOrCreateCert(path)
	after, _ := os.ReadFile(path)
	if err != nil || fp2 != fp || string(before) != string(after) {
		t.Errorf("reuse: %v, same fp %v, same bytes %v", err, fp2 == fp, string(before) == string(after))
	}
	if _, fp3, err := LoadCert(path); err != nil || fp3 != fp {
		t.Errorf("LoadCert = %v, %v", fp3, err)
	}

	bad := filepath.Join(t.TempDir(), "bad.pem")
	os.WriteFile(bad, []byte("not a pem file"), 0o600)
	if _, _, err := LoadOrCreateCert(bad); err == nil {
		t.Error("damaged file: no error")
	}
	if b, _ := os.ReadFile(bad); string(b) != "not a pem file" {
		t.Errorf("damaged file was changed: %q", b)
	}
	if _, _, err := LoadOrCreateCert(filepath.Join(t.TempDir(), "no", "such", "hub.pem")); err == nil {
		t.Error("missing folder: no error")
	}
	if _, _, err := LoadCert(filepath.Join(t.TempDir(), "absent.pem")); err == nil {
		t.Error("LoadCert of a missing file: no error")
	}
}

func TestCredentialFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.key")
	if _, err := LoadCredential(path); !os.IsNotExist(err) {
		t.Fatalf("missing file: %v", err)
	}
	want := Credential{Key: "KEYKEYKEY", Fingerprint: goodFP, Host: "vps-1"}
	if err := CheckWritable(path); err != nil {
		t.Fatal(err)
	}
	if err := SaveCredential(path, want); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("stat = %v, %v", fi, err)
	}
	got, err := LoadCredential(path)
	if err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("leftover files: %v", ents)
	}
	for _, body := range []string{"not json KEYKEYKEY", `{"key":"","fingerprint":"` + goodFP + `","host":"h"}`, `{"key":"KEYKEYKEY","fingerprint":"short","host":"h"}`} {
		os.WriteFile(path, []byte(body), 0o600)
		_, err := LoadCredential(path)
		if err == nil || os.IsNotExist(err) || strings.Contains(err.Error(), "KEYKEYKEY") {
			t.Errorf("damaged %q: err = %v", body, err)
		}
	}
	if err := CheckWritable(filepath.Join(dir, "no", "such", "k")); err == nil {
		t.Error("CheckWritable of a missing folder: no error")
	}
}

func TestPinnedConfig(t *testing.T) {
	cfg := PinnedConfig(goodFP)
	if cfg.MinVersion != tls.VersionTLS13 || !cfg.InsecureSkipVerify || cfg.VerifyConnection == nil {
		t.Fatalf("config = %+v", cfg)
	}
	path := filepath.Join(t.TempDir(), "hub.pem")
	cert, fp, _ := LoadOrCreateCert(path)
	ok := PinnedConfig(fp)
	x, _ := x509.ParseCertificate(cert.Certificate[0])
	if err := ok.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{x}}); err != nil {
		t.Errorf("matching cert: %v", err)
	}
	if err := cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{x}}); err == nil {
		t.Error("other cert accepted")
	}
	if err := cfg.VerifyConnection(tls.ConnectionState{}); err == nil {
		t.Error("no cert accepted")
	}
}
