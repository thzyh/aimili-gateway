package app

import (
	"context"
	"encoding/json"
	"github.com/thzyh/aimili-gateway/internal/httpapi"
	"github.com/thzyh/aimili-gateway/internal/updatetxn"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectCheckDoesNotInstallAndRestoresProgress(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"requests", "results", "progress"} {
		if err := os.Mkdir(filepath.Join(root, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	m := &projectUpdateManager{root: root, client: &updatetxn.Client{RequestDir: filepath.Join(root, "requests"), ResultDir: filepath.Join(root, "results")}}
	ctx := context.Background()
	id := strings.Repeat("a", 64)
	result, err := m.Submit(ctx, httpapi.UpdateRequest{RunID: id, Kind: "project", Action: "check"})
	if err != nil || result.Action != "check" {
		t.Fatalf("%+v %v", result, err)
	}
	summary, _ := m.List(ctx)
	if summary.ActiveRunID != id {
		t.Fatal("active transaction missing")
	}
	write := func(path string, value any) {
		t.Helper()
		b, _ := json.Marshal(value)
		if err := os.WriteFile(filepath.Join(root, path), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("progress/"+id+".json", httpapi.UpdateResult{RunID: id, Kind: "project", Action: "check", State: "downloading", Phase: "discover", Percent: 2})
	progress, err := m.Get(ctx, id)
	if err != nil || progress.Phase != "discover" {
		t.Fatalf("%+v %v", progress, err)
	}
	write("results/"+id+".json", updatetxn.Result{RunID: id, Kind: updatetxn.KindProject, State: updatetxn.StateSuccess})
	final, err := m.Get(ctx, id)
	if err != nil || final.State != "success" || final.Action != "check" {
		t.Fatalf("%+v %v", final, err)
	}
	if _, err = m.Submit(ctx, httpapi.UpdateRequest{RunID: strings.Repeat("b", 64), Kind: "project", Action: "apply", Version: "v0.2.12-vps"}); err != httpapi.ErrUpdatesDisabled {
		t.Fatal("unsigned/expired catalog permitted install")
	}
	write("catalog.json", updateCatalog{Capability: true, ExpiresAt: time.Now().Add(time.Hour), Available: []httpapi.UpdateVersion{{Kind: "project", Version: "v0.2.12-vps", Compatible: true}}})
	if _, err = m.Submit(ctx, httpapi.UpdateRequest{RunID: strings.Repeat("b", 64), Kind: "project", Action: "apply", Version: "v0.2.12-vps"}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectCatalogEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		catalog      *updateCatalog
	}{
		{"missing", "not_checked", nil},
		{"old-worker", "", &updateCatalog{Capability: true, ExpiresAt: time.Now().Add(time.Hour)}},
		{"fresh-empty", "ready", &updateCatalog{Capability: true, Status: "ready", Latest: "v0.2.31-vps", ExpiresAt: time.Now().Add(time.Hour)}},
		{"expired", "stale", &updateCatalog{Capability: true, Status: "ready", Latest: "v0.2.31-vps", ExpiresAt: time.Now().Add(-time.Hour), Available: []httpapi.UpdateVersion{{Kind: "project", Version: "v0.2.31-vps", Compatible: true}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.catalog != nil {
				b, _ := json.Marshal(tc.catalog)
				if err := os.WriteFile(filepath.Join(root, "catalog.json"), b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			m := &projectUpdateManager{root: root, client: &updatetxn.Client{RequestDir: filepath.Join(root, "requests"), ResultDir: filepath.Join(root, "results")}}
			summary, err := m.List(context.Background())
			if err != nil || summary.CatalogStatus != tc.status || len(summary.Available) != 0 {
				t.Fatalf("%+v %v", summary, err)
			}
			if tc.catalog != nil && summary.CatalogLatest != tc.catalog.Latest {
				t.Fatal("verified release identity lost")
			}
		})
	}
}

func TestProjectCatalogFiltersAlreadyInstalledVersion(t *testing.T) {
	root := t.TempDir()
	currentBytes, _ := json.Marshal(map[string]string{"version": "v0.2.48-vps"})
	if err := os.WriteFile(filepath.Join(root, "current.json"), currentBytes, 0600); err != nil {
		t.Fatal(err)
	}
	catalogBytes, _ := json.Marshal(updateCatalog{
		Capability: true,
		Status:     "ready",
		Latest:     "v0.2.48-vps",
		ExpiresAt:  time.Now().Add(time.Hour),
		Available: []httpapi.UpdateVersion{
			{Kind: "project", Version: "v0.2.48-vps", Compatible: true},
			{Kind: "project", Version: "v0.2.49-vps", Compatible: true},
		},
	})
	if err := os.WriteFile(filepath.Join(root, "catalog.json"), catalogBytes, 0600); err != nil {
		t.Fatal(err)
	}
	m := &projectUpdateManager{root: root, client: &updatetxn.Client{RequestDir: filepath.Join(root, "requests"), ResultDir: filepath.Join(root, "results")}}
	summary, err := m.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if summary.CurrentGateway != "v0.2.48-vps" || len(summary.Available) != 1 || summary.Available[0].Version != "v0.2.49-vps" {
		t.Fatalf("expected installed version to be filtered out, got %+v", summary)
	}
}
