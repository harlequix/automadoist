package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

type request struct {
	Method string
	Path   string
	Body   map[string]any
}

type fakeServer struct {
	t        *testing.T
	mu       sync.Mutex
	token    string
	lists    map[string][]map[string]any
	viewHits map[string][]map[string]any
	requests []request
	nextID   int
}

func newFakeServer(t *testing.T) (*fakeServer, *otClient) {
	f := &fakeServer{t: t, token: "secret", lists: map[string][]map[string]any{}, viewHits: map[string][]map[string]any{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, newOTClient(srv.URL, "secret")
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("bad JSON body for %s %s: %v", r.Method, r.URL.Path, err)
		}
	}
	f.requests = append(f.requests, request{r.Method, r.URL.Path, body})
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/")
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && len(parts) == 1:
		_ = json.NewEncoder(w).Encode(map[string]any{parts[0]: f.lists[parts[0]]})
	case r.Method == http.MethodGet && parts[0] == "views" && len(parts) == 3:
		hits, ok := f.viewHits[parts[1]]
		if !ok {
			hits = f.viewHits["*"]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tasks": hits, "warnings": []string{}})
	case r.Method == http.MethodGet && parts[0] == "tasks" && parts[2] == "comments":
		var out []map[string]any
		for _, c := range f.lists["comments"] {
			if c["task_id"] == parts[1] {
				out = append(out, c)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"comments": out})
	case r.Method == http.MethodPost:
		f.nextID++
		obj := map[string]any{"id": "new" + string(rune('0'+f.nextID))}
		for k, v := range body {
			obj[k] = v
		}
		coll := parts[0]
		if coll == "tasks" && len(parts) == 3 {
			coll = "comments"
			obj["task_id"] = parts[1]
		}
		f.lists[coll] = append(f.lists[coll], obj)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(obj)
	case r.Method == http.MethodPatch:
		for _, obj := range f.lists[parts[0]] {
			if obj["id"] == parts[1] {
				for k, v := range body {
					obj[k] = v
				}
				_ = json.NewEncoder(w).Encode(obj)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodDelete:
		list := f.lists[parts[0]]
		for i, obj := range list {
			if obj["id"] == parts[1] {
				f.lists[parts[0]] = append(list[:i], list[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeServer) writes() []request {
	var out []request
	for _, r := range f.requests {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

func TestOpenTasksMapsLabelIDsToNamesAndSkipsClosedTasks(t *testing.T) {
	f, c := newFakeServer(t)
	f.lists["labels"] = []map[string]any{{"id": "l1", "name": "next"}, {"id": "l2", "name": "uni"}}
	f.lists["tasks"] = []map[string]any{
		{"id": "t1", "title": "open", "project_id": "p1", "parent_id": nil, "priority": 2, "labels": []string{"l1", "l2"}, "deadline": "2026-12-24", "completed_at": nil, "deleted_at": nil},
		{"id": "t2", "title": "done", "project_id": "p1", "labels": []string{}, "completed_at": 1700000000000, "deleted_at": nil},
		{"id": "t3", "title": "trashed", "project_id": "p1", "labels": []string{}, "completed_at": nil, "deleted_at": 1700000000000},
	}

	got, err := c.OpenTasks()
	if err != nil {
		t.Fatal(err)
	}
	want := []otTask{{ID: "t1", Title: "open", ProjectID: "p1", Priority: 2, Labels: []string{"next", "uni"}, Deadline: "2026-12-24"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("OpenTasks() = %+v, want %+v", got, want)
	}
}

func TestOpenTasksReadsFlowModeAndSetFlowModePatchesIt(t *testing.T) {
	f, c := newFakeServer(t)
	f.lists["labels"] = []map[string]any{}
	f.lists["tasks"] = []map[string]any{{"id": "t1", "title": "steps!", "labels": []string{}, "flow_mode": "sequential"}}
	got, err := c.OpenTasks()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].FlowMode != "sequential" {
		t.Fatalf("OpenTasks() = %+v, want flow mode sequential", got)
	}
	if err := c.SetFlowMode("t1", "parallel"); err != nil {
		t.Fatal(err)
	}
	w := f.writes()
	if len(w) != 1 || w[0].Method != "PATCH" || w[0].Path != "/api/v1/tasks/t1" || w[0].Body["flow_mode"] != "parallel" {
		t.Errorf("writes = %+v, want one PATCH of flow_mode", w)
	}
}

func TestSetLabelsSendsLabelIDsAndCreatesMissingLabels(t *testing.T) {
	f, c := newFakeServer(t)
	f.lists["labels"] = []map[string]any{{"id": "l1", "name": "next"}}
	f.lists["tasks"] = []map[string]any{{"id": "t1", "title": "x", "labels": []string{}}}

	if err := c.SetLabels("t1", []string{"next", "homelab"}); err != nil {
		t.Fatal(err)
	}
	w := f.writes()
	if len(w) != 2 || w[0].Method != "POST" || w[0].Path != "/api/v1/labels" || w[0].Body["name"] != "homelab" {
		t.Fatalf("expected the missing label to be created first, got %+v", w)
	}
	if w[1].Method != "PATCH" || w[1].Path != "/api/v1/tasks/t1" {
		t.Fatalf("expected a PATCH of the task, got %+v", w[1])
	}
	ids := toStrings(w[1].Body["labels"])
	sort.Strings(ids)
	if !reflect.DeepEqual(ids, []string{"l1", "new1"}) {
		t.Errorf("PATCH labels = %v, want label ids [l1 new1]", ids)
	}
}

func TestViewTasksCreatesTheViewOnceAndReadsItsTasks(t *testing.T) {
	f, c := newFakeServer(t)
	f.lists["labels"] = []map[string]any{}
	f.viewHits["new1"] = []map[string]any{{"id": "t9", "title": "step", "project_id": "p1", "labels": []string{}, "priority": 4}}

	got, err := c.ViewTasks("automadoist", `##"projects" & available`)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "t9" {
		t.Fatalf("ViewTasks() = %+v, want the view's one task t9", got)
	}
	if _, err := c.ViewTasks("automadoist", `##"projects" & available`); err != nil {
		t.Fatal(err)
	}
	var creates []request
	for _, r := range f.writes() {
		if r.Path == "/api/v1/views" {
			creates = append(creates, r)
		}
	}
	if len(creates) != 1 || creates[0].Body["query"] != `##"projects" & available` || creates[0].Body["name"] != "automadoist" {
		t.Errorf("expected exactly one view creation with name and query, got %+v", creates)
	}
}

func TestViewTasksRewritesAChangedQuery(t *testing.T) {
	f, c := newFakeServer(t)
	f.lists["labels"] = []map[string]any{}
	f.lists["views"] = []map[string]any{{"id": "v1", "name": "automadoist", "query": "old"}}

	if _, err := c.ViewTasks("automadoist", "new"); err != nil {
		t.Fatal(err)
	}
	w := f.writes()
	if len(w) != 1 || w[0].Method != "PATCH" || w[0].Path != "/api/v1/views/v1" || w[0].Body["query"] != "new" {
		t.Errorf("expected one PATCH of the view's query, got %+v", w)
	}
}

func TestCommentsRoundTrip(t *testing.T) {
	f, c := newFakeServer(t)
	if err := c.CreateComment("t1", "hello"); err != nil {
		t.Fatal(err)
	}
	got, err := c.Comments("t1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Body != "hello" {
		t.Fatalf("Comments() = %+v, want one comment hello", got)
	}
	if err := c.UpdateComment(got[0].ID, "bye"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteComment(got[0].ID); err != nil {
		t.Fatal(err)
	}
	w := f.writes()
	if len(w) != 3 || w[1].Method != "PATCH" || w[1].Path != "/api/v1/comments/"+got[0].ID || w[1].Body["body"] != "bye" || w[2].Method != "DELETE" {
		t.Errorf("unexpected writes %+v", w)
	}
}

func TestProjectsReadsTreeFields(t *testing.T) {
	f, c := newFakeServer(t)
	f.lists["projects"] = []map[string]any{
		{"id": "p1", "name": "projects", "parent_id": nil, "color": "#ef4444", "description": "", "position": 1000.0, "deleted_at": nil},
		{"id": "p2", "name": "PHD", "parent_id": "p1", "color": "#ef4444", "description": "[automadoist:tags=uni]", "position": 2000.0, "deleted_at": nil},
		{"id": "p3", "name": "gone", "parent_id": nil, "deleted_at": 1700000000000},
	}
	got, err := c.Projects()
	if err != nil {
		t.Fatal(err)
	}
	want := []otProject{
		{ID: "p1", Name: "projects", Color: "#ef4444", Position: 1000},
		{ID: "p2", Name: "PHD", ParentID: "p1", Color: "#ef4444", Description: "[automadoist:tags=uni]", Position: 2000},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Projects() = %+v, want %+v", got, want)
	}
}

func TestRequestsCarryTheToken(t *testing.T) {
	f, c := newFakeServer(t)
	f.token = "other"
	if _, err := c.Projects(); err == nil {
		t.Error("expected an error for a refused token")
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}
