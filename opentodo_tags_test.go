package main

import (
	"reflect"
	"testing"
)

func TestOTSortProjectsWalksTheTreeByPosition(t *testing.T) {
	projects := []otProject{
		{ID: "b", Name: "second", Position: 2000},
		{ID: "a1", Name: "child", ParentID: "a", Position: 1000},
		{ID: "a", Name: "first", Position: 1000},
		{ID: "o", Name: "orphan", ParentID: "missing", Position: 3000},
	}
	var names []string
	for _, p := range otSortProjects(projects) {
		names = append(names, p.Name)
	}
	if !reflect.DeepEqual(names, []string{"first", "child", "second", "orphan"}) {
		t.Errorf("otSortProjects() = %v", names)
	}
}

func TestDryRunReadsButNeverWrites(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	gains := task("gains", "read paper", "p2", 4)
	f.lists["tasks"] = []map[string]any{gains, task("loses", "old", "p2", 2, "lnext", "lhome")}
	f.viewHits["*"] = []map[string]any{gains}
	cfg := NextItemsConfig{EntryPoint: "projects", ManagedLabels: []string{"next"}, Prune: true,
		ColorPriority: map[string]int{"salmon": 4}, ContextLabels: []string{"home"}}

	if err := otNextItems(otDryRun{otStore: c}, cfg, "automadoist", "2026-12-18"); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.writes() {
		if r.Path != "/api/v1/views" {
			t.Errorf("dry run wrote %s %s %v", r.Method, r.Path, r.Body)
		}
	}
	if got := labelNames(f, "loses"); len(got) != 2 {
		t.Errorf("loses labels = %v, want unchanged", got)
	}
}

func TestDryRunNeverSwitchesFlow(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	parent := task("parent", "steps!", "p2", 4)
	step := task("step", "one", "p2", 4)
	step["parent_id"] = "parent"
	f.lists["tasks"] = []map[string]any{parent, step}
	if err := otMakeSequential(otDryRun{otStore: c}, `!\s*$`); err != nil {
		t.Fatal(err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Errorf("dry run wrote %+v", w)
	}
}

func TestVerifyTarget(t *testing.T) {
	base := defaultConfig
	base.Token = "x"
	tests := []struct {
		name    string
		mutate  func(*config)
		wantErr bool
	}{
		{"todoist by default", func(c *config) {}, false},
		{"opentodo with url", func(c *config) { c.Target = "opentodo"; c.OpenTodo.URL = "https://todo.example" }, false},
		{"opentodo without url", func(c *config) { c.Target = "opentodo" }, true},
		{"unknown target", func(c *config) { c.Target = "ticktick" }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base
			tt.mutate(&c)
			if err := c.Verify(); (err != nil) != tt.wantErr {
				t.Errorf("Verify() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
