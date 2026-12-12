// SPDX-License-Identifier: GPL-3.0-or-later

// Package setup decides whether an instance is set up (docs/adr/0004-ui-tiers.md §5): admin
// access, a list with its required credentials, a download client with its address and
// credentials, and a readable library folder. Everything is checked locally, without a
// network call; the wizard's and the doctor's live tests do that. The first time all of it
// holds the fact is latched in the settings table, so a later breakage is a health problem
// and never sends the user back to the wizard or stops downloads.
package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Setting is the settings key that holds the time the instance first was ready.
const Setting = "setup.completed_at"

// The pieces that can be missing (Status.Missing).
const (
	Admin   = "admin"
	List    = "list"
	Client  = "client"
	Library = "library"
)

// Status is what /api/status reports as "setup".
type Status struct {
	Complete bool     `json:"complete"`
	Missing  []string `json:"missing"`
}

// Checker evaluates readiness.
type Checker struct {
	// Config is the configuration file's; the stored overrides are laid over it.
	Config  *config.Config
	Store   *store.Store
	Secrets *secrets.Vault
	// Registries are the compiled-in adapters; nil uses adapters.Builtin().
	Registries *adapters.Registries
	// Now is the clock of the latch; nil uses time.Now.
	Now func() time.Time
}

func (c *Checker) reg() adapters.Registries {
	if c.Registries != nil {
		return *c.Registries
	}
	return adapters.Builtin()
}

// Live reports the readiness right now, ignoring the latch.
func (c *Checker) Live(ctx context.Context) (Status, error) {
	eff, _ := settings.Effective(context.WithoutCancel(ctx), c.Store, c.Config) // a broken stored value is skipped
	st := Status{Missing: []string{}}
	ok, err := c.adminReady(ctx, eff)
	if err != nil {
		return st, err
	}
	if !ok {
		st.Missing = append(st.Missing, Admin)
	}
	if ok, err = c.listReady(ctx, eff); err != nil {
		return st, err
	} else if !ok {
		st.Missing = append(st.Missing, List)
	}
	if ok, err = c.clientReady(ctx, eff); err != nil {
		return st, err
	} else if !ok {
		st.Missing = append(st.Missing, Client)
	}
	if !LibraryReadable(eff.LibraryRoot) {
		st.Missing = append(st.Missing, Library)
	}
	st.Complete = len(st.Missing) == 0
	return st, nil
}

// Status is the latched readiness: once the instance has been ready it is complete for good.
// It latches the first time Live finds nothing missing.
func (c *Checker) Status(ctx context.Context) (Status, error) {
	done, err := c.Latched(ctx)
	if err != nil {
		return Status{Missing: []string{}}, err
	}
	if done {
		return Status{Complete: true, Missing: []string{}}, nil
	}
	st, err := c.Live(ctx)
	if err != nil || !st.Complete {
		return st, err
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	return st, c.Store.SetSettingJSON(ctx, Setting, now().UTC())
}

// Latched reports whether the instance has been ready before.
func (c *Checker) Latched(ctx context.Context) (bool, error) {
	var at time.Time
	err := c.Store.GetSettingJSON(ctx, Setting, &at)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Ready is Status reduced to a bool, for the scheduler: an error counts as not ready.
func (c *Checker) Ready(ctx context.Context) bool {
	st, err := c.Status(ctx)
	return err == nil && st.Complete
}

// LibraryReadable reports whether path is an absolute, readable directory.
func LibraryReadable(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	_, err = os.ReadDir(path)
	return err == nil
}

// CheckFolder reports why path is not an existing folder this service can read and write:
// it lists the folder, then creates and removes a temporary file in it. The setup wizard's
// library step and the folders card of Settings use it before storing a folder; the rules
// between the folders (absolute paths, download folder outside the library) are
// internal/config's, applied when the setting is stored.
func CheckFolder(path string) error {
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%q does not exist. Check the path and that the folder is mounted", path)
	case err != nil:
		return fmt.Errorf("%q cannot be read: %w", path, err)
	case !fi.IsDir():
		return fmt.Errorf("%q is not a folder", path)
	}
	if _, err := os.ReadDir(path); err != nil {
		return fmt.Errorf("%q cannot be read: %w", path, err)
	}
	f, err := os.CreateTemp(path, ".mimamori-write-test-*")
	if err != nil {
		return fmt.Errorf("%q is not writable by this service: %w", path, err)
	}
	name := f.Name()
	cerr := f.Close()
	if err := errors.Join(cerr, os.Remove(name)); err != nil {
		return fmt.Errorf("%q: the write test failed: %w", path, err)
	}
	return nil
}

func (c *Checker) adminReady(ctx context.Context, eff *config.Config) (bool, error) {
	if m := eff.Auth.Mode; m != "" && m != config.AuthPassword {
		return true, nil // none was chosen in the file on purpose
	}
	_, err := c.Store.AdminPasswordHash(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (c *Checker) listReady(ctx context.Context, eff *config.Config) (bool, error) {
	for _, inst := range adapters.Instances(eff) {
		if inst.Kind != provider.KindList {
			continue
		}
		if ok, err := c.credentialsSet(ctx, eff, inst); err != nil {
			return false, err
		} else if ok {
			return true, nil
		}
	}
	return false, nil
}

func (c *Checker) clientReady(ctx context.Context, eff *config.Config) (bool, error) {
	inst := adapters.ConfiguredClient(eff)
	if u, has := inst.Settings["url"]; has {
		if s, _ := u.(string); strings.TrimSpace(s) == "" {
			return false, nil // the client has no address yet
		}
	}
	return c.credentialsSet(ctx, eff, inst)
}

// credentialsSet reports whether every required credential of the instance has a value, from
// any origin (file, environment, secret store). An instance of an unknown adapter is not ready.
func (c *Checker) credentialsSet(ctx context.Context, eff *config.Config, inst provider.Instance) (bool, error) {
	d, ok := c.reg().Describe(inst)
	if !ok {
		return false, nil
	}
	for _, cred := range d.Credentials {
		if !cred.Required {
			continue
		}
		v, err := secrets.Value(ctx, c.Secrets, eff, provider.SecretName(inst, cred.Key))
		if err != nil {
			return false, nil //nolint:nilerr // an unreadable secret is not a usable one
		}
		if v == "" {
			return false, nil
		}
	}
	return true, nil
}
