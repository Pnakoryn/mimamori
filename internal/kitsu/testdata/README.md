# Kitsu fixtures

- `library.json`: the shape of `GET /api/edge/library-entries?filter[user_id]=…&filter[kind]=anime&include=anime,anime.mappings`
  with the sparse fieldsets the adapter sends, recorded once from the public API on 2026-10-25
  (a public profile, six entries). The anime and their mappings are Kitsu's public catalogue
  data; the library entry IDs, statuses, progress and dates are made up (statuses varied so
  every one occurs, the last entry is a rewatch).
- `users_self.json`: the shape of `GET /api/edge/users?filter[self]=true` (needs a token, so
  it was written from the documented response, not recorded), with made-up values.

Two behaviours of the live API that the adapter relies on and the fake service mimics:
`page[limit]` above 500 is refused with HTTP 400, and `users?filter[self]=true` with a
missing or invalid token answers 200 with an empty `data` list (not 401).
