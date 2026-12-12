// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"html"
	"html/template"
	"strings"
)

// formErrs are the validation errors of a form by field name (the input's name). The empty
// name holds what belongs to no field; it is shown at the top of the form (docs/UI.md,
// Form errors). A nil formErrs is a form without errors.
type formErrs map[string]string

// storedKey is a key no input has: its presence says part of the save happened before the
// error, so the audit log must not call the request "refused" (nothing stored).
const storedKey = "\x00stored"

// partial marks e as the errors of a save that stored something.
func (e formErrs) partial() { e[storedKey] = "1" }

// add records msg for field; a second error of the same field is appended.
func (e formErrs) add(field, msg string) {
	if old := e[field]; old != "" {
		msg = old + "; " + msg
	}
	e[field] = msg
}

// finish adds the summary at the top of the form and returns e, or nil when there is no error.
func (e formErrs) finish() formErrs {
	if len(e) == 0 {
		return nil
	}
	if g := e[""]; g != "" {
		e[""] = "Not saved: " + g
	} else {
		e[""] = "Not saved. Fix the marked fields."
	}
	return e
}

// splitErrors puts each line of lines into the field its "key: message" prefix names (fields
// maps a prefix to a field name) and the rest into the form's own error.
func (e formErrs) splitErrors(lines []string, fields map[string]string) {
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		key, msg, ok := strings.Cut(l, ": ")
		if f, known := fields[key]; ok && known {
			e.add(f, msg)
		} else {
			e.add("", l)
		}
	}
}

// fielderr is the error text of field under its input, with the id its input's
// aria-describedby names (fieldattr).
func fielderr(e formErrs, field string) template.HTML {
	msg := e[field]
	if msg == "" {
		return ""
	}
	return template.HTML(`<span class="field-error" id="` + errID(field) + `">` + html.EscapeString(msg) + `</span>`) //nolint:gosec // G203: field is a constant of the templates, msg is escaped
}

// fieldattr are the attributes of the input of a field with an error, with a leading space:
// the templates put it right after the previous attribute or the tag name.
func fieldattr(e formErrs, field string) template.HTMLAttr {
	if e[field] == "" {
		return ""
	}
	return template.HTMLAttr(` aria-invalid="true" aria-describedby="` + errID(field) + `"`) //nolint:gosec // G203: field is a constant of the templates, escaped by errID
}

func errID(field string) string { return "err-" + html.EscapeString(field) }
