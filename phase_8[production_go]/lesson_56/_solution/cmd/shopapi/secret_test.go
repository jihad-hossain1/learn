package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whatever somebody does with a config, the password doesn't come out.
func TestSecretStaysSecret(t *testing.T) {
	cfg := config{adminPassword: newSecret("s3cret")}
	out := &bytes.Buffer{}
	for _, v := range []any{cfg.adminPassword, &cfg.adminPassword, cfg, &cfg, []secret{cfg.adminPassword}} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			fmt.Fprintf(out, format+"\n", v)
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(data)
		slog.New(slog.NewJSONHandler(out, nil)).Info("x", "v", v)
		slog.New(slog.NewTextHandler(out, nil)).Info("x", "v", v)
	}
	for _, leak := range []string{"s3cret", fmt.Sprintf("%x", "s3cret")} {
		if strings.Contains(out.String(), leak) {
			t.Errorf("%q is in the output:\n%s", leak, out)
		}
	}
	if got := cfg.adminPassword.reveal(); got != "s3cret" {
		t.Errorf("reveal() = %q", got)
	}
}

func TestReadSecret(t *testing.T) {
	file := func(content string) string {
		path := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tests := []struct {
		name string
		env  map[string]string
		want string
		err  string
	}{
		{"nothing", nil, "", ""},
		{"variable", map[string]string{"PW": "abc"}, "abc", ""},
		{"file", map[string]string{"PW_FILE": file("a b c\n")}, "a b c", ""},
		{"spaces belong to the password", map[string]string{"PW_FILE": file(" abc \r\n")}, " abc ", ""},
		{"both", map[string]string{"PW": "abc", "PW_FILE": file("abc")}, "", "not both"},
		{"empty file", map[string]string{"PW_FILE": file("\n")}, "", "is empty"},
		{"no such file", map[string]string{"PW_FILE": "/no/such/file"}, "", "no such file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := readSecret(tt.env, "PW")
			if got.reveal() != tt.want {
				t.Errorf("got %q, want %q", got.reveal(), tt.want)
			}
			if (err != nil) != (tt.err != "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("error = %v, want %q", err, tt.err)
			}
		})
	}
}
