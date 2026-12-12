// SPDX-License-Identifier: GPL-3.0-or-later

package kitsu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// listProvider is the Kitsu list of one account: animelist.Provider over a client.
type listProvider struct {
	name string
	c    *client
	deps provider.Deps
}

var (
	_ animelist.Provider = (*listProvider)(nil)
	_ provider.Checker   = (*listProvider)(nil)
)

func (p *listProvider) Name() string                  { return p.name }
func (p *listProvider) Namespace() provider.Namespace { return provider.NSKitsu }

// Capabilities: entries carry no media (the core looks them up through the mappings
// and a metadata provider). WriteProgress and WriteList are implemented by write.go.
func (p *listProvider) Capabilities() animelist.Capabilities {
	return animelist.Capabilities{WriteProgress: true, WriteList: true}
}

// Viewer returns the account the token belongs to, with the token's expiry when it is known.
func (p *listProvider) Viewer(ctx context.Context) (animelist.Account, error) {
	a, err := p.viewer(ctx)
	if err != nil {
		return animelist.Account{}, err
	}
	if raw, err := p.deps.SecretValue(ctx, CredentialToken); err == nil {
		if t, err := oauth.Parse(raw); err == nil {
			a.Expires = t.Expiry
		}
	}
	return a, nil
}

func (p *listProvider) viewer(ctx context.Context) (animelist.Account, error) {
	var doc document
	q := url.Values{"filter[self]": {"true"}, "fields[users]": {"name,slug"}}
	if err := p.c.get(ctx, "/users", q, &doc); err != nil {
		return animelist.Account{}, err
	}
	// With a missing or invalid token Kitsu answers 200 with an empty list, not 401.
	if len(doc.Data) == 0 {
		return animelist.Account{}, fmt.Errorf("%w (no account for the token)", ErrUnauthorized)
	}
	u := doc.Data[0]
	var attrs struct {
		Name string `json:"name"`
		Slug string `json:"slug"`
	}
	_ = json.Unmarshal(u.Attributes, &attrs)
	if attrs.Name == "" {
		attrs.Name = attrs.Slug
	}
	if attrs.Name == "" {
		attrs.Name = "user " + u.ID
	}
	return animelist.Account{ID: u.ID, Name: attrs.Name}, nil
}

// Check implements provider.Checker: the token is accepted.
func (p *listProvider) Check(ctx context.Context) error {
	_, err := p.viewer(ctx)
	return err
}

// kitsuStatus maps the status vocabulary of the catalog onto Kitsu's.
var kitsuStatus = map[animelist.Status]string{
	animelist.StatusCurrent:   "current",
	animelist.StatusRepeating: "current", // a rewatch is a current entry with reconsuming set
	animelist.StatusPlanning:  "planned",
	animelist.StatusCompleted: "completed",
	animelist.StatusPaused:    "on_hold",
	animelist.StatusDropped:   "dropped",
}

// statusOf maps an entry's Kitsu status; false for one this version does not know.
func statusOf(kitsu string, reconsuming bool) (animelist.Status, bool) {
	switch kitsu {
	case "current":
		if reconsuming {
			return animelist.StatusRepeating, true
		}
		return animelist.StatusCurrent, true
	case "planned":
		return animelist.StatusPlanning, true
	case "completed":
		return animelist.StatusCompleted, true
	case "on_hold":
		return animelist.StatusPaused, true
	case "dropped":
		return animelist.StatusDropped, true
	}
	return "", false
}

// mappingNamespaces are the mapping sites that identify the same anime in a namespace of
// the core. Kitsu's TheTVDB mappings name series and seasons, not anime, so they are left out.
var mappingNamespaces = map[string]provider.Namespace{
	"myanimelist/anime": provider.NSMAL,
	"anilist/anime":     provider.NSAniList,
	"anidb":             provider.NSAniDB,
}

// List fetches the whole library of the token's user (anime only) page by page, one
// request each after the Viewer request, with the anime and their mappings included. With
// no statuses it fetches every status. Any failure is an error, never a shorter list.
func (p *listProvider) List(ctx context.Context, statuses []animelist.Status) ([]animelist.Entry, error) {
	acc, err := p.viewer(ctx)
	if err != nil {
		return nil, err
	}
	var want []string
	for _, s := range statuses {
		ks, ok := kitsuStatus[s]
		if !ok {
			return nil, fmt.Errorf("kitsu: unknown status %q", s)
		}
		if !slices.Contains(want, ks) {
			want = append(want, ks)
		}
	}
	var out []animelist.Entry
	seen := map[string]bool{}
	for offset := 0; ; {
		var doc document
		if err := p.c.get(ctx, "/library-entries", p.query(acc.ID, want, offset), &doc); err != nil {
			return nil, err
		}
		included := map[identifier]resource{}
		for _, r := range doc.Included {
			included[identifier{ID: r.ID, Type: r.Type}] = r
		}
		for _, r := range doc.Data {
			e, ok, err := entryOf(r, included)
			if err != nil {
				return nil, err
			}
			if !ok || seen[e.ID.ID] || (len(statuses) > 0 && !slices.Contains(statuses, e.Status)) {
				continue
			}
			seen[e.ID.ID] = true
			out = append(out, e)
		}
		if doc.Links.Next == "" || len(doc.Data) == 0 {
			return out, nil
		}
		// The next page is requested from the configured endpoint by offset rather than
		// through the link, which would send the token to whatever host the link names.
		offset += len(doc.Data)
	}
}

func (p *listProvider) query(userID string, statuses []string, offset int) url.Values {
	q := url.Values{
		"filter[user_id]": {userID},
		"filter[kind]":    {"anime"},
		"include":         {"anime,anime.mappings"},
		// Sparse fieldsets: everything else on a library entry is the user's notes, ratings
		// and dates, which the adapter has no use for. `anime` stays in the anime's fields
		// so its mappings relationship is returned.
		"fields[libraryEntries]": {"status,progress,reconsuming,updatedAt,anime"},
		"fields[anime]":          {"mappings"},
		"fields[mappings]":       {"externalSite,externalId"},
		"sort":                   {"id"},
		"page[limit]":            {strconv.Itoa(p.c.pageSize)},
		"page[offset]":           {strconv.Itoa(offset)},
	}
	if len(statuses) > 0 {
		q.Set("filter[status]", strings.Join(statuses, ","))
	}
	return q
}

// entryOf converts a library entry; ok is false for one without an anime (not listed).
func entryOf(r resource, included map[identifier]resource) (animelist.Entry, bool, error) {
	var a struct {
		Status      string `json:"status"`
		Progress    int    `json:"progress"`
		Reconsuming bool   `json:"reconsuming"`
		UpdatedAt   string `json:"updatedAt"`
	}
	if err := json.Unmarshal(r.Attributes, &a); err != nil {
		return animelist.Entry{}, false, errors.New("kitsu: a library entry has unreadable attributes")
	}
	anime, ok := r.Relationships["anime"].one()
	if !ok {
		return animelist.Entry{}, false, nil
	}
	if _, err := strconv.ParseUint(anime.ID, 10, 63); err != nil {
		return animelist.Entry{}, false, fmt.Errorf("kitsu: library entry %s: anime ID %q is not a number", r.ID, anime.ID)
	}
	status, ok := statusOf(a.Status, a.Reconsuming)
	if !ok {
		return animelist.Entry{}, false, fmt.Errorf("kitsu: library entry %s has unknown status %q", r.ID, a.Status)
	}
	e := animelist.Entry{
		ID:       provider.ExternalID{Namespace: provider.NSKitsu, ID: anime.ID},
		Status:   status,
		Progress: max(a.Progress, 0),
	}
	if t, err := time.Parse(time.RFC3339, a.UpdatedAt); err == nil {
		e.UpdatedAt = t
	}
	e.IDs = provider.IDs{e.ID}
	if rec, ok := included[identifier{ID: anime.ID, Type: "anime"}]; ok {
		for _, m := range rec.Relationships["mappings"].many() {
			if ns, id, ok := mappingOf(included[identifier{ID: m.ID, Type: "mappings"}]); ok {
				if _, have := e.IDs.Get(ns); !have {
					e.IDs = e.IDs.With(ns, id)
				}
			}
		}
	}
	return e, true, nil
}

// mappingOf reads a mapping resource: the namespace and ID of a site the core knows.
func mappingOf(r resource) (provider.Namespace, string, bool) {
	var a struct {
		Site string `json:"externalSite"`
		ID   string `json:"externalId"`
	}
	if json.Unmarshal(r.Attributes, &a) != nil {
		return "", "", false
	}
	ns, ok := mappingNamespaces[a.Site]
	id := strings.TrimSpace(a.ID)
	if n, err := strconv.ParseUint(id, 10, 63); !ok || err != nil || n == 0 {
		return "", "", false
	}
	return ns, id, true
}
