// SPDX-License-Identifier: GPL-3.0-or-later

package adapters

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/nonet"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/source"
)

func TestBuiltin(t *testing.T) {
	r := Builtin()
	var got []string
	for _, d := range r.Descriptors() {
		if err := d.Check(); err != nil {
			t.Error(err)
		}
		got = append(got, string(d.Kind)+"/"+d.Type)
	}
	want := []string{"list/anilist", "list/kitsu", "list/myanimelist", "metadata/anilist", "metadata/offline", "source/animetosho", "source/nyaa", "source/subsplease", "source/torznab", "client/deluge", "client/embedded", "client/qbittorrent", "client/transmission", "mediaserver/jellyfin"}
	if len(got) != len(want) {
		t.Fatalf("adapters = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("adapters = %v, want %v", got, want)
		}
	}
}

// The default configuration's sections become instances the registries build into
// equivalent sources and clients: same names, the fallback only when enabled, the
// password read under its section name.
func TestDefaultInstances(t *testing.T) {
	cfg := config.Defaults()
	cfg.QBittorrent.URL, cfg.QBittorrent.Username = "http://qbit.lan:8080", "admin"
	cfg.QBittorrent.PathMap = config.PathMappings{{Local: "/mnt/anime", Remote: "/downloads/anime"}}
	cfg.Nyaa.MinInterval = config.Duration(5 * time.Second)
	r := Builtin()

	srcs, err := r.Sources.BuildAll(DefaultSources(&cfg), provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 1 || srcs[0].Name() != "nyaa" {
		t.Fatalf("sources = %v", srcs)
	}
	if c, ok := source.CapabilitiesOf(srcs[0]); !ok || !c.LatestFeed {
		t.Fatalf("nyaa capabilities = %+v", c)
	}
	cfg.AnimeTosho.Enabled = true
	if srcs, err = r.Sources.BuildAll(DefaultSources(&cfg), provider.Deps{}); err != nil || len(srcs) != 2 || srcs[1].Name() != "animetosho" {
		t.Fatalf("with the fallback: %v, %v", srcs, err)
	}

	var asked string
	cl, err := r.Clients.Build(DefaultClient(&cfg), provider.Deps{Secrets: func(_ context.Context, name string) (string, error) {
		asked = name
		return "pw", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	qb, err := cl.(client.Provider).Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if asked != "qbittorrent.password" {
		t.Fatalf("the password was read as %q", asked)
	}
	if got := qb.(*qbittorrent.Client).RemotePath("/mnt/anime/Show"); got != "/downloads/anime/Show" {
		t.Fatalf("path map lost: %q", got)
	}
}

func TestConfiguredSources(t *testing.T) {
	reg := Builtin().Sources
	cfg := config.Defaults()
	if got, err := BuildConfigured(&cfg, reg, provider.Deps{}); err != nil || len(got.Airing)+len(got.Indexers) != 0 {
		t.Fatalf("default: %v, %v", got, err)
	}
	cfg.Sources = []map[string]any{{"type": "subsplease", "resolution": "720", "min_interval": "2s"}}
	cs, err := BuildConfigured(&cfg, reg, provider.Deps{})
	got := cs.Airing
	if err != nil || len(got) != 1 || len(cs.Indexers) != 0 || got[0].Name() != "subsplease" {
		t.Fatalf("subsplease: %v, %v", cs, err)
	}
	if c, _ := source.CapabilitiesOf(got[0]); !c.LatestFeed || c.TextSearch || !c.InfoHash || c.Seeders {
		t.Errorf("capabilities = %+v", c)
	}
	for name, tbl := range map[string]map[string]any{
		"unknown type":    {"type": "nope"},
		"no type":         {"resolution": "720"},
		"single section":  {"type": "nyaa"},
		"bad setting":     {"type": "subsplease", "colour": "red"},
		"bad resolution":  {"type": "subsplease", "resolution": "4k"},
		"type not string": {"type": 3},
	} {
		cfg.Sources = []map[string]any{tbl}
		if _, err := BuildConfigured(&cfg, reg, provider.Deps{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	cfg.Sources = []map[string]any{{"type": "subsplease"}, {"type": "subsplease"}}
	if _, err := BuildConfigured(&cfg, reg, provider.Deps{}); err == nil {
		t.Error("two subsplease instances accepted")
	}
}

// Torznab is the first multi-instance source: any number of named instances, searching ones
// go to the indexers, a disabled one is left out, and a name may not repeat.
func TestConfiguredTorznab(t *testing.T) {
	reg := Builtin().Sources
	cfg := config.Defaults()
	cfg.Sources = []map[string]any{
		{"type": "subsplease"},
		{"type": "torznab", "name": "nyaa_prowlarr", "url": "http://prowlarr:9696/1/"},
		{"type": "torznab", "name": "tracker", "url": "http://prowlarr:9696/2/", "categories": []any{int64(5070)}},
		{"type": "torznab", "name": "off", "url": "http://prowlarr:9696/3/", "enabled": false},
	}
	cs, err := BuildConfigured(&cfg, reg, provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs.Airing) != 1 || len(cs.Indexers) != 2 || cs.Indexers[0].Name() != "nyaa_prowlarr" || cs.Indexers[1].Name() != "tracker" {
		t.Fatalf("airing %v, indexers %v", cs.Airing, cs.Indexers)
	}
	if b, ok := cs.Indexers[0].(source.Budgeted); !ok || b.QueryShare() != 10 {
		t.Errorf("query share of %v", cs.Indexers[0])
	}
	// A key that is not a setting is an unknown setting.
	old := config.Defaults()
	old.Sources = []map[string]any{{"type": "torznab", "name": "p", "url": "http://prowlarr:9696/1/", "query_share": int64(5)}}
	if _, err := BuildConfigured(&old, reg, provider.Deps{}); err == nil || !strings.Contains(err.Error(), "query_share") {
		t.Errorf("removed query_share: %v, want an unknown setting", err)
	}
	// The UI and the secret catalog see the instances, with their credential.
	var names []string
	for _, inst := range Instances(&cfg) {
		if inst.Type == "torznab" {
			names = append(names, provider.SecretName(inst, "api_key"))
		}
	}
	if len(names) != 2 || names[0] != "sources.nyaa_prowlarr.api_key" {
		t.Errorf("secret names %v", names)
	}
	cfg.Sources = []map[string]any{
		{"type": "torznab", "name": "same", "url": "http://a/"}, {"type": "torznab", "name": "same", "url": "http://b/"}}
	if _, err := BuildConfigured(&cfg, reg, provider.Deps{}); err == nil {
		t.Error("a repeated name was accepted")
	}
	cfg.Sources = []map[string]any{{"type": "torznab", "name": "p", "url": "http://a/", "enabled": "yes"}}
	if _, err := BuildConfigured(&cfg, reg, provider.Deps{}); err == nil {
		t.Error("enabled = \"yes\" was accepted")
	}
}

// Contract: no registered adapter lets a credential out. Every credential of every
// compiled-in adapter gets a marker value; the built instance, its connection test, its
// errors and its log output must not contain any of them.
func TestNoAdapterLeaksItsCredentials(t *testing.T) {
	r := Builtin()
	var all []string
	for _, d := range r.Descriptors() {
		for _, c := range d.Credentials {
			all = append(all, "MARK-"+d.Type+"-"+c.Key)
		}
	}
	if len(all) == 0 {
		t.Fatal("no adapter declares credentials; the test checks nothing")
	}
	insts := Instances(configWithURLs(t))
	for _, inst := range insts {
		_, ok := r.Describe(inst)
		if !ok {
			t.Fatalf("%s: no adapter", inst)
		}
		var log providertest.Log
		deps := provider.Deps{Log: log.Logger(),
			Secrets: func(_ context.Context, name string) (string, error) {
				return "MARK-" + inst.Type + "-" + name[strings.LastIndex(name, ".")+1:], nil
			},
			SetSecrets: func(context.Context, string, string) error { return nil }}
		v, err := r.Build(inst, deps)
		if err != nil {
			t.Fatalf("%s: %v", inst, err)
		}
		providertest.NoSecrets(t, all, inst.String(), v)
		if c, ok := v.(provider.Checker); ok {
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := c.Check(cctx)
			cancel()
			if err == nil {
				t.Errorf("%s: a check against nothing passed", inst)
			}
			providertest.NoSecrets(t, all, inst.String()+" check error", err)
		}
		providertest.NoSecretsIn(t, all, inst.String()+" log", log.String())
	}
}

// A config copy without secrets (a backup without --include-secrets) must not carry a
// credential that an adapter declares, set inline in the instance's table.
func TestStripSecretsCoversEveryCredential(t *testing.T) {
	n := 0
	for _, d := range Builtin().Descriptors() {
		for _, c := range d.Credentials {
			n++
			header := "[[" + provider.ConfigSection(d.Kind) + "]]"
			if d.Kind == provider.KindClient {
				header = "[client]"
			}
			in := header + "\ntype = \"" + d.Type + "\"\n" + c.Key + " = \"MARK-value\"\n" + c.Key + "_file = \"/MARK-file\"\n"
			got, err := config.StripSecrets(in)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got, "MARK") || !strings.Contains(got, d.Type) {
				t.Errorf("%s/%s credential %s survives StripSecrets:\n%s", d.Kind, d.Type, c.Key, got)
			}
		}
	}
	if n == 0 {
		t.Fatal("no adapter declares credentials; the test checks nothing")
	}
}

func configWithURLs(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Defaults()
	cfg.AnimeTosho.Enabled = true
	// Unreachable addresses: the checks fail fast without leaving the machine.
	cfg.QBittorrent.URL = "http://127.0.0.1:1"
	cfg.Nyaa.BaseURL = "http://127.0.0.1:1"
	cfg.AnimeTosho.BaseURL = "http://127.0.0.1:1"
	return &cfg
}

func TestConfiguredMetadata(t *testing.T) {
	reg := Builtin().Metadata
	cfg := config.Defaults()
	if got, err := MetadataProviders(&cfg, reg, provider.Deps{DataDir: t.TempDir()}); err != nil || len(got) != 0 {
		t.Fatalf("default: %v, %v", got, err)
	}
	cfg.Metadata = []map[string]any{
		{"type": "offline", "path": "/tmp/offline.json"},
		{"type": "anilist", "name": "al", "enabled": false},
	}
	got, err := MetadataProviders(&cfg, reg, provider.Deps{DataDir: t.TempDir()})
	if err != nil || len(got) != 1 || got[0].Name() != "offline" {
		t.Fatalf("offline: %v, %v", got, err)
	}
	for name, tbl := range map[string]map[string]any{
		"unknown type":     {"type": "nope"},
		"no type":          {"max_age": "72h"},
		"bad setting":      {"type": "offline", "colour": "red"},
		"typo in a key":    {"type": "offline", "max_agee": "72h"},
		"type not string":  {"type": 3},
		"enabled not bool": {"type": "offline", "enabled": "yes"},
		"singleton name":   {"type": "offline", "name": "second"},
	} {
		cfg.Metadata = []map[string]any{tbl}
		if _, err := MetadataProviders(&cfg, reg, provider.Deps{DataDir: t.TempDir()}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A disabled instance is still checked.
	cfg.Metadata = []map[string]any{{"type": "nope", "enabled": false}}
	if _, err := ConfiguredMetadata(&cfg, reg); err == nil {
		t.Error("a disabled instance of an unknown type was accepted")
	}
}

// stubList is a minimal list adapter to exercise the [[lists]] parsing with.
type stubList struct{ animelist.Provider }

func stubRegistry(t *testing.T) *animelist.Registry {
	t.Helper()
	d := provider.Descriptor{Kind: provider.KindList, Type: "stublist", DisplayName: "Stub", APIVersion: animelist.APIVersion,
		Credentials: []provider.Credential{{Key: "token", Label: "Token", Kind: provider.CredentialToken, Required: true}}}
	reg := animelist.NewRegistry()
	reg.MustRegister(animelist.Adapter{Descriptor: d, New: func(inst provider.Instance, _ provider.Deps) (animelist.Provider, error) {
		var s struct {
			Statuses []string `toml:"statuses"`
		}
		if err := inst.Decode(&s, d.Credentials...); err != nil {
			return nil, err
		}
		return stubList{}, nil
	}})
	return reg
}

func TestConfiguredLists(t *testing.T) {
	reg := stubRegistry(t)
	cfg := config.Defaults()
	if got, err := ConfiguredLists(&cfg, reg); err != nil || len(got) != 0 {
		t.Fatalf("default: %v, %v", got, err)
	}
	cfg.Lists = []map[string]any{
		{"type": "stublist", "statuses": []string{"CURRENT"}},
		{"type": "stublist", "name": "off", "enabled": false},
		{"type": "stublist", "name": "second"},
	}
	got, err := ConfiguredLists(&cfg, reg)
	if err != nil || len(got) != 2 || got[0].Name != "stublist" || got[1].Name != "second" || got[0].Settings["enabled"] != nil {
		t.Fatalf("lists: %v, %v", got, err)
	}
	for _, inst := range got {
		if _, err := reg.Build(inst, provider.Deps{}); err != nil {
			t.Fatalf("build %s: %v", inst, err)
		}
	}
	// The instances' declared credentials get their own secret names in the settings catalog,
	// next to the default AniList one.
	describe := func(inst provider.Instance) (provider.Descriptor, bool) {
		if inst.Type == "stublist" {
			return reg.Descriptors()[0], true
		}
		return Builtin().Describe(inst)
	}
	var keys []string
	for _, f := range secrets.FieldsFor(append(DefaultLists(&cfg), got...), describe) {
		keys = append(keys, f.Key)
	}
	for _, want := range []string{"anilist.token", "lists.stublist.token", "lists.second.token"} {
		if !slices.Contains(keys, want) {
			t.Errorf("credential %s missing from %v", want, keys)
		}
	}
	for name, tbl := range map[string]map[string]any{
		"unknown type":  {"type": "nope"},
		"no type":       {"statuses": []string{"CURRENT"}},
		"anilist":       {"type": "anilist"},
		"bad setting":   {"type": "stublist", "no_such": 1},
		"bad enabled":   {"type": "stublist", "enabled": "yes"},
		"bad name type": {"type": "stublist", "name": 3},
	} {
		cfg.Lists = []map[string]any{tbl}
		insts, err := ConfiguredLists(&cfg, reg)
		if err == nil && len(insts) == 1 {
			_, err = reg.Build(insts[0], provider.Deps{}) // settings are decoded strictly when built
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	cfg.Lists = []map[string]any{{"type": "stublist"}, {"type": "stublist"}}
	if _, err := ConfiguredLists(&cfg, reg); err == nil {
		t.Error("a repeated name was accepted")
	}
}

// A second AniList account is an instance of its own with its own credentials; the
// name of the [anilist] section's account is taken.
func TestSecondAniListAccount(t *testing.T) {
	cfg := config.Defaults()
	cfg.Lists = []map[string]any{{"type": "anilist", "name": "partner", "statuses": []string{"CURRENT"}}}
	got, err := ConfiguredLists(&cfg, Builtin().Lists)
	if err != nil || len(got) != 1 || got[0].Name != "partner" {
		t.Fatalf("lists: %v, %v", got, err)
	}
	var keys []string
	for _, f := range secrets.FieldsFor(Instances(&cfg), Builtin().Describe) {
		keys = append(keys, f.Key)
	}
	for _, want := range []string{"anilist.token", "lists.partner.token", "lists.partner.client_secret"} {
		if !slices.Contains(keys, want) {
			t.Errorf("credential %s missing from %v", want, keys)
		}
	}
	cfg.Lists = []map[string]any{{"type": "anilist", "name": "anilist"}}
	if _, err := ConfiguredLists(&cfg, Builtin().Lists); err == nil {
		t.Error("a second account named like the [anilist] one was accepted")
	}
}

// Without [[lists]] the instances are the default ones of the single sections.
func TestNoListsTableChangesNothing(t *testing.T) {
	cfg := config.Defaults()
	if extra, err := ConfiguredLists(&cfg, Builtin().Lists); err != nil || len(extra) != 0 {
		t.Fatalf("ConfiguredLists = %v, %v", extra, err)
	}
	var lists []string
	for _, inst := range Instances(&cfg) {
		if inst.Kind == provider.KindList {
			lists = append(lists, inst.Name)
		}
	}
	if len(lists) != 1 || lists[0] != "anilist" {
		t.Errorf("list instances = %v, want [anilist]", lists)
	}
}

// A `[[lists]]` table of type myanimelist builds with the real adapter, its settings are
// checked, and its credentials get their secret names in the settings catalog.
func TestConfiguredMyAnimeList(t *testing.T) {
	cfg := config.Defaults()
	cfg.Lists = []map[string]any{{"type": "myanimelist", "statuses": []any{"CURRENT", "PLANNING"}}}
	reg := Builtin()
	insts, err := ConfiguredLists(&cfg, reg.Lists)
	if err != nil || len(insts) != 1 || insts[0].Name != "myanimelist" {
		t.Fatalf("ConfiguredLists = %v, %v", insts, err)
	}
	p, err := reg.Lists.Build(insts[0], provider.Deps{})
	if err != nil || p.Namespace() != provider.NSMAL {
		t.Fatalf("Build = %v, %v", p, err)
	}
	var keys []string
	for _, f := range secrets.FieldsFor(append(DefaultLists(&cfg), insts...), reg.Describe) {
		keys = append(keys, f.Key)
	}
	for _, want := range []string{"anilist.token", "lists.myanimelist.client_id", "lists.myanimelist.client_secret", "lists.myanimelist.token"} {
		if !slices.Contains(keys, want) {
			t.Errorf("credential %s missing from %v", want, keys)
		}
	}
	cfg.Lists = []map[string]any{{"type": "myanimelist", "statuses": []any{"WATCHING"}}}
	insts, err = ConfiguredLists(&cfg, reg.Lists)
	if err == nil {
		_, err = reg.Lists.Build(insts[0], provider.Deps{})
	}
	if err == nil {
		t.Error("an unknown status was accepted")
	}
}

func TestConfiguredMediaServers(t *testing.T) {
	reg := Builtin().MediaServers
	cfg := config.Defaults()
	if got, err := ConfiguredMediaServers(&cfg, reg); err != nil || len(got) != 0 {
		t.Fatalf("no table: %v, %v", got, err)
	}
	cfg.MediaServers = []map[string]any{
		{"type": "jellyfin", "name": "home", "url": "http://jf:8096", "user": "alice"},
		{"type": "jellyfin", "name": "off", "url": "http://jf2:8096", "enabled": false},
	}
	got, err := ConfiguredMediaServers(&cfg, reg)
	if err != nil || len(got) != 1 || got[0].Name != "home" {
		t.Fatalf("got %v, %v", got, err)
	}
	// The credential shows up in Settings under its instance.
	var names []string
	for _, inst := range Instances(&cfg) {
		if inst.Kind == provider.KindMediaServer {
			names = append(names, provider.SecretName(inst, "api_key"))
		}
	}
	if len(names) != 2 || names[0] != "media_servers.home.api_key" {
		t.Errorf("secret names %v", names)
	}
	cfg.MediaServers = []map[string]any{{"type": "nope-server", "url": "http://x"}}
	if _, err := ConfiguredMediaServers(&cfg, reg); err == nil {
		t.Error("an unknown type was accepted")
	}
	cfg.MediaServers = []map[string]any{{"type": "jellyfin", "url": "http://x", "enabled": "yes"}}
	if _, err := ConfiguredMediaServers(&cfg, reg); err == nil {
		t.Error(`enabled = "yes" was accepted`)
	}
}

func TestConfiguredClient(t *testing.T) {
	def := config.Defaults()
	cfg := &def
	if inst, ok, err := ParseClient(cfg); ok || err != nil || ConfiguredClient(cfg).Type != "qbittorrent" {
		t.Fatalf("without [client]: %v %v %v", inst, ok, err)
	}
	cfg.Client = map[string]any{"type": "transmission", "url": "http://tr:9091",
		"path_map": []map[string]any{{"local": "/mnt/anime", "remote": "/data/anime"}}}
	inst := ConfiguredClient(cfg)
	if inst.Type != "transmission" || inst.Name != "transmission" || inst.Settings["url"] != "http://tr:9091" {
		t.Fatalf("instance = %+v", inst)
	}
	if _, ok, err := ConfiguredClientChecked(cfg, Builtin().Clients); !ok || err != nil {
		t.Fatalf("checked: %v %v", ok, err)
	}
	if pm := ClientPathMap(cfg); len(pm) != 1 || pm[0].Remote != "/data/anime" {
		t.Errorf("path map = %v", pm)
	}
	found := false
	for _, i := range Instances(cfg) {
		found = found || i.Kind == provider.KindClient && i.Type == "transmission"
		if i.Kind == provider.KindClient && i.Type == "qbittorrent" {
			t.Error("qbittorrent is still an instance next to [client]")
		}
	}
	if !found {
		t.Error("the [client] instance is not among the instances (its credentials would not show in the web UI)")
	}
	if got := provider.SecretName(inst, "password"); got != "client.transmission.password" {
		t.Errorf("secret name = %s", got)
	}

	for name, tbl := range map[string]map[string]any{
		"no type":      {"url": "x"},
		"qbittorrent":  {"type": "qbittorrent"},
		"unknown type": {"type": "nope"},
		"bad setting":  {"type": "transmission", "nope": 1},
	} {
		cfg.Client = tbl
		_, _, err := ConfiguredClientChecked(cfg, Builtin().Clients)
		if err == nil {
			_, err = Builtin().Clients.Build(ConfiguredClient(cfg), provider.Deps{})
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// "Find shows to follow", the catalog API and the agent tool need a metadata provider that
// can search: at least one built-in must implement metadata.Searcher.
func TestBuiltinMetadataCanSearch(t *testing.T) {
	reg := Builtin().Metadata
	for _, typ := range reg.Types() {
		inst := provider.Instance{Kind: provider.KindMetadata, Name: typ, Type: typ, Settings: map[string]any{}}
		p, err := reg.Build(inst, provider.Deps{DataDir: t.TempDir()})
		if err != nil {
			continue
		}
		if _, ok := p.(metadata.Searcher); ok {
			return
		}
	}
	t.Fatal("no built-in metadata provider implements metadata.Searcher")
}

// TestDeclaredFieldsAreSettings: an instance holding a valid value for each declared field
// builds, so a field key the adapter does not read (a misspelling) fails here.
func TestDeclaredFieldsAreSettings(t *testing.T) {
	r := Builtin()
	for _, d := range r.Descriptors() {
		if len(d.Fields) == 0 {
			continue
		}
		vals := map[string][]string{}
		for _, f := range d.Fields {
			switch f.Kind {
			case provider.FieldText:
				vals[f.Key] = []string{"x"}
			case provider.FieldURL:
				vals[f.Key] = []string{"http://10.0.0.9:8080"}
			case provider.FieldPathMap:
				vals[f.Key+"_local"], vals[f.Key+"_remote"] = []string{"/data"}, []string{"/downloads"}
			}
		}
		tbl, errs := d.ParseFields(vals)
		if len(errs) > 0 || len(tbl) != len(d.Fields) {
			t.Errorf("%s %s: valid values refused: %v (table %v)", d.Kind, d.Type, errs, tbl)
			continue
		}
		inst := provider.Instance{Kind: d.Kind, Type: d.Type, Name: "x_" + d.Type, Settings: tbl}
		if _, err := r.Build(inst, provider.Deps{}); err != nil {
			t.Errorf("%s: %v", inst, err)
		}
	}
}

func TestMain(m *testing.M) {
	nonet.Block()
	os.Exit(m.Run())
}
