// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/diskspace"
)

// Free space on download_dir: below warnFreeBytes is a warning, below failFreeBytes a failure.
const (
	warnFreeBytes = 20 << 30
	failFreeBytes = 1 << 30
)

// freeBytes reports the space available to unprivileged users on the file system of dir.
// It is replaced in tests; the real one is shared with the free-space guard (internal/diskspace).
var freeBytes = diskspace.Free

func (r *runner) checkDownloadDir(ctx context.Context) {
	dir := r.cfg.DownloadDir
	if dir == "" {
		return
	}
	r.step(ctx, "download dir", func(context.Context) Result {
		pm := client.NewPathMap(adapters.ClientPathMap(r.cfg))
		remote := pm.ToRemote(dir)
		st, err := os.Stat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist) && !pm.Maps(dir):
			return warn("fine when qBittorrent runs on another host and keeps its incomplete files there: make sure qBittorrent can write "+remote+
				". To check it here too, or for clients that cannot move files themselves, mount the folder or add a row for it to the folder mapping of the qBittorrent form",
				"%s does not exist on this machine, so space and permissions are not checked (passed to qBittorrent as %s)", dir, remote)
		case err != nil:
			return fail("create the folder and make it writable for the service user (a second CT disk or volume, see docs/DEPLOY.md)", "%s: %v", dir, err)
		case !st.IsDir():
			return paged(fail("set Download folder to a folder under Settings, Library", "%s is not a directory", dir),
				pageFolders, "point download_dir at a folder: `mimamori settings set download_dir <path>`")
		}
		if err := writable(dir); err != nil {
			return fail("make the folder writable for the user running mimamori (and for qBittorrent if it shares it)", "%s is not writable: %v", dir, err)
		}
		free, err := freeBytes(dir)
		if err != nil {
			return warn("", "%s is writable; free space could not be determined: %v", dir, err)
		}
		switch {
		case free < failFreeBytes:
			return fail("free up space or give download_dir a larger disk", "%s has only %s free", dir, diskspace.Human(free))
		case free < warnFreeBytes:
			return warn("a season batch can be 20 GB or more; give download_dir a larger disk", "%s is writable, but only %s is free", dir, diskspace.Human(free))
		}
		return pass("%s is writable, %s free (qBittorrent sees it as %s)", dir, diskspace.Human(free), remote)
	})
}
