package web

import (
	"reflect"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestEpisodeFilesMatchesInventory(t *testing.T) {
	t.Parallel()
	id := int64(1)
	f := func(path string, from, to float64) store.LocalFile {
		return store.LocalFile{Path: path, Status: store.FilePresent, SeriesID: &id, EpFrom: &from, EpTo: &to}
	}
	got := episodeFiles([]store.LocalFile{
		f("S/05.mkv", 5, 5),
		f("S/05.5.mkv", 5.5, 5.5),
		f("S/huge.mkv", 1, 1e9),
	})
	want := map[int][]string{5: {"S/05.mkv"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("episodeFiles = %v, want %v", got, want)
	}
}
