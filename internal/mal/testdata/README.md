# Fixtures

**Hand-written from the official API reference, not recorded**: there were no MyAnimeList
credentials when the adapter was written. The shapes are those of
<https://myanimelist.net/apiconfig/references/api/v2>, read on 2026-10-25:

- `users_me.json`: `GET /v2/users/@me` (`id`, `name`; the account is made up).
- `animelist_page1.json`, `animelist_page2.json`: `GET /v2/users/@me/animelist?fields=list_status&limit=1000&offset=N&nsfw=true`
  in two pages (`paging.next` on the first, none on the last). `list_status` is the field
  name of the *list* call (`my_list_status` belongs to the anime-detail call). The
  reference's example shows `num_watched_episodes` once, but its schema and its other
  examples say `num_episodes_watched`, which is what the adapter reads. The pages cover
  every status and a rewatch (`is_rewatching`); some nodes lack `main_picture`, which the
  adapter does not read.
- `token.json`: the answer of `POST /v1/oauth2/token` (form-encoded request, `grant_type=refresh_token`).

To replace them with recordings, run one `curl` per file with `Authorization: Bearer ...`,
replace the account name and trim the list to a handful of entries.
