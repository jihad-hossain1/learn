package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// secret is a text that doesn't get into logs by accident. The text is behind
// a pointer, because fmt also looks into private fields, without asking String.
type secret struct{ text *string }

func newSecret(text string) secret { return secret{&text} }

// reveal is the only way to the text. Search for it to see who uses secrets.
func (s secret) reveal() string {
	if s.text == nil {
		return ""
	}
	return *s.text
}

func (s secret) isSet() bool { return s.reveal() != "" }

func (s secret) String() string {
	if s.isSet() {
		return "[set]"
	}
	return "[not set]"
}

func (s secret) GoString() string             { return s.String() } // for %#v
func (s secret) LogValue() slog.Value         { return slog.StringValue(s.String()) }
func (s secret) MarshalText() ([]byte, error) { return []byte(s.String()), nil } // for JSON

// readSecret takes the value of the variable name, or the content of the file
// that name_FILE points to.
func readSecret(env map[string]string, name string) (s secret, source string, err error) {
	value, path := env[name], env[name+"_FILE"]
	switch {
	case value != "" && path != "":
		return secret{}, "", fmt.Errorf("set %s or %s_FILE, not both", name, name)
	case value != "":
		return newSecret(value), "environment", nil
	case path == "":
		return secret{}, "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return secret{}, "", fmt.Errorf("%s_FILE: %w", name, err)
	}
	value = strings.TrimRight(string(data), "\r\n") // editors like to add one
	if value == "" {
		return secret{}, "", errors.New(name + "_FILE: " + path + " is empty")
	}
	return newSecret(value), "file " + path, nil
}
