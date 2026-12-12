// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/source"
)

// linkSource is a source whose stored links need resolving.
type linkSource struct {
	name string
	dl   source.Download
	err  error
	got  string
}

func (s *linkSource) Name() string { return s.name }
func (s *linkSource) Search(context.Context, source.Query) ([]source.Release, error) {
	return nil, nil
}
func (s *linkSource) ResolveLink(_ context.Context, link string) (source.Download, bool, error) {
	s.got = link
	return s.dl, strings.HasPrefix(link, "http"), s.err
}

func TestResolveLink(t *testing.T) {
	ctx := context.Background()
	src := &linkSource{name: "links_test_src", dl: source.Download{Torrent: []byte("d4:infodee")}}
	source.RegisterLinkResolver(src)

	req := client.AddRequest{URL: "http://prowlarr/1/download?link=a"}
	if err := resolveLink(ctx, addTarget{Source: src.name, Link: req.URL}, &req); err != nil {
		t.Fatal(err)
	}
	if string(req.TorrentFile) != "d4:infodee" || req.URL != "" || src.got != "http://prowlarr/1/download?link=a" {
		t.Errorf("request %+v, resolver got %q", req, src.got)
	}

	// A magnet answer replaces the link.
	src.dl = source.Download{Magnet: "magnet:?xt=urn:btih:" + strings.Repeat("a", 40)}
	req = client.AddRequest{URL: "http://prowlarr/1/download?link=b"}
	if err := resolveLink(ctx, addTarget{Source: src.name, Link: req.URL}, &req); err != nil || !strings.HasPrefix(req.Magnet, "magnet:") || req.URL != "" {
		t.Errorf("request %+v, err %v", req, err)
	}

	// Links the source does not resolve, other sources and links without a source are left alone.
	for _, at := range []addTarget{
		{Source: src.name, Link: "magnet:?xt=urn:btih:" + strings.Repeat("b", 40)},
		{Source: "nyaa", Link: "https://nyaa.si/download/1.torrent"},
		{Link: "https://nyaa.si/download/1.torrent"},
		{Source: src.name},
	} {
		req = client.AddRequest{URL: at.Link}
		if err := resolveLink(ctx, at, &req); err != nil || req.URL != at.Link || req.TorrentFile != nil || req.Magnet != "" {
			t.Errorf("%+v changed the request to %+v (err %v)", at, req, err)
		}
	}

	// A failure is the pick's failure.
	src.err = errors.New("indexer down")
	req = client.AddRequest{URL: "http://prowlarr/1/download?link=c"}
	if err := resolveLink(ctx, addTarget{Source: src.name, Link: req.URL}, &req); err == nil || !strings.Contains(err.Error(), "indexer down") {
		t.Errorf("error %v", err)
	}
}
