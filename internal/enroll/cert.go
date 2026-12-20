package enroll

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"time"
)

// Fingerprint is the SHA-256 of a certificate's DER bytes, in hex.
func Fingerprint(der []byte) string { return fingerprintOf(der) }

// LoadCert reads the hub's TLS file: a certificate and its private key.
func LoadCert(path string) (tls.Certificate, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("TLS file %s is damaged: it must hold a certificate and its private key", path)
	}
	return cert, fingerprintOf(cert.Certificate[0]), nil
}

// LoadOrCreateCert loads the hub's TLS file, or when it does not exist makes a
// self-signed ECDSA P-256 certificate and writes it there with mode 0600. It
// never replaces a file it cannot read.
func LoadOrCreateCert(path string) (tls.Certificate, string, error) {
	cert, fp, err := LoadCert(path)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return cert, fp, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "logs-aggregator hub"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	data = append(data, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})...)
	if err := WriteFile0600(path, data); err != nil {
		return tls.Certificate{}, "", fmt.Errorf("TLS file %s: %w", path, err)
	}
	return LoadCert(path)
}

// PinnedConfig is the agent's TLS config: it accepts the one certificate with
// this fingerprint and nothing else. Names, dates and authorities are not
// checked, because the fingerprint names one certificate, and the handshake
// still proves the hub holds its private key. This is the only place that sets
// InsecureSkipVerify, and it always sets VerifyConnection beside it.
func PinnedConfig(fingerprint string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // see VerifyConnection below: the pin replaces chain checks
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("hub sent no certificate")
			}
			if !sameFingerprint(fingerprintOf(cs.PeerCertificates[0].Raw), fingerprint) {
				return errors.New("hub certificate does not match the fingerprint in the join token")
			}
			return nil
		},
	}
}
