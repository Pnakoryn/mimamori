// SPDX-License-Identifier: GPL-3.0-or-later

package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type thing struct {
	inst Instance
	deps Deps
}

func testAdapter(typ string, singleton bool, creds ...Credential) Adapter[*thing] {
	return Adapter[*thing]{
		Descriptor: Descriptor{Kind: KindSource, Type: typ, DisplayName: typ, APIVersion: 1, Singleton: singleton, Credentials: creds},
		New: func(inst Instance, d Deps) (*thing, error) {
			var s struct {
				URL      string        `toml:"url"`
				Interval time.Duration `toml:"interval"`
			}
			if err := inst.Decode(&s, creds...); err != nil {
				return nil, err
			}
			return &thing{inst: inst, deps: d}, nil
		},
	}
}

func TestRegister(t *testing.T) {
	r := NewRegistry[*thing](KindSource, 1)
	if err := r.Register(testAdapter("good", false)); err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]Adapter[*thing]{
		"duplicate":     testAdapter("good", false),
		"bad type":      testAdapter("Bad-Type", false),
		"other version": func() Adapter[*thing] { a := testAdapter("v2", false); a.APIVersion = 2; return a }(),
		"other kind":    func() Adapter[*thing] { a := testAdapter("k", false); a.Kind = KindClient; return a }(),
		"no factory":    func() Adapter[*thing] { a := testAdapter("nf", false); a.New = nil; return a }(),
		"no label":      testAdapter("nl", false, Credential{Key: "token", Kind: CredentialToken}),
		"oauth flows":   testAdapter("of", false, Credential{Key: "token", Label: "T", Kind: CredentialOAuth}),
		"twice":         testAdapter("tw", false, Credential{Key: "a", Label: "A", Kind: CredentialPassword}, Credential{Key: "a", Label: "A", Kind: CredentialPassword}),
	} {
		if err := r.Register(a); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
	if got := r.Types(); len(got) != 1 || got[0] != "good" {
		t.Fatalf("types = %v", got)
	}
}

func TestValidateAndBuild(t *testing.T) {
	r := NewRegistry[*thing](KindSource, 1)
	r.MustRegister(testAdapter("multi", false))
	r.MustRegister(testAdapter("single", true))

	err := r.Validate([]Instance{
		{Kind: KindSource, Name: "a", Type: "multi"},
		{Kind: KindSource, Name: "a", Type: "multi"},        // duplicate name
		{Kind: KindSource, Name: "b", Type: "nope"},         // unknown type
		{Kind: KindSource, Name: "Bad", Type: "multi"},      // bad name
		{Kind: KindSource, Name: "single2", Type: "single"}, // singleton renamed
		{Kind: KindSource, Name: "c"},                       // no type
		{Kind: KindClient, Name: "d", Type: "multi"},        // wrong kind
	})
	for _, want := range []string{`name "a" used twice`, `unknown type "nope"`, `name "Bad"`, "allows one instance", "type missing", "a client instance"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate error %v does not mention %q", err, want)
		}
	}

	got, err := r.Build(Instance{Kind: KindSource, Name: "a", Type: "multi",
		Settings: map[string]any{"url": "http://x", "interval": "3s"}}, Deps{})
	if err != nil || got.inst.Name != "a" {
		t.Fatalf("Build = %+v, %v", got, err)
	}
	_, err = r.Build(Instance{Kind: KindSource, Name: "a", Type: "multi", Settings: map[string]any{"urll": "x"}}, Deps{})
	if err == nil || !strings.Contains(err.Error(), "unknown setting urll") {
		t.Fatalf("a typo gave %v", err)
	}
	all, err := r.BuildAll([]Instance{{Kind: KindSource, Name: "a", Type: "multi"}, {Kind: KindSource, Name: "single", Type: "single"}}, Deps{})
	if err != nil || len(all) != 2 {
		t.Fatalf("BuildAll = %d, %v", len(all), err)
	}
}

// Credentials are read through the core's resolver under their full names, only when
// declared, and their keys (and _file variants) are not settings of the adapter.
func TestSecrets(t *testing.T) {
	r := NewRegistry[*thing](KindSource, 1)
	r.MustRegister(testAdapter("torznab", false, Credential{Key: "api_key", Label: "API key", Kind: CredentialAPIKey, Required: true}))
	var asked []string
	deps := Deps{Secrets: func(_ context.Context, name string) (string, error) {
		asked = append(asked, name)
		return "k3y", nil
	}}
	got, err := r.Build(Instance{Kind: KindSource, Name: "prowlarr", Type: "torznab",
		Settings: map[string]any{"url": "http://prowlarr", "api_key_file": "/etc/key"}}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := got.deps.SecretValue(context.Background(), "api_key"); err != nil || v != "k3y" {
		t.Fatalf("api_key = %q, %v", v, err)
	}
	if _, err := got.deps.SecretValue(context.Background(), "password"); err == nil {
		t.Fatal("an undeclared credential was read")
	}
	if fmt.Sprint(asked) != "[sources.prowlarr.api_key]" {
		t.Fatalf("asked for %v", asked)
	}
	if got, _ := r.Build(Instance{Kind: KindSource, Name: "x", Type: "torznab"}, Deps{}); got.deps.Secret != nil {
		t.Fatal("a Secret without a resolver")
	}
}

func TestSecretName(t *testing.T) {
	for _, tc := range []struct {
		inst Instance
		key  string
		want string
	}{
		{Instance{Kind: KindClient, Name: "qbittorrent"}, "password", "qbittorrent.password"},
		{Instance{Kind: KindList, Name: "anilist"}, "token", "anilist.token"},
		{Instance{Kind: KindClient, Name: "seedbox"}, "password", "client.seedbox.password"},
		{Instance{Kind: KindSource, Name: "prowlarr"}, "api_key", "sources.prowlarr.api_key"},
		{Instance{Kind: KindMediaServer, Name: "jellyfin"}, "api_key", "media_servers.jellyfin.api_key"},
	} {
		if got := SecretName(tc.inst, tc.key); got != tc.want {
			t.Errorf("SecretName(%s, %s) = %q, want %q", tc.inst, tc.key, got, tc.want)
		}
	}
}

func TestExternalIDs(t *testing.T) {
	if id := (ExternalID{NSAniList, "154587"}); id.String() != "anilist:154587" {
		t.Fatalf("string = %q", id.String())
	}
	ids := IDs{}.With(NSAniList, "1").With(NSMAL, "2").With(NSAniList, "3").With(NSKitsu, "")
	if v, _ := ids.Get(NSAniList); v != "3" || len(ids) != 2 || ids.Check() != nil {
		t.Fatalf("ids = %v", ids)
	}
	if (IDs{{NSMAL, "1"}, {NSMAL, "2"}}).Check() == nil || (IDs{{NSMAL, ""}}).Check() == nil {
		t.Fatal("bad IDs passed Check")
	}
}

func TestUnauthorized(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", Unauthorized("qbittorrent: login failed"))
	if !errors.Is(err, ErrUnauthorized) || err.Error() != "wrapped: qbittorrent: login failed" {
		t.Fatalf("%v", err)
	}
}

func TestOAuthDeclarations(t *testing.T) {
	base := Descriptor{Kind: KindList, Type: "mal", DisplayName: "MyAnimeList", APIVersion: 1}
	with := func(c ...Credential) Descriptor { d := base; d.Credentials = c; return d }
	spec := &OAuthSpec{AuthURL: "https://a/authorize", TokenURL: "https://a/token", ClientIDKey: "client_id"}
	id := Credential{Key: "client_id", Label: "Client id", Kind: CredentialAPIKey}
	ok := Credential{Key: "token", Label: "Account", Kind: CredentialOAuth, OAuth: []string{FlowPKCE, FlowPin}, OAuthSpec: spec}
	if err := with(id, ok).Check(); err != nil {
		t.Fatalf("valid declaration: %v", err)
	}
	pin := Credential{Key: "token", Label: "Token", Kind: CredentialOAuth, OAuth: []string{FlowPin}}
	if err := with(pin).Check(); err != nil {
		t.Fatalf("a pin-only credential needs no endpoints: %v", err)
	}
	for name, c := range map[string][]Credential{
		"incomplete":        {{Key: "token", Label: "T", Kind: CredentialOAuth, OAuth: []string{FlowPKCE}, OAuthSpec: &OAuthSpec{TokenURL: "https://a/t"}}},
		"unknown flow":      {{Key: "token", Label: "T", Kind: CredentialOAuth, OAuth: []string{"magic"}}},
		"undeclared client": {{Key: "token", Label: "T", Kind: CredentialOAuth, OAuth: []string{FlowPKCE}, OAuthSpec: spec}},
		"flows on a key":    {{Key: "api_key", Label: "K", Kind: CredentialAPIKey, OAuth: []string{FlowPin}}},
	} {
		if err := with(c...).Check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestScopedSetSecret(t *testing.T) {
	written := map[string]string{}
	d := Deps{
		Secrets:    func(_ context.Context, name string) (string, error) { return "v:" + name, nil },
		SetSecrets: func(_ context.Context, name, value string) error { written[name] = value; return nil },
	}
	inst := Instance{Kind: KindList, Name: "mal", Type: "mal"}
	s := d.scoped(inst, []Credential{{Key: "token"}})
	ctx := context.Background()
	if v, err := s.SecretValue(ctx, "token"); err != nil || v != "v:lists.mal.token" {
		t.Errorf("Secret = %q, %v", v, err)
	}
	if err := s.SetSecret(ctx, "token", "new"); err != nil || written["lists.mal.token"] != "new" {
		t.Errorf("SetSecret: %v, %v", err, written)
	}
	if err := s.SetSecret(ctx, "other", "x"); err == nil {
		t.Error("an undeclared credential was written")
	}
	if s := (Deps{}).scoped(inst, nil); s.Secret != nil || s.SetSecret != nil {
		t.Error("scoping invented resolvers")
	}
}
