# nyaa fixtures

- `search.xml`: live `?page=rss&q=subsplease+frieren+1080p&c=1_2&f=0`, recorded 2026-10-18.
- `empty.xml`: live feed for a query with no results (`q=zzqxjvkwplmnb`), same day.
- `error.html`: live nyaa 404 page (`/view/0`), the normal HTML error page.
- `ddos-challenge.html`: hand-written stand-in for a DDoS-Guard challenge (a real one could not be provoked).

Recorded once, at most one request per 3 s. Tests never touch the network.
