# SubsPlease fixtures

- `latest.xml`: the first 6 of 50 items of the live `https://subsplease.org/rss/?t&r=1080`
  (the .torrent variant of the 1080p feed), recorded 2026-10-24 with one request and trimmed.
  An item has `title`, `link` (`https://nyaa.si/view/<id>/torrent`; the `?r=1080` variant has a
  magnet link with `xl=` instead), `guid` (the info hash, base32), `pubDate`, `category` and
  `subsplease:size` ("1.35 GiB", "700 MiB"). No seeders, no uploader, no page URL.
- `edge.xml`: hand-written edge cases: a magnet link, a hex guid, no guid, a bad guid, no size
  and a bad date.
- `empty.xml`: a feed without items.
- `ddos-challenge.html`: stand-in for a DDoS-Guard challenge page.

Re-record at most one request per 5 s. Tests never touch the network.

- `schedule.json`: `https://subsplease.org/api/?f=schedule&tz=UTC` (the weekly schedule, times in
  UTC), recorded 2026-11-21 and trimmed to 8 entries. `{"tz","schedule":{"<Weekday>":[{"title",
  "page","image_url","time"}]}}`.
