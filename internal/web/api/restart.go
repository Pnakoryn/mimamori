// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// PostRestart implements POST /api/restart (docs/adr/0006-simple-to-run.md §5). When the listen
// address in the config file is on another port than the one in force, the new address must be
// bindable. A new address on the port in force (another host, or the same address spelled
// differently) is not probed: this process holds that port until it restarts, so the probe
// would always fail. It answers 202 and then calls Deps.Restart.
func (a *API) PostRestart(w http.ResponseWriter, r *http.Request) error {
	if err := a.RestartCheck(r.Context()); err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusAccepted, map[string]string{"status": "restarting"})
	a.Restart()
	return nil
}

// RestartCheck is what PostRestart checks before it restarts: that a restart is possible and
// the listen address after it can be bound. The setup wizard's "Finish setup" checks the same.
func (a *API) RestartCheck(ctx context.Context) error {
	if a.Restart == nil {
		return &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "restart is not available"}
	}
	if a.StoredListen == nil {
		return nil
	}
	stored, err := a.StoredListen()
	if err != nil {
		return badRequest("read the config file: %v", err)
	}
	port, err := listenPort(ctx, stored)
	if err != nil {
		return badRequest("listen %q: %v", stored, err)
	}
	if cur, err := listenPort(ctx, a.Base.Listen); err != nil || port != cur {
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "tcp", stored)
		if err != nil {
			return badRequest("listen %q cannot be bound: %v", stored, err)
		}
		_ = ln.Close()
	}
	return nil
}

// listenPort is the TCP port of a listen address ("host:port", ":port", a service name).
func listenPort(ctx context.Context, addr string) (int, error) {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, err
	}
	return net.DefaultResolver.LookupPort(ctx, "tcp", p)
}
