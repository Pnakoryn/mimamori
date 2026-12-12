// SPDX-License-Identifier: GPL-3.0-or-later

// Command gen writes the minified copy of every stylesheet and script of <src> into <dst> and
// deletes the files of <dst> that no longer have a source. Run by `go generate ./internal/web`:
//
//	go run ./assetmin/gen ui/static ui/min
package main

import (
	"bytes"
	"fmt"
	"os"

	"github.com/Pnakoryn/mimamori/internal/web/assetmin"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: gen <src-dir> <dst-dir>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "assetmin:", err)
		os.Exit(1)
	}
}

func run(srcDir, dstDir string) error {
	src, err := os.OpenRoot(srcDir)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(dstDir)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !assetmin.Minified(e.Name()) {
			continue
		}
		b, err := src.ReadFile(e.Name())
		if err != nil {
			return err
		}
		out, err := assetmin.Minify(e.Name(), b)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name(), err)
		}
		keep[e.Name()] = true
		if old, err := dst.ReadFile(e.Name()); err == nil && bytes.Equal(old, out) {
			continue // unchanged: keep the file's time
		}
		if err := dst.WriteFile(e.Name(), out, 0o644); err != nil {
			return err
		}
	}
	old, err := os.ReadDir(dstDir)
	if err != nil {
		return err
	}
	for _, e := range old {
		if !e.IsDir() && assetmin.Minified(e.Name()) && !keep[e.Name()] {
			if err := dst.Remove(e.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}
