# Torznab fixtures

Written after the Torznab specification (the `caps` document and the `torznab:attr`
attributes of the search feed) and the shapes that Prowlarr (`/<id>/api`) and Jackett
(`/api/v2.0/indexers/<id>/results/torznab/api`) answer with, as their documentation and the
projects' sources show them. They were **not** recorded from a live server: no Prowlarr or
Jackett was available to the author. Hosts (`prowlarr.example`, `jackett.example`), titles,
info hashes and ids are made up, and `test-api-key-1234` stands for the API key a real answer
repeats inside every download link. Re-record with one request per file once a server is at hand
(`curl "http://prowlarr:9696/1/api?t=caps&apikey=KEY"`, then `t=search&q=frieren&cat=5070`), replace
the key in the answers with `test-api-key-1234`, and say so here.

- `caps.xml`: Prowlarr-style capabilities: text search, tvsearch with season and episode, the
  standard categories with 5070 TV/Anime.
- `caps-no-text.xml`: a feed-only indexer with a custom `Anime` category and no search.
- `search.xml`: a Prowlarr-style search: a public item with `magneturl` and an upper-case
  infohash, a private-tracker item with only the proxied download link, a batch with no peers
  attribute.
- `search-jackett.xml`: a Jackett-style item whose proxy link carries `jackett_apikey`.
- `empty.xml`: a feed without items.
- `error-auth.xml`: the `<error code="100">` answer of a wrong key (Jackett answers it with
  HTTP 200, Prowlarr with 401); the description repeats the key, as a hostile or buggy
  server might.
- Hand-written edge cases: `edge.xml` (base32 hash, `newznab:attr`, no hash, no title,
  duplicate hash, bad date), `ddos-challenge.html` (stand-in for a protection page).

Tests never touch the network.
