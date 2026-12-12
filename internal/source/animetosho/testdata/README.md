# AnimeTosho fixtures

- `search.json`: 8 items of the live `https://animetosho.org/feed/json?q=sousou+no+frieren&only_tor=1`
  (75 returned), recorded 2026-10-20 and trimmed. It holds `status` "skipped" and "complete"
  items, one non-nyaa item (nekobt, `nyaa_id` null) and nyaa-backed ones.
- `edge.json`: hand-written edge cases: a magnet-only item without nyaa id, an item without
  info hash, an upper-case hash.
- `empty.json`: the answer to a query with no results (`[]`).
- `error.json`: hand-written error object.
- `ddos-challenge.html`: hand-written stand-in for a DDoS-Guard challenge page.
- `feed-disabled.html`: the live answer (403) of every `/feed/*` path since 2026-10-31, recorded 2026-11-02.

Re-record at most one request per 5 s. Tests never touch the network.
