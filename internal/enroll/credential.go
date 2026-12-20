package enroll

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Credential is what the agent keeps in its key file: its key, the
// fingerprint of the hub it belongs to, and the host it enrolled as.
type Credential struct {
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint"`
	Host        string `json:"host"`
}

// LoadCredential reads the key file. A missing file gives an error for which
// os.IsNotExist is true. A damaged file gives an error that quotes nothing.
func LoadCredential(path string) (Credential, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Credential{}, err
	}
	var c Credential
	if json.Unmarshal(data, &c) != nil || c.Key == "" || !isFingerprint(c.Fingerprint) || ValidHost(c.Host) != nil {
		return Credential{}, fmt.Errorf("key file %s is damaged; delete it and enrol again with a new token", path)
	}
	return c, nil
}

// SaveCredential writes the key file with mode 0600.
func SaveCredential(path string, c Credential) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := WriteFile0600(path, append(data, '\n')); err != nil {
		return fmt.Errorf("key file %s: %w", path, err)
	}
	return nil
}

// CheckWritable reports whether a file can be created next to path, so a bad
// path is found before a token is spent on it.
func CheckWritable(path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("key file %s: %w", path, err)
	}
	f.Close()
	return os.Remove(f.Name())
}
