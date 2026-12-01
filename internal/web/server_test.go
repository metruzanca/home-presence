package web

import (
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"home-presence/internal/config"
	"home-presence/internal/store"
)

func TestTemplatesParse(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := &config.Config{Location: time.UTC}
	if _, err := New(st, nil, nil, cfg, slog.Default()); err != nil {
		t.Fatal(err)
	}
}
