// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// toMedia maps AniList's Media onto the shared vocabulary. AniList's own words (formats,
// airing statuses, relation types) are the shared vocabulary, so they pass through as they
// are; what changes is the shape: IDs become namespaced, titles a list of kinds, the
// season year falls back to the start year (movies and one-off OVAs often have no season),
// and a missing episode count is 0.
func toMedia(m Media) metadata.Media {
	id := strconv.FormatInt(m.ID, 10)
	out := metadata.Media{
		ID:       provider.ExternalID{Namespace: provider.NSAniList, ID: id},
		IDs:      provider.IDs{{Namespace: provider.NSAniList, ID: id}},
		Format:   metadata.Format(m.Format),
		Status:   metadata.AiringStatus(m.Status),
		Episodes: deref(m.Episodes),
		Year:     deref(m.SeasonYear),
		Cover:    m.CoverImage.Large,
	}
	if m.IDMal != nil && *m.IDMal > 0 {
		out.IDs = out.IDs.With(provider.NSMAL, strconv.FormatInt(*m.IDMal, 10))
	}
	if out.Year == 0 {
		out.Year = deref(m.StartDate.Year)
	}
	for _, t := range []struct {
		text string
		kind metadata.TitleKind
	}{
		{m.Title.Romaji, metadata.TitleRomaji},
		{m.Title.English, metadata.TitleEnglish},
		{m.Title.Native, metadata.TitleNative},
	} {
		out.Titles = appendTitle(out.Titles, t.text, t.kind)
	}
	for _, s := range m.Synonyms {
		out.Titles = appendTitle(out.Titles, s, metadata.TitleSynonym)
	}
	if n := m.NextAiringEpisode; n != nil {
		out.NextAiring = &metadata.Airing{Episode: n.Episode, At: time.Unix(n.AiringAt, 0).UTC()}
	}
	for _, e := range m.Relations.Edges {
		if e.Node.ID == 0 {
			continue
		}
		out.Relations = append(out.Relations, metadata.Relation{
			Type:   metadata.RelationType(e.RelationType),
			Target: provider.ExternalID{Namespace: provider.NSAniList, ID: strconv.FormatInt(e.Node.ID, 10)},
		})
	}
	return out
}

// appendTitle adds a title unless it is empty.
func appendTitle(ts []metadata.Title, text string, kind metadata.TitleKind) []metadata.Title {
	if text = strings.TrimSpace(text); text == "" {
		return ts
	}
	return append(ts, metadata.Title{Text: text, Kind: kind})
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
