// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/notify"
	"github.com/Pnakoryn/mimamori/internal/secrets"
)

// checkSecrets opens the secret store (never creating its key) and lays the credentials set
// in the web UI over the configuration (applyStored already laid the stored settings), so that
// the checks after it test what the service uses. In a run restricted by Only, a healthy store adds no line.
func (r *runner) checkSecrets(ctx context.Context, quiet bool) {
	if r.st == nil {
		return
	}
	res := Result{Name: "secret store"}
	r.vault = r.o.Secrets
	if r.vault == nil {
		v, err := secrets.Load(r.st, r.cfg.DataDir)
		switch {
		case errors.Is(err, secrets.ErrNoKey):
			rows, lerr := r.st.ListSealedSecrets(ctx)
			switch {
			case lerr != nil:
				res = fail("check the database", "%v", lerr)
			case len(rows) > 0:
				res = fail("restore "+secrets.KeyFile+" from the backup of data_dir, or enter the credentials again in their forms",
					"%d credentials are stored but %s is missing", len(rows), secrets.KeyPath(r.cfg.DataDir))
			default:
				res = pass("no credentials stored in the web UI (%s is created on the first start of serve)", secrets.KeyFile)
			}
		case err != nil:
			res = fail("fix the key file named in the message", "%v", err)
		default:
			r.vault = v
		}
	}
	if r.vault != nil {
		res = r.secretsStatus(ctx)
		filled, err := secrets.Fill(ctx, r.vault, r.cfg)
		if err != nil && res.Status == Pass {
			res = fail("enter the credentials again in their forms", "%v", err)
		}
		r.cfg = filled
	}
	res.Name = "secret store"
	if quiet && res.Status == Pass {
		return
	}
	r.rep.add(res)
}

func (r *runner) secretsStatus(ctx context.Context) Result {
	meta, err := r.vault.List(ctx)
	if err != nil {
		return fail("check the database", "%v", err)
	}
	var names, unreadable []string
	for name, m := range meta {
		names = append(names, name)
		if !m.Readable {
			unreadable = append(unreadable, name)
		}
	}
	sort.Strings(names)
	sort.Strings(unreadable)
	if len(unreadable) > 0 {
		return fail("restore the "+secrets.KeyFile+" these were saved with, or enter them again in their forms",
			"cannot decrypt %s with %s (key replaced or lost?)", strings.Join(unreadable, ", "), secrets.KeyFile)
	}
	if len(names) == 0 {
		return pass("no credentials stored in the web UI")
	}
	return pass("%d stored in the web UI, all readable: %s", len(names), strings.Join(names, ", "))
}

// checkNotify sends a test notification to every configured channel and waits for the
// answers. It runs only when asked for (Options.Only), since it sends something.
func (r *runner) checkNotify(ctx context.Context) {
	ns, _ := notify.Notifiers(r.cfg.Notify, r.httpClient())
	if len(ns) == 0 {
		r.step(ctx, "notifications", func(context.Context) Result {
			return paged(fail("Enter the URL of a channel in the notifications form.", "no notification channel is configured"),
				pageConnections, "")
		})
		return
	}
	for _, n := range ns {
		r.step(ctx, "notify "+n.Name(), func(ctx context.Context) Result {
			err := n.Notify(ctx, notify.Event{Kind: notify.Test, Title: "mimamori test",
				Message: "Notifications from mimamori reach this channel."})
			if err != nil {
				// The channels never put their URL or token into an error.
				return fail("check the "+n.Name()+" URL and token", "%v", err)
			}
			return pass("test notification delivered")
		})
	}
}
