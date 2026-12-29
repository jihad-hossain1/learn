package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/logging"
	"example.com/shop/internal/shop"
)

// statusClientClosed isn't an official status. Nginx made it popular, and it
// only appears in our logs.
const statusClientClosed = 499

// APIError is the one format for every error this API sends.
type APIError struct {
	Status  int               `json:"-"`
	Message string            `json:"error"`            // for people
	Code    string            `json:"code"`             // for programs: never changes
	Fields  map[string]string `json:"fields,omitempty"` // field name → problem
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message)
}

func newError(status int, code, message string) *APIError {
	return &APIError{Status: status, Code: code, Message: message}
}

func invalid(fields map[string]string) *APIError {
	e := newError(http.StatusUnprocessableEntity, "invalid_fields", "some fields are not valid")
	e.Fields = fields
	return e
}

// handler is a handler function that can return an error.
type handler func(w http.ResponseWriter, r *http.Request) error

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h(w, r); err != nil {
		writeError(w, r, err)
	}
}

// writeError is the only place where errors become responses.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		apiErr     *APIError
		invalidErr *shop.InvalidError
		unknownErr *shop.UnknownProductError
		stockErr   *shop.StockError
	)
	switch {
	case errors.As(err, &apiErr): // already in the right form
	case errors.As(err, &invalidErr):
		apiErr = invalid(invalidErr.Fields)
	case errors.Is(err, shop.ErrNotFound):
		apiErr = newError(http.StatusNotFound, "not_found", "no such product")
	case errors.Is(err, shop.ErrExists):
		apiErr = newError(http.StatusConflict, "already_exists", "a product with this id already exists")
	case errors.Is(err, shop.ErrOrderNotFound):
		apiErr = newError(http.StatusNotFound, "not_found", "no such order")
	case errors.Is(err, shop.ErrOrderStatus):
		apiErr = newError(http.StatusConflict, "wrong_status", err.Error())
	case errors.Is(err, shop.ErrKeyReused):
		apiErr = newError(http.StatusUnprocessableEntity, "key_reused", err.Error())
	case errors.As(err, &unknownErr):
		apiErr = invalid(lineFields(unknownErr.Lines, "productId"))
	case errors.As(err, &stockErr):
		apiErr = newError(http.StatusConflict, "not_enough_stock", "not enough in stock")
		apiErr.Fields = lineFields(stockErr.Lines, "quantity")
	case errors.Is(err, auth.ErrEmailTaken):
		apiErr = newError(http.StatusConflict, "email_taken", "this email is already registered")
	case errors.Is(err, auth.ErrBadLogin):
		apiErr = newError(http.StatusUnauthorized, "bad_login", "wrong email or password")
	case errors.Is(err, shop.ErrInvalidText):
		apiErr = newError(http.StatusBadRequest, "invalid_text", "the request contains characters that are not allowed")
	case errors.Is(err, context.DeadlineExceeded): // our own time limit
		apiErr = newError(http.StatusServiceUnavailable, "timeout", "this took too long, please try again")
	case errors.Is(err, context.Canceled): // the client has gone, so nobody reads this
		apiErr = newError(statusClientClosed, "client_closed", "client closed the request")
	default:
		apiErr = newError(http.StatusInternalServerError, "internal", "internal error")
	}
	// The client gets apiErr, and we get the details, in the line of this request.
	logging.Add(r.Context(), slog.String("code", apiErr.Code))
	if apiErr.Status >= 500 {
		logging.Add(r.Context(), slog.Any("error", err))
	}
	if err := writeJSON(w, apiErr.Status, apiErr); err != nil {
		logging.Add(r.Context(), slog.Any("send_error", err))
	}
}
