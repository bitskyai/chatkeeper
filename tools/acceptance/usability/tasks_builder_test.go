//go:build !noslack

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bitskyai/chatkeeper/pkg/pluginapi"
)

func TestBuilderRequiresFreshExecution(t *testing.T) {
	h := &harness{home: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(h.home, "state"), 0700); err != nil {
		t.Fatal(err)
	}
	marker := time.Now()
	for _, age := range []time.Duration{-time.Minute, 0, time.Second} {
		data, _ := json.Marshal(map[string]time.Time{"ran_at": marker.Add(age)})
		cache, _ := json.Marshal(struct{ Records []pluginapi.FactRecord }{[]pluginapi.FactRecord{{Workspace: "~steps:fixture", Data: data}}})
		if err := os.WriteFile(filepath.Join(h.home, "state", "snapshots.json"), cache, 0600); err != nil {
			t.Fatal(err)
		}
		if got := h.builderRunAfter(marker); got != (age > 0) {
			t.Fatalf("execution offset %s: fresh=%v", age, got)
		}
	}
}
