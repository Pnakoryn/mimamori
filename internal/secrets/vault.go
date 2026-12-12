// SPDX-License-Identifier: GPL-3.0-or-later

// Package secrets keeps the credentials set in the web UI (docs/DESIGN.md, "Secrets").
//
// Values are sealed with AES-256-GCM under a key kept in data_dir/secret.key (mode 0600,
// created on first start) and stored in the secrets table; the secret's name is bound into
// each ciphertext as additional data. A Vault never hands a value to anything but the
// component that uses it: Status and the audit log carry only whether a secret is set,
// where it comes from and when it changed.
//
// The configuration wins over the store: a secret set through an environment variable, a
// *_file or the config file is used as it is and cannot be changed in the UI (Resolver).
package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// KeyFile is the name of the key file in data_dir.
const KeyFile = "secret.key"

// MaxValue bounds the length of a secret value.
const MaxValue = 8 << 10

const keyLen = 32

var (
	// ErrNoKey means data_dir has no secret.key yet.
	ErrNoKey = errors.New("secrets: no " + KeyFile + " in data_dir")
	// ErrUnreadable means a stored secret cannot be decrypted: it was sealed under another
	// key (secret.key was replaced or lost) or the row was tampered with.
	ErrUnreadable = errors.New("secrets: a stored secret cannot be decrypted with this " + KeyFile +
		" (was the key file replaced or lost?); set it again")
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}$`)

// Vault seals and opens the secrets of one database.
type Vault struct {
	st    *store.Store
	aead  cipher.AEAD
	keyID string
	now   func() time.Time
}

// Open returns the vault of the database, creating data_dir/secret.key on first use.
func Open(st *store.Store, dataDir string) (*Vault, error) {
	key, err := readKey(dataDir)
	if errors.Is(err, ErrNoKey) {
		key, err = createKey(dataDir)
	}
	if err != nil {
		return nil, err
	}
	return New(st, key)
}

// Load returns the vault when data_dir already has a key; ErrNoKey otherwise. It never
// creates anything (doctor).
func Load(st *store.Store, dataDir string) (*Vault, error) {
	key, err := readKey(dataDir)
	if err != nil {
		return nil, err
	}
	return New(st, key)
}

// New returns a vault with the given 32-byte key (tests).
func New(st *store.Store, key []byte) (*Vault, error) {
	if len(key) != keyLen {
		return nil, fmt.Errorf("secrets: the key must be %d bytes", keyLen)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte("mimamori secret key id\x00"), key...))
	return &Vault{st: st, aead: aead, keyID: hex.EncodeToString(sum[:8]), now: time.Now}, nil
}

// KeyPath returns the path of the key file in dataDir.
func KeyPath(dataDir string) string { return filepath.Join(dataDir, KeyFile) }

// readKey reads the hex-encoded key. A key file that others can read is refused, so a
// careless copy is noticed instead of silently weakening the store.
func readKey(dataDir string) ([]byte, error) {
	path := KeyPath(dataDir)
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoKey
	}
	if err != nil {
		return nil, fmt.Errorf("secrets: %w", err)
	}
	if err := checkMode(path, fi.Mode()); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path) //nolint:gosec // G304: key path inside the configured data_dir, mode checked above
	if err != nil {
		return nil, fmt.Errorf("secrets: %w", err)
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != keyLen {
		return nil, fmt.Errorf("secrets: %s is not a %d-byte hex key", path, keyLen)
	}
	return key, nil
}

// checkMode refuses a key file that the group or others may access (POSIX only).
func checkMode(path string, m fs.FileMode) error {
	if runtime.GOOS == "windows" || m.Perm()&0o077 == 0 {
		return nil
	}
	return fmt.Errorf("secrets: %s has mode %04o; only its owner may read it (chmod 600 %s)", path, m.Perm(), path)
}

// createKey writes a new random key. O_EXCL makes a race with another process harmless:
// the loser reads the winner's key.
func createKey(dataDir string) ([]byte, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("secrets: create data dir: %w", err)
	}
	key := make([]byte, keyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	path := KeyPath(dataDir)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: key path inside the configured data_dir
	if errors.Is(err, fs.ErrExist) {
		return readKey(dataDir)
	}
	if err != nil {
		return nil, fmt.Errorf("secrets: create %s: %w", path, err)
	}
	_, werr := f.WriteString(hex.EncodeToString(key) + "\n")
	serr := f.Sync()
	if cerr := f.Close(); werr == nil && serr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = serr
	}
	if werr != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("secrets: write %s: %w", path, werr)
	}
	return key, nil
}

func aad(name string) []byte { return []byte("mimamori/secret/v1\x00" + name) }

// CheckName reports whether name can be stored.
func CheckName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("secrets: invalid name %q", name)
	}
	return nil
}

// Normalize trims the line break a pasted or file-read value often ends with and checks
// the result. It never puts the value into its error.
func Normalize(value string) (string, error) {
	v := strings.TrimRight(value, "\r\n")
	switch {
	case strings.TrimSpace(v) == "":
		return "", errors.New("the value is empty")
	case len(v) > MaxValue:
		return "", fmt.Errorf("the value is longer than %d bytes", MaxValue)
	case strings.ContainsAny(v, "\x00\r\n"):
		return "", errors.New("the value must be a single line")
	}
	return v, nil
}

// Get returns the value of the secret; store.ErrNotFound when it is not set and
// ErrUnreadable when it cannot be decrypted.
func (v *Vault) Get(ctx context.Context, name string) (string, error) {
	s, err := v.st.GetSealedSecret(ctx, name)
	if err != nil {
		return "", err
	}
	return v.open(s)
}

func (v *Vault) open(s store.SealedSecret) (string, error) {
	if s.KeyID != v.keyID || len(s.Nonce) != v.aead.NonceSize() {
		return "", ErrUnreadable
	}
	pt, err := v.aead.Open(nil, s.Nonce, s.Ciphertext, aad(s.Name))
	if err != nil {
		return "", ErrUnreadable
	}
	return string(pt), nil
}

// Set seals and stores the value (see Normalize) and records who changed it.
func (v *Vault) Set(ctx context.Context, name, value, by string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	value, err := Normalize(value)
	if err != nil {
		return err
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	s := store.SealedSecret{Name: name, KeyID: v.keyID, Nonce: nonce,
		Ciphertext: v.aead.Seal(nil, nonce, []byte(value), aad(name)), UpdatedAt: v.now().UTC(), UpdatedBy: by}
	return v.st.WithTx(ctx, func(tx *store.Tx) error { return tx.PutSealedSecret(ctx, s) })
}

// Clear removes the secret and records who did; store.ErrNotFound if it was not set.
func (v *Vault) Clear(ctx context.Context, name, by string) error {
	return v.st.WithTx(ctx, func(tx *store.Tx) error { return tx.DeleteSealedSecret(ctx, name, by, v.now().UTC()) })
}

// Meta describes a stored secret without its value.
type Meta struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
	// Readable is false when the value cannot be decrypted with the current key.
	Readable bool `json:"readable"`
}

// List returns the metadata of every stored secret, by name.
func (v *Vault) List(ctx context.Context) (map[string]Meta, error) {
	rows, err := v.st.ListSealedSecrets(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Meta, len(rows))
	for _, s := range rows {
		_, err := v.open(s)
		out[s.Name] = Meta{Name: s.Name, UpdatedAt: s.UpdatedAt, UpdatedBy: s.UpdatedBy, Readable: err == nil}
	}
	return out, nil
}

// Audit returns the latest changes, newest first.
func (v *Vault) Audit(ctx context.Context, limit int) ([]store.SecretAudit, error) {
	return v.st.ListSecretAudit(ctx, limit)
}

// The settings methods let a Vault stand for the store where a component keeps a secret
// next to plain settings (the AniList token and its record).

// GetSettingJSON reads a plain setting of the vault's database.
func (v *Vault) GetSettingJSON(ctx context.Context, key string, dst any) error {
	return v.st.GetSettingJSON(ctx, key, dst)
}

// SetSettingJSON writes a plain setting of the vault's database.
func (v *Vault) SetSettingJSON(ctx context.Context, key string, val any) error {
	return v.st.SetSettingJSON(ctx, key, val)
}

// DeleteSetting removes a plain setting of the vault's database.
func (v *Vault) DeleteSetting(ctx context.Context, key string) error {
	return v.st.DeleteSetting(ctx, key)
}
