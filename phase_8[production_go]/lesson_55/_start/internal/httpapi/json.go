package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"reflect"
	"strings"
)

const maxBody = 64 << 10 // 64 KiB is plenty for a product

// readJSON decodes the request body into a T, strictly. Every error it
// returns is an *APIError that tells the client what to fix.
func readJSON[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		return v, newError(http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Content-Type must be application/json")
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, decodeError(err)
	}
	// There must be nothing after the first value.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return v, decodeError(err)
		}
		return v, newError(http.StatusBadRequest, "invalid_json", "the body must contain one JSON object")
	}
	return v, nil
}

// decodeError translates the decoder's errors for the client.
func decodeError(err error) error {
	var (
		syntaxErr *json.SyntaxError
		typeErr   *json.UnmarshalTypeError
		tooLarge  *http.MaxBytesError
	)
	switch {
	case errors.Is(err, io.EOF):
		return newError(http.StatusBadRequest, "invalid_json", "the body is empty")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return newError(http.StatusBadRequest, "invalid_json", "the JSON ends too early")
	case errors.As(err, &syntaxErr):
		return newError(http.StatusBadRequest, "invalid_json",
			fmt.Sprintf("invalid JSON at character %d", syntaxErr.Offset))
	case errors.As(err, &tooLarge):
		return newError(http.StatusRequestEntityTooLarge, "too_large",
			fmt.Sprintf("the body must not be larger than %d bytes", tooLarge.Limit))
	case errors.As(err, &typeErr) && typeErr.Field != "":
		return invalid(map[string]string{typeErr.Field: "must be " + typeName(typeErr.Type)})
	}
	// encoding/json has no error type for unknown fields, only this text.
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return invalid(map[string]string{strings.Trim(name, `"`): "unknown field"})
	}
	return newError(http.StatusBadRequest, "invalid_json", "the body must contain one JSON object")
}

// typeName avoids showing Go type names to clients.
func typeName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Int, reflect.Int64:
		return "a whole number"
	case reflect.Float64:
		return "a number"
	case reflect.String:
		return "text"
	case reflect.Bool:
		return "true or false"
	}
	return "a different type"
}

// writeJSON encodes v BEFORE sending anything, so that an encoding error can
// still become a 500.
func writeJSON(w http.ResponseWriter, status int, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode response: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(append(data, '\n')); err != nil {
		log.Println("send response:", err) // the client has probably gone
	}
	return nil
}
