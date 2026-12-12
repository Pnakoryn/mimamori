# Fixture AniList catalog

`anilist.json` is a fixed snapshot of 1,000 AniList anime entries, taken from the AniList
GraphQL API on 2026-10-18. The identification tests (`internal/recognition`) run the golden
release corpus in [`../releases`](../releases) against it. Nothing here is fetched at test
time.

## What is in it

- **642 corpus entries** (`"corpus": true`): every entry a corpus case is labelled with, plus
  everything connected to those by SEQUEL/PREQUEL relations (whole franchises, so sequels,
  split cours, films and OVAs between seasons are all present).
- **171 neighbours**: the other top-3 AniList search results for each corpus title and their
  SEQUEL/PREQUEL chains. They are realistic distractors: mini-anime, recap films, remakes,
  spin-offs that share a title prefix.
- **187 popular entries** from AniList's popularity ranking, to reach the 1,000 entries the
  benchmark needs.

## Format

A JSON array, one entry per line, in the shape of AniList's `Media` type with the fields the
sync (`internal/anilist`) stores:

```json
{"id":154587,"title":{"romaji":"Sousou no Frieren","english":"Frieren: Beyond Journey’s End","native":"葬送のフリーレン"},
 "synonyms":["Frieren at the Funeral","..."],"format":"TV","status":"FINISHED","episodes":28,
 "nextAiringEpisode":null,"seasonYear":2023,"startDate":{"year":2023},
 "relations":{"edges":[{"relationType":"SEQUEL","node":{"id":182255}}]},"corpus":true}
```

Only SEQUEL, PREQUEL and PARENT relation edges are kept; the engine uses no others.

## Regenerating

Do not regenerate casually: the corpus labels and the accuracy numbers in DESIGN §2.3 refer
to this snapshot. If it has to be refreshed, fetch the same IDs with

```graphql
query($ids:[Int],$p:Int){Page(page:$p,perPage:50){media(id_in:$ids,type:ANIME){
  id title{romaji english native} synonyms format status episodes
  nextAiringEpisode{episode} seasonYear startDate{year}
  relations{edges{relationType node{id type}}}}}}
```

(30 requests per minute at most), keep the `corpus` flags, and re-check every case the
identification test then reports.

## offline-subset.jsonl

The entries of `anilist.json` in manami-project's
[anime-offline-database](https://github.com/manami-project/anime-offline-database) (release
2026-27, 986 of the 1,000), reduced to the fields the `offline` metadata adapter reads
(sources of the four ID sites, title, type, episodes, status, season, synonyms). It is a derived
database: **Contains information from anime-offline-database by manami-project, made available
under the Open Database License v1.0 (ODbL) with its contents under the Database Contents
License v1.0 (DbCL)**, and is available under the ODbL as well. `TestCorpusWithOfflineTitles`
runs the golden corpus against the catalog with these names merged in.
