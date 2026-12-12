package core

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gosuda/flats/internal/durable"
)

// The local credential of docs/spec/built-in-auth.md (rules 48 to 53): the host writes a new one at each start, and
// the `flats` command on the host reads it from the data directory.

// LocalCredentialFile is the name of the file of the local credential in the data directory.
const LocalCredentialFile = "cli.credential"

// The prefixes of a credential that a request sends as `Authorization: Bearer` (rules 34, 39 and 48).
const (
	LocalCredentialPrefix = "flats_lc_"
	ClientTokenPrefix     = "flats_tk_"
)

// HostCLIActor is the audit actor of a request with the local credential (rule 52).
const HostCLIActor = "the host CLI"

// newCredential returns prefix and 32 random bytes in unpadded base64url.
func newCredential(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// WriteLocalCredential writes a new local credential and the port of the management listener to the file of dataDir,
// atomically and with mode 0600 (the data directory's access list on Windows), and returns the value. An error names
// the path (rule 48).
func WriteLocalCredential(dataDir string, port int) (string, error) {
	path := filepath.Join(dataDir, LocalCredentialFile)
	value, err := newCredential(LocalCredentialPrefix)
	if err == nil {
		err = writeCredentialFile(path, value+"\n"+strconv.Itoa(port)+"\n")
	}
	if err != nil {
		return "", fmt.Errorf("write the local credential %s: %w", path, err)
	}
	return value, nil
}

// writeCredentialFile replaces path with text through a new file, which os.CreateTemp makes with mode 0600.
func writeCredentialFile(path, text string) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+LocalCredentialFile+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return durable.Rename(f.Name(), path)
}

// RemoveLocalCredential removes the file of the local credential of dataDir, when there is one (rule 48).
func RemoveLocalCredential(dataDir string) error {
	err := os.Remove(filepath.Join(dataDir, LocalCredentialFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ReadLocalCredential reads the local credential of dataDir and the port that it is valid on (rule 50).
func ReadLocalCredential(dataDir string) (value string, port int, err error) {
	path := filepath.Join(dataDir, LocalCredentialFile)
	b, err := durable.ReadFile(path)
	if err != nil {
		return "", 0, err
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) == 2 && strings.HasPrefix(lines[0], LocalCredentialPrefix) {
		port, err = strconv.Atoi(lines[1])
		if err == nil && port > 0 && port <= 65535 {
			return lines[0], port, nil
		}
	}
	return "", 0, fmt.Errorf("%s is not a local credential of Flats", path)
}

// SameCredential compares a credential that a request sent with the one the host holds, in constant time. An empty
// held value matches nothing.
func SameCredential(sent, held string) bool {
	return held != "" && subtle.ConstantTimeCompare([]byte(sent), []byte(held)) == 1
}
