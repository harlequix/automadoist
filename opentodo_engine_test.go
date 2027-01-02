package main

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestOTViewQueryQuotesTheEntryPoint(t *testing.T) {
	tests := []struct{ entry, want string }{
		{"projects", `##"projects" & available`},
		{`a "b" *c\d`, `##"a \"b\" \*c\\d" & available`},
	}
	for _, tt := range tests {
		if got := otViewQuery(tt.entry); got != tt.want {
			t.Errorf("otViewQuery(%q) = %q, want %q", tt.entry, got, tt.want)
		}
	}
}

func TestOTSelectNextKeepsActionableLeaves(t *testing.T) {
	cfg := NextItemsConfig{SkipPrefixes: []string{"*"}, SkipDeadline: "not_overdue", IgnoreLabels: []string{"waiting"}}
	candidates := []otTask{
		{ID: "leaf", Title: "write intro"},
		{ID: "parent", Title: "chapter"},
		{ID: "star", Title: "* done: paper submitted"},
		{ID: "later", Title: "future deadline", Deadline: "2026-12-24"},
		{ID: "due", Title: "deadline today", Deadline: "2026-12-18"},
		{ID: "waits", Title: "on hold", Labels: []string{"waiting"}},
	}
	open := append([]otTask{{ID: "child", Title: "section", ParentID: "parent"}}, candidates...)

	got := otSelectNext(candidates, open, cfg, "2026-12-18")
	var ids []string
	for _, task := range got {
		ids = append(ids, task.ID)
	}
	if !reflect.DeepEqual(ids, []string{"leaf", "due"}) {
		t.Errorf("otSelectNext() = %v, want [leaf due]", ids)
	}
}

func TestOTSelectNextIgnoresDeadlinesWhenDisabled(t *testing.T) {
	cfg := NextItemsConfig{}
	candidates := []otTask{{ID: "later", Title: "x", Deadline: "2099-01-01"}}
	if got := otSelectNext(candidates, candidates, cfg, "2026-12-18"); len(got) != 1 {
		t.Errorf("otSelectNext() = %v, want the task with a future deadline kept", got)
	}
}

func TestOTColorPriorityMapsTodoistColoursOntoSlots(t *testing.T) {
	cfg := map[string]int{"salmon": 4, "grey": 1, "blue": 3, "yellow": 2}
	tests := []struct {
		hex  string
		want int
		ok   bool
	}{
		{"#ef4444", 1, true},
		{"#64748b", 4, true},
		{"#3b82f6", 2, true},
		{"#EAB308", 3, true},
		{"#ec4899", 0, false},
		{"#123456", 0, false},
	}
	for _, tt := range tests {
		got, ok := otColorPriority(tt.hex, cfg)
		if got != tt.want || ok != tt.ok {
			t.Errorf("otColorPriority(%q) = %d, %v, want %d, %v", tt.hex, got, ok, tt.want, tt.ok)
		}
	}
}

func TestOTColorPriorityAcceptsSlotNames(t *testing.T) {
	if got, ok := otColorPriority("#ec4899", map[string]int{"pink": 3}); got != 2 || !ok {
		t.Errorf("otColorPriority(pink slot) = %d, %v, want 2, true", got, ok)
	}
}

func TestOTParseContextReadsGodoistAndImportedComments(t *testing.T) {
	tests := []struct {
		name string
		body string
		want *otContext
	}{
		{"godoist format", `[CONTEXT] {"labels":["home","uni"],"priority":3}`, &otContext{Labels: []string{"home", "uni"}, Priority: 2}},
		{"imported from todoist", "**Sebastian Rust** · 2026-10-01 10:00 UTC\n[CONTEXT] {\"labels\":[\"laptop\"],\"priority\":4}", &otContext{Labels: []string{"laptop"}, Priority: 1}},
		{"no priority", `[CONTEXT] {"labels":[]}`, &otContext{Labels: []string{}, Priority: otDefaultPriority}},
		{"ordinary comment", "remember the milk", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := otParseContext(tt.body)
			if ok != (tt.want != nil) || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("otParseContext() = %+v, %v, want %+v", got, ok, tt.want)
			}
		})
	}
}

func TestOTFormatContextWritesGodoistFormat(t *testing.T) {
	got := otFormatContext([]string{"home"}, 2)
	if got != `[CONTEXT] {"labels":["home"],"priority":3}` {
		t.Errorf("otFormatContext() = %q", got)
	}
	back, ok := otParseContext(got)
	if !ok || back.Priority != 2 || !reflect.DeepEqual(back.Labels, []string{"home"}) {
		t.Errorf("round trip = %+v, %v", back, ok)
	}
}

func seedTree(f *fakeServer) {
	f.lists["labels"] = []map[string]any{
		{"id": "lnext", "name": "next"}, {"id": "luni", "name": "uni"}, {"id": "lhome", "name": "home"},
		{"id": "lwait", "name": "waiting"}, {"id": "lrev", "name": "review"},
	}
	f.lists["projects"] = []map[string]any{
		{"id": "p1", "name": "projects", "parent_id": nil, "color": "#64748b", "description": ""},
		{"id": "p2", "name": "PHD", "parent_id": "p1", "color": "#ef4444", "description": "goal\n[automadoist:tags=uni]"},
		{"id": "p3", "name": "elsewhere", "parent_id": nil, "color": "#ef4444", "description": ""},
	}
}

func task(id, title, project string, priority int, labels ...string) map[string]any {
	if labels == nil {
		labels = []string{}
	}
	return map[string]any{"id": id, "title": title, "project_id": project, "parent_id": nil, "priority": priority, "labels": labels}
}

func labelNames(f *fakeServer, taskID string) []string {
	names := map[string]string{}
	for _, l := range f.lists["labels"] {
		names[l["id"].(string)] = l["name"].(string)
	}
	for _, tk := range f.lists["tasks"] {
		if tk["id"] != taskID {
			continue
		}
		var out []string
		switch ls := tk["labels"].(type) {
		case []string:
			for _, id := range ls {
				out = append(out, names[id])
			}
		case []any:
			for _, id := range ls {
				out = append(out, names[id.(string)])
			}
		}
		sort.Strings(out)
		return out
	}
	return nil
}

func priorityOf(f *fakeServer, taskID string) int {
	for _, tk := range f.lists["tasks"] {
		if tk["id"] == taskID {
			switch p := tk["priority"].(type) {
			case int:
				return p
			case float64:
				return int(p)
			}
		}
	}
	return -1
}

func commentsOf(f *fakeServer, taskID string) []string {
	var out []string
	for _, c := range f.lists["comments"] {
		if c["task_id"] == taskID {
			out = append(out, c["body"].(string))
		}
	}
	return out
}

func TestOTNextItemsLabelsActionableTasksAndPrunesTheRest(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	gains := task("gains", "read paper", "p2", 4)
	loses := task("loses", "old step", "p2", 2, "lnext", "lhome")
	back := task("back", "resumed", "p2", 4)
	parent := task("parent", "chapter", "p2", 4)
	child := task("child", "section", "p2", 4)
	child["parent_id"] = "parent"
	f.lists["tasks"] = []map[string]any{gains, loses, back, parent, child}
	f.lists["comments"] = []map[string]any{{"id": "c1", "task_id": "back", "body": "**Sebastian Rust** · 2026-10-01 10:00 UTC\n[CONTEXT] {\"labels\":[\"home\"],\"priority\":3}"}}
	f.viewHits["*"] = []map[string]any{gains, back, parent}

	cfg := NextItemsConfig{
		EntryPoint: "projects", SkipPrefixes: []string{"*"}, ManagedLabels: []string{"next"},
		IgnoreLabels: []string{"waiting", "review"}, Prune: true,
		ColorPriority: map[string]int{"salmon": 4}, ContextLabels: []string{"uni", "home"},
	}
	if err := otNextItems(c, cfg, "automadoist", "2026-12-18"); err != nil {
		t.Fatal(err)
	}

	if got := labelNames(f, "gains"); !reflect.DeepEqual(got, []string{"next", "uni"}) {
		t.Errorf("gains labels = %v, want [next uni] (project default tags)", got)
	}
	if got := priorityOf(f, "gains"); got != 1 {
		t.Errorf("gains priority = %d, want 1 from the salmon project", got)
	}
	if got := labelNames(f, "loses"); len(got) != 0 {
		t.Errorf("loses labels = %v, want none", got)
	}
	if got := priorityOf(f, "loses"); got != otDefaultPriority {
		t.Errorf("loses priority = %d, want reset to %d", got, otDefaultPriority)
	}
	saved := commentsOf(f, "loses")
	if len(saved) != 1 || !strings.HasPrefix(saved[0], "[CONTEXT] ") || !strings.Contains(saved[0], `"home"`) {
		t.Errorf("loses context comments = %v, want one saving its home label", saved)
	}
	if got := labelNames(f, "back"); !reflect.DeepEqual(got, []string{"home", "next"}) {
		t.Errorf("back labels = %v, want [home next] from its saved context", got)
	}
	if got := priorityOf(f, "back"); got != 2 {
		t.Errorf("back priority = %d, want 2 from its saved context", got)
	}
	if got := commentsOf(f, "back"); len(got) != 0 {
		t.Errorf("back comments = %v, want the context comment deleted", got)
	}
	if got := labelNames(f, "parent"); len(got) != 0 {
		t.Errorf("parent labels = %v, a task with open subtasks must not get next", got)
	}
	for _, r := range f.requests {
		if r.Method == "POST" && r.Path == "/api/v1/views" && r.Body["query"] != `##"projects" & available` {
			t.Errorf("view created with query %v", r.Body["query"])
		}
	}
}

func TestOTNextItemsPruneKeepsLabelsItDoesNotManage(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	f.lists["labels"] = append(f.lists["labels"], map[string]any{"id": "lq1", "name": "q1"})
	loses := task("loses", "old step", "p2", otDefaultPriority, "lnext", "luni", "lwait", "lq1")
	f.lists["tasks"] = []map[string]any{loses}

	cfg := NextItemsConfig{
		EntryPoint: "projects", ManagedLabels: []string{"next"},
		IgnoreLabels: []string{"waiting", "review"}, Prune: true,
		ContextLabels: []string{"uni", "home"},
	}
	if err := otNextItems(c, cfg, "automadoist", "2026-12-18"); err != nil {
		t.Fatal(err)
	}

	if got := labelNames(f, "loses"); !reflect.DeepEqual(got, []string{"q1", "waiting"}) {
		t.Errorf("loses labels = %v, want [q1 waiting]: only next and context labels go", got)
	}
}

func TestOTNextItemsRestoresRenamedContextLabels(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	f.lists["labels"] = append(f.lists["labels"],
		map[string]any{"id": "lathome", "name": "@home"},
		map[string]any{"id": "lerrand", "name": "errand"})
	back := task("back", "resumed", "p2", 4)
	f.lists["tasks"] = []map[string]any{back}
	f.lists["comments"] = []map[string]any{{"id": "c1", "task_id": "back", "body": `[CONTEXT] {"labels":["home","errand"],"priority":3}`}}
	f.viewHits["*"] = []map[string]any{back}

	cfg := NextItemsConfig{
		EntryPoint: "projects", ManagedLabels: []string{"next"},
		ContextLabels: []string{"@uni", "@home"},
	}
	if err := otNextItems(c, cfg, "automadoist", "2026-12-18"); err != nil {
		t.Fatal(err)
	}

	if got := labelNames(f, "back"); !reflect.DeepEqual(got, []string{"@home", "errand", "next"}) {
		t.Errorf("back labels = %v, want [@home errand next]: a saved home comes back as @home", got)
	}
}

type brokenStore struct {
	otStore
	priorityErr error
	labelsErr   error
	commentsErr error
}

func (s brokenStore) Comments(taskID string) ([]otComment, error) {
	if s.commentsErr != nil {
		return nil, s.commentsErr
	}
	return s.otStore.Comments(taskID)
}

func (s brokenStore) SetPriority(taskID string, priority int) error {
	if s.priorityErr != nil {
		return s.priorityErr
	}
	return s.otStore.SetPriority(taskID, priority)
}

func (s brokenStore) SetLabels(taskID string, names []string) error {
	if s.labelsErr != nil {
		return s.labelsErr
	}
	return s.otStore.SetLabels(taskID, names)
}

func TestOTNextItemsFinishesAnInterruptedAddition(t *testing.T) {
	refused := errors.New("refused")
	savedHome := `[CONTEXT] {"labels":["home"],"priority":3}`
	tests := []struct {
		name         string
		context      string
		broken       brokenStore
		wantLabels   []string
		wantPriority int
	}{
		{"new task, priority fails", "", brokenStore{priorityErr: refused}, []string{"next", "uni"}, 1},
		{"new task, labels fail", "", brokenStore{labelsErr: refused}, []string{"next", "uni"}, 1},
		{"saved context, priority fails", savedHome, brokenStore{priorityErr: refused}, []string{"home", "next"}, 2},
		{"saved context, labels fail", savedHome, brokenStore{labelsErr: refused}, []string{"home", "next"}, 2},
		{"saved context, reading it fails", savedHome, brokenStore{commentsErr: refused}, []string{"home", "next"}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c := newFakeServer(t)
			seedTree(f)
			gains := task("gains", "read paper", "p2", 4)
			f.lists["tasks"] = []map[string]any{gains}
			f.viewHits["*"] = []map[string]any{gains}
			if tt.context != "" {
				f.lists["comments"] = []map[string]any{{"id": "c1", "task_id": "gains", "body": tt.context}}
			}
			cfg := NextItemsConfig{
				EntryPoint: "projects", ManagedLabels: []string{"next"},
				ColorPriority: map[string]int{"salmon": 4}, ContextLabels: []string{"uni", "home"},
			}

			tt.broken.otStore = c
			if err := otNextItems(tt.broken, cfg, "automadoist", "2026-12-18"); !errors.Is(err, refused) {
				t.Fatalf("interrupted run error = %v, want %v", err, refused)
			}
			if err := otNextItems(c, cfg, "automadoist", "2026-12-18"); err != nil {
				t.Fatal(err)
			}

			if got := labelNames(f, "gains"); !reflect.DeepEqual(got, tt.wantLabels) {
				t.Errorf("labels after the next run = %v, want %v", got, tt.wantLabels)
			}
			if got := priorityOf(f, "gains"); got != tt.wantPriority {
				t.Errorf("priority after the next run = %d, want %d", got, tt.wantPriority)
			}
			if got := commentsOf(f, "gains"); len(got) != 0 {
				t.Errorf("comments after the next run = %v, want none", got)
			}
		})
	}
}

func TestOTNextItemsWithoutPruneKeepsStaleLabels(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	f.lists["tasks"] = []map[string]any{task("stale", "old", "p2", 4, "lnext")}
	f.viewHits["*"] = []map[string]any{}
	cfg := NextItemsConfig{EntryPoint: "projects", ManagedLabels: []string{"next"}, Prune: false}
	if err := otNextItems(c, cfg, "automadoist", "2026-12-18"); err != nil {
		t.Fatal(err)
	}
	if got := labelNames(f, "stale"); !reflect.DeepEqual(got, []string{"next"}) {
		t.Errorf("stale labels = %v, want next kept with prune off", got)
	}
}

func TestOTNextItemsFailsWithoutEntryPoint(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	cfg := NextItemsConfig{EntryPoint: "missing", ManagedLabels: []string{"next"}}
	if err := otNextItems(c, cfg, "automadoist", "2026-12-18"); err == nil {
		t.Error("expected an error for an unknown entry point")
	}
}

func flowOf(f *fakeServer, taskID string) any {
	for _, tk := range f.lists["tasks"] {
		if tk["id"] == taskID {
			return tk["flow_mode"]
		}
	}
	return nil
}

func TestOTMakeSequentialSwitchesMatchingParents(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	parent := task("parent", "write paper!", "p2", 4)
	parent["flow_mode"] = ""
	step := task("step", "outline", "p2", 4)
	step["parent_id"] = "parent"
	leaf := task("leaf", "lonely!", "p2", 4)
	leaf["flow_mode"] = ""
	done := task("done", "already!", "p2", 4)
	done["flow_mode"] = "sequential"
	doneStep := task("doneStep", "x", "p2", 4)
	doneStep["parent_id"] = "done"
	plain := task("plain", "chapter", "p2", 4)
	plain["flow_mode"] = ""
	plainStep := task("plainStep", "y", "p2", 4)
	plainStep["parent_id"] = "plain"
	f.lists["tasks"] = []map[string]any{parent, step, leaf, done, doneStep, plain, plainStep}

	if err := otMakeSequential(c, `!\s*$`); err != nil {
		t.Fatal(err)
	}
	if got := flowOf(f, "parent"); got != "sequential" {
		t.Errorf("parent flow = %v, want sequential", got)
	}
	var patched []string
	for _, r := range f.writes() {
		patched = append(patched, r.Path)
	}
	if !reflect.DeepEqual(patched, []string{"/api/v1/tasks/parent"}) {
		t.Errorf("writes = %v, want only the matching parent with subtasks", patched)
	}
}

func TestOTMakeSequentialRejectsABadPattern(t *testing.T) {
	_, c := newFakeServer(t)
	if err := otMakeSequential(c, `(`); err == nil {
		t.Error("expected an error for an invalid regex")
	}
}

func TestOTMakeSequentialIsOffWithoutPattern(t *testing.T) {
	f, c := newFakeServer(t)
	if err := otMakeSequential(c, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.requests) != 0 {
		t.Errorf("requests = %+v, want none with an empty pattern", f.requests)
	}
}

func TestOTReviewsLabelsStarTasksInTheTree(t *testing.T) {
	f, c := newFakeServer(t)
	seedTree(f)
	gets := task("gets", "* review PHD", "p2", 4)
	drops := task("drops", "no longer a review", "p2", 4, "lrev")
	outside := task("outside", "* elsewhere", "p3", 4, "lrev")
	f.lists["tasks"] = []map[string]any{gets, drops, outside}
	f.viewHits["*"] = []map[string]any{gets}

	cfg := defaultReviewsConfig(NextItemsConfig{
		EntryPoint: "projects", SkipPrefixes: []string{"*"}, ManagedLabels: []string{"next"},
		IgnoreLabels: []string{"waiting", "review"},
	})
	if err := otReviews(c, cfg, "automadoist", "2026-12-18"); err != nil {
		t.Fatal(err)
	}
	if got := labelNames(f, "gets"); !reflect.DeepEqual(got, []string{"review"}) {
		t.Errorf("gets labels = %v, want [review]", got)
	}
	if got := labelNames(f, "drops"); len(got) != 0 {
		t.Errorf("drops labels = %v, want review removed", got)
	}
	if got := labelNames(f, "outside"); !reflect.DeepEqual(got, []string{"review"}) {
		t.Errorf("outside labels = %v, want untouched outside the entry tree", got)
	}
}
