// SPDX-License-Identifier: GPL-3.0-or-later

package settings

import (
	"context"
	"fmt"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// BusyMessage is the refusal of switching the download client while n downloads run in the
// client in words (ClientTitle).
func BusyMessage(n int, client string) string {
	s := "1 download is"
	if n != 1 {
		s = fmt.Sprintf("%d downloads are", n)
	}
	return s + " still running in " + client + ". Wait until they finish or remove them on the Downloads page, then switch."
}

// ClientTitle is the client type in words: "the built-in client", else its adapter's name.
func ClientTitle(reg adapters.Registries, typ string) string {
	if typ == embedded.Type {
		return "the built-in client"
	}
	return reg.ClientName(provider.Instance{Kind: provider.KindClient, Type: typ})
}

// ClientBusyError refuses a switch of the download client: Running downloads are still in it.
type ClientBusyError struct {
	Client  string // the current client in words
	Running int
}

func (e *ClientBusyError) Error() string { return BusyMessage(e.Running, e.Client) }

// checkClientSwitch refuses next's client type when it differs from cur's while downloads run.
func checkClientSwitch(ctx context.Context, tx *store.Tx, cur, next *config.Config) error {
	was, now := adapters.ConfiguredClient(cur).Type, adapters.ConfiguredClient(next).Type
	if was == now {
		return nil
	}
	all, err := tx.ListDownloads(ctx)
	if err != nil {
		return err
	}
	n := 0
	for _, d := range all {
		if d.State == store.DownloadQueued || d.State == store.DownloadDownloading || d.State == store.DownloadStalled {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return &ClientBusyError{Client: ClientTitle(adapters.Builtin(), was), Running: n}
}
