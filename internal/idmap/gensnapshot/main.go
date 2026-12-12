// SPDX-License-Identifier: GPL-3.0-or-later

// Command gensnapshot rebuilds internal/idmap/offline-ids.tsv, the embedded offline mapping
// database, from a downloaded anime-offline-database.jsonl:
//
//	go run ./internal/idmap/gensnapshot -in anime-offline-database.jsonl -out internal/idmap/offline-ids.tsv
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/Pnakoryn/mimamori/internal/idmap"
)

func main() {
	in := flag.String("in", "", "anime-offline-database.jsonl")
	out := flag.String("out", "internal/idmap/offline-ids.tsv", "the snapshot to write")
	flag.Parse()
	if err := run(*in, *out); err != nil {
		fmt.Fprintln(os.Stderr, "gensnapshot:", err)
		os.Exit(1)
	}
}

func run(in, out string) error {
	f, err := os.Open(in) //nolint:gosec // G304: generator input path from its command line
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	db, err := idmap.ParseManami(f)
	if err != nil {
		return err
	}
	w, err := os.Create(out) //nolint:gosec // G304: generator output path from its command line
	if err != nil {
		return err
	}
	if err := db.WriteTSV(w); err != nil {
		_ = w.Close()
		return err
	}
	fmt.Printf("%d entries, updated %s\n", db.Len(), db.Updated)
	return w.Close()
}
