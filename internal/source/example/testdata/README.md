# example fixtures

These are hand-written, not recorded: the example site is made up.

- `search.json`: two releases and one without an info hash (dropped by the parser).
- `empty.json`: a valid feed without items.
- `ddos-challenge.html`: a stand-in for a protection page.

A real adapter records its fixtures from the live site: one request through its own rate
limiter, trimmed, with the date and the query named here (see docs/ADAPTERS.md, "Recording
fixtures"). Tests never touch the network.
