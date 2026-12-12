// SPDX-License-Identifier: GPL-3.0-or-later

package route

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// The paged lists that the read routes of /api and the MCP read tools share
// (docs/adr/0005-agent-access.md §8.2): limit (default 20, at most 100) and an opaque cursor.

// PageDefault and PageMax are the default and the largest limit of a page.
const (
	PageDefault = 20
	PageMax     = 100
)

// Page is one page of a list.
type Page[T any] struct {
	Items []T `json:"items"`
	// Total is the number of items in the whole list.
	Total int `json:"total"`
	// NextCursor is the cursor of the next page, empty on the last one.
	NextCursor string `json:"next_cursor,omitempty"`
}

// Paginate cuts the page out of items. limit 0 is the default; the cursor is the offset of
// the first item, as the previous page's next_cursor gave it.
func Paginate[T any](items []T, limit int, cursor string) (Page[T], error) {
	if limit < 0 || limit > PageMax {
		return Page[T]{}, BadRequest("limit: %d is not between 1 and %d (0 or absent is the default)", limit, PageMax)
	}
	if limit == 0 {
		limit = PageDefault
	}
	off := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 || n > len(items) {
			return Page[T]{}, BadRequest("cursor: %q is not a cursor of this list", cursor)
		}
		off = n
	}
	end := min(off+limit, len(items))
	p := Page[T]{Items: slices.Clone(items[off:end]), Total: len(items)}
	if p.Items == nil {
		p.Items = []T{}
	}
	if end < len(items) {
		p.NextCursor = strconv.Itoa(end)
	}
	return p, nil
}

// BadRequest is a 400 with the formatted message.
func BadRequest(format string, a ...any) error {
	return &HTTPError{Status: http.StatusBadRequest, Msg: fmt.Sprintf(format, a...)}
}

// Conflict is a request the state does not allow (409).
func Conflict(format string, a ...any) error {
	return &HTTPError{Status: http.StatusConflict, Msg: fmt.Sprintf(format, a...)}
}

// NotFound maps a missing row to a 404 with what was looked for.
func NotFound(err error, what string) error {
	if errors.Is(err, store.ErrNotFound) {
		return &HTTPError{Status: http.StatusNotFound, Msg: what + " not found"}
	}
	return err
}
