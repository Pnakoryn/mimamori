// SPDX-License-Identifier: GPL-3.0-or-later

package provider

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
)

func fieldsDescriptor(fields ...Field) Descriptor {
	return Descriptor{Kind: KindClient, Type: "transmission", DisplayName: "Transmission", APIVersion: 1,
		Credentials: []Credential{{Key: "password", Label: "Password", Kind: CredentialPassword}},
		Fields:      fields}
}

func TestDescriptorCheckFields(t *testing.T) {
	url := Field{Key: "url", Label: "Address", Kind: FieldURL, Required: true}
	if err := fieldsDescriptor(url, Field{Key: "path_map", Label: "Folders", Kind: FieldPathMap}).Check(); err != nil {
		t.Fatalf("valid fields: %v", err)
	}
	for name, f := range map[string][]Field{
		"key name":      {{Key: "name", Label: "Name", Kind: FieldText}},
		"key type":      {{Key: "type", Label: "Type", Kind: FieldText}},
		"credential":    {{Key: "password", Label: "Password", Kind: FieldText}},
		"duplicate":     {url, url},
		"empty label":   {{Key: "user", Kind: FieldText}},
		"unknown kind":  {{Key: "user", Label: "User", Kind: "number"}},
		"bad key":       {{Key: "User", Label: "User", Kind: FieldText}},
		"no kind given": {{Key: "user", Label: "User"}},
	} {
		if err := fieldsDescriptor(f...).Check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseFields(t *testing.T) {
	d := fieldsDescriptor(
		Field{Key: "url", Label: "Address", Kind: FieldURL, Required: true},
		Field{Key: "category", Label: "Category", Kind: FieldText},
		Field{Key: "path_map", Label: "Folder mapping", Kind: FieldPathMap},
	)
	for name, c := range map[string]struct {
		vals map[string][]string
		key  string
	}{
		"required empty":   {map[string][]string{"url": {"  "}}, "url"},
		"not http":         {map[string][]string{"url": {"ftp://x"}}, "url"},
		"user info":        {map[string][]string{"url": {"http://u:p@h"}}, "url"},
		"half row":         {map[string][]string{"url": {"http://h"}, "path_map_local": {"/data"}, "path_map_remote": {""}}, "path_map"},
		"relative path":    {map[string][]string{"url": {"http://h"}, "path_map_local": {"data"}, "path_map_remote": {"/downloads"}}, "path_map"},
		"relative remote":  {map[string][]string{"url": {"http://h"}, "path_map_local": {"/data"}, "path_map_remote": {"downloads"}}, "path_map"},
		"only remote side": {map[string][]string{"url": {"http://h"}, "path_map_remote": {"/downloads"}}, "path_map"},
	} {
		tbl, errs := d.ParseFields(c.vals)
		if errs[c.key] == "" || len(errs) != 1 {
			t.Errorf("%s: errors %v, want one at %s (table %v)", name, errs, c.key, tbl)
		}
		if strings.Contains(errs[c.key], "u:p") || strings.Contains(errs[c.key], "ftp://") {
			t.Errorf("%s: the error repeats the URL: %s", name, errs[c.key])
		}
	}
	tbl, errs := d.ParseFields(map[string][]string{
		"url":             {" http://10.0.0.9:9091/transmission/rpc "},
		"category":        {""},
		"path_map_local":  {"/data", "", "/srv/b"},
		"path_map_remote": {"/downloads", "", `D:\Anime`},
		"undeclared":      {"x"},
		"password":        {"pw"},
	})
	want := map[string]any{
		"url":      "http://10.0.0.9:9091/transmission/rpc",
		"path_map": []config.PathMapping{{Local: "/data", Remote: "/downloads"}, {Local: "/srv/b", Remote: `D:\Anime`}},
	}
	if len(errs) != 0 || !reflect.DeepEqual(tbl, want) {
		t.Errorf("valid values: %v %v, want %v", tbl, errs, want)
	}
}
