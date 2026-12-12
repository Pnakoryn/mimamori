// SPDX-License-Identifier: GPL-3.0-or-later

package provider

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
)

// FieldKind says what a plain setting of an adapter holds, which decides how the generic form
// asks for it and how ParseFields checks it. There are three; a new one is added only when an
// adapter needs it.
type FieldKind string

// Field kinds.
const (
	// FieldText is any text.
	FieldText FieldKind = "text"
	// FieldURL is an http or https address with a host and without user info.
	FieldURL FieldKind = "url"
	// FieldPathMap is rows of a local and a remote absolute path, stored as
	// [{"local": ..., "remote": ...}] (config.PathMapping). A form sends them as the
	// parallel values <key>_local and <key>_remote.
	FieldPathMap FieldKind = "path_map"
)

// Field declares a plain setting of an adapter that the owner sets: the generic form of
// Settings asks for it, and add_connection takes it. Test hooks (an endpoint a test points
// elsewhere) are not declared.
type Field struct {
	// Key is the setting's key in the instance's table.
	Key, Label string
	Kind       FieldKind
	Required   bool
	// Help is the hint under the input.
	Help string
}

// checkFields validates the declared fields.
func (d Descriptor) checkFields() []error {
	var errs []error
	seen := map[string]bool{}
	for _, f := range d.Fields {
		switch {
		case !ValidName(f.Key):
			errs = append(errs, fmt.Errorf("field key %q must match %s", f.Key, namePattern))
		case f.Key == "name" || f.Key == "type":
			errs = append(errs, fmt.Errorf("field %q: the key is reserved", f.Key))
		case seen[f.Key]:
			errs = append(errs, fmt.Errorf("field %q declared twice", f.Key))
		case slices.ContainsFunc(d.Credentials, func(c Credential) bool { return c.Key == f.Key }):
			errs = append(errs, fmt.Errorf("field %q is also a credential", f.Key))
		case f.Label == "":
			errs = append(errs, fmt.Errorf("field %q has no label", f.Key))
		}
		seen[f.Key] = true
		switch f.Kind {
		case FieldText, FieldURL, FieldPathMap:
		default:
			errs = append(errs, fmt.Errorf("field %q: unknown kind %q", f.Key, f.Kind))
		}
	}
	return errs
}

// ParseFields reads the declared fields from form values (a path map as the parallel values
// <key>_local and <key>_remote, empty rows dropped) and returns the table values and the errors
// by field key. A text or URL left empty and a path map without rows are left out of the
// table. Keys that are not declared are ignored. No error repeats a URL: it may hold a password.
func (d Descriptor) ParseFields(vals map[string][]string) (map[string]any, map[string]string) {
	first := func(k string) string {
		if v := vals[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	out := map[string]any{}
	errs := map[string]string{}
	for _, f := range d.Fields {
		switch f.Kind {
		case FieldText, FieldURL:
			v := first(f.Key)
			switch {
			case v == "" && f.Required:
				errs[f.Key] = f.Label + " is required."
			case v == "":
			case f.Kind == FieldURL:
				if msg := checkURL(v); msg != "" {
					errs[f.Key] = msg
					continue
				}
				out[f.Key] = v
			default:
				out[f.Key] = v
			}
		case FieldPathMap:
			rows, msg := pathRows(vals[f.Key+"_local"], vals[f.Key+"_remote"])
			switch {
			case msg != "":
				errs[f.Key] = msg
			case len(rows) == 0 && f.Required:
				errs[f.Key] = f.Label + " needs at least one row."
			case len(rows) > 0:
				out[f.Key] = rows
			}
		}
	}
	return out, errs
}

// checkURL is the message for a URL that is not an http(s) address with a host, or that
// holds user info; "" when it is fine.
func checkURL(v string) string {
	u, err := url.Parse(v)
	if err != nil || config.CheckHTTPURL(v) != nil {
		return "Enter an http or https address with a host, such as http://10.0.0.7:9091."
	}
	if u.User != nil {
		return "The address must not hold a user name or password."
	}
	return ""
}

// pathRows pairs the local and remote paths; an empty row is dropped.
func pathRows(locals, remotes []string) ([]config.PathMapping, string) {
	var rows []config.PathMapping
	var msgs []string
	for i := range max(len(locals), len(remotes)) {
		var m config.PathMapping
		if i < len(locals) {
			m.Local = strings.TrimSpace(locals[i])
		}
		if i < len(remotes) {
			m.Remote = strings.TrimSpace(remotes[i])
		}
		switch {
		case m == (config.PathMapping{}):
			continue
		case m.Local == "" || m.Remote == "":
			msgs = append(msgs, "A row needs both paths.")
			continue
		}
		// The local side is this host (POSIX); the remote side may run on another OS.
		ok := true
		if !strings.HasPrefix(m.Local, "/") {
			msgs = append(msgs, fmt.Sprintf("%q is not an absolute path.", m.Local))
			ok = false
		}
		if !config.IsAbsRemote(m.Remote) {
			msgs = append(msgs, fmt.Sprintf("%q is not an absolute path.", m.Remote))
			ok = false
		}
		if ok {
			rows = append(rows, m)
		}
	}
	return rows, strings.Join(slices.Compact(msgs), " ")
}
