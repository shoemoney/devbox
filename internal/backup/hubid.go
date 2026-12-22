package backup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// hubIDFile holds this hub's backup identity: its own id on the first line, then
// any ids it adopted (the hub it was restored from). It lives in the data
// directory, so no database migration is needed.
const hubIDFile = ".backup-hub-id"

func newHubID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// HubIDs returns the ids this hub's snapshots carry, its own first.
func HubIDs(dataDir string) ([]string, error) { return hubIDs(dataDir) }

// hubIDs returns the ids whose snapshots this hub may prune, creating its own on
// first use.
func hubIDs(dataDir string) ([]string, error) {
	p := filepath.Join(dataDir, hubIDFile)
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if ids := strings.Fields(string(b)); len(ids) > 0 {
		return ids, nil
	}
	id, err := newHubID()
	if err != nil {
		return nil, err
	}
	return []string{id}, writeHubIDs(dataDir, []string{id})
}

func writeHubIDs(dataDir string, ids []string) error {
	return writeAtomic(filepath.Join(dataDir, hubIDFile), strings.NewReader(strings.Join(slices.Compact(ids), "\n")+"\n"))
}
