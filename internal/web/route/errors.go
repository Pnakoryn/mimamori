// SPDX-License-Identifier: GPL-3.0-or-later

package route

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// MaxBody bounds a request body.
const MaxBody = 1 << 20

// ErrBody is the JSON body of every error answer.
type ErrBody struct {
	Error     string `json:"error"`
	RequestID string `json:"request_id,omitempty"`
}

// HTTPError is an error with a status.
type HTTPError struct {
	Status int
	Msg    string
}

func (e *HTTPError) Error() string { return e.Msg }

// Fail answers err: an HTTPError with its status and message, store.ErrNotFound as 404,
// anything else as a generic 500 that carries the request ID and is logged to log.
func Fail(log *slog.Logger, w http.ResponseWriter, r *http.Request, err error) {
	var he *HTTPError
	switch {
	case errors.As(err, &he):
		WriteJSON(w, he.Status, ErrBody{Error: he.Msg})
	case errors.Is(err, store.ErrNotFound):
		WriteJSON(w, http.StatusNotFound, ErrBody{Error: err.Error()})
	default:
		id := RequestID(r)
		log.Error("api request failed", "method", r.Method, "path", r.URL.Path, "request_id", id, "err", err)
		WriteJSON(w, http.StatusInternalServerError, ErrBody{Error: "internal error", RequestID: id})
	}
}

// WriteJSON answers status with v as indented JSON that is never cached.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
