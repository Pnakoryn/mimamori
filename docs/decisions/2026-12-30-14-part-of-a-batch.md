# Download a part of a batch

Issue #14. A batch always downloaded whole, so a library with some of its episodes got singles, or
all of the batch again.

**Decision.** With a client that can select files (qBittorrent) a batch may be picked for the wanted
episodes only. The torrent is added stopped under a tag of its own, and started only after the
selection was read back and the download row written. A failed selection never falls back to the
whole batch.

**Measured on qBittorrent 4.6.7 and 5.3.2.**

- After another file of a finished torrent is selected, the torrent is still reported complete for
  up to about 1.5 s. `SelectFiles` waits for that, else the new episode would count as downloaded.
- Deleting a torrent with its files also deletes the files that were left out, and those that were
  on disk before. So a torrent that never started is removed with files kept (the issue asked for
  "with its data"; there is none), and a stalled or removed extension deletes only its unfinished files.
- With the option to keep unselected files in `.unwanted` on (5.x), leaving out a file that is on disk
  moves it there, out of the library. So files on disk stay selected when a torrent is added anew.
- Pieces that cross into a left-out file go to a hidden `.<hash>.parts` file, which the scan ignores.

`downloads.partial` is a column of its own because `episodes` already means "planned for" on rows
whose torrent brings the whole range.
