package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const otDefaultPriority = 4

type otTask struct {
	ID        string
	Title     string
	ProjectID string
	ParentID  string
	Priority  int
	Labels    []string
	Deadline  string
	FlowMode  string
}

type otProject struct {
	ID          string
	Name        string
	ParentID    string
	Color       string
	Description string
	Position    float64
}

type otComment struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

type otAPITask struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	ProjectID   *string  `json:"project_id"`
	ParentID    *string  `json:"parent_id"`
	Priority    int      `json:"priority"`
	Labels      []string `json:"labels"`
	Deadline    *string  `json:"deadline"`
	FlowMode    string   `json:"flow_mode"`
	CompletedAt *int64   `json:"completed_at"`
	DeletedAt   *int64   `json:"deleted_at"`
}

type otAPIProject struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	ParentID    *string `json:"parent_id"`
	Color       string  `json:"color"`
	Description string  `json:"description"`
	Position    float64 `json:"position"`
	DeletedAt   *int64  `json:"deleted_at"`
}

type otAPINamed struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Query     string `json:"query"`
	DeletedAt *int64 `json:"deleted_at"`
}

type otClient struct {
	base  string
	token string
	http  *http.Client
	sleep func(time.Duration)

	mu          sync.Mutex
	labelByID   map[string]string
	labelByName map[string]string
}

func newOTClient(base, token string) *otClient {
	return &otClient{
		base:  strings.TrimRight(base, "/"),
		token: token,
		http:  &http.Client{Timeout: 30 * time.Second},
		sleep: time.Sleep,
	}
}

const (
	otAttempts     = 3
	otMaxRetryWait = 2 * time.Minute
)

type otRetryable struct {
	error
	after time.Duration
}

func (c *otClient) do(method, path string, in, out any) error {
	var raw []byte
	if in != nil {
		var err error
		if raw, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for attempt := 1; ; attempt++ {
		err := c.send(method, path, raw, out)
		var retry otRetryable
		if !errors.As(err, &retry) {
			return err
		}
		if attempt == otAttempts {
			return retry.error
		}
		wait := retry.after
		if wait == 0 {
			wait = time.Second << (attempt - 1)
		}
		logger.Warn("Retrying", "request", method+" "+path, "wait", wait, "error", retry.error)
		c.sleep(wait)
	}
}

func (c *otClient) send(method, path string, raw []byte, out any) error {
	var body io.Reader
	if raw != nil {
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+"/api/v1/"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if raw != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	repeatable := method != http.MethodPost
	resp, err := c.http.Do(req)
	if err != nil {
		if repeatable {
			return otRetryable{error: err}
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		err := fmt.Errorf("%s %s: %s %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			if after := time.Duration(seconds) * time.Second; after <= otMaxRetryWait {
				return otRetryable{error: err, after: after}
			}
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			if repeatable {
				return otRetryable{error: err}
			}
		}
		return err
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *otClient) loadLabels() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.labelByID != nil {
		return nil
	}
	var resp struct {
		Labels []otAPINamed `json:"labels"`
	}
	if err := c.do(http.MethodGet, "labels", nil, &resp); err != nil {
		return err
	}
	c.labelByID = map[string]string{}
	c.labelByName = map[string]string{}
	for _, l := range resp.Labels {
		if l.DeletedAt != nil {
			continue
		}
		c.labelByID[l.ID] = l.Name
		c.labelByName[strings.ToLower(l.Name)] = l.ID
	}
	return nil
}

func (c *otClient) labelID(name string) (string, error) {
	if err := c.loadLabels(); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if id, ok := c.labelByName[strings.ToLower(name)]; ok {
		return id, nil
	}
	var created otAPINamed
	if err := c.do(http.MethodPost, "labels", map[string]any{"name": name}, &created); err != nil {
		return "", err
	}
	c.labelByID[created.ID] = name
	c.labelByName[strings.ToLower(name)] = created.ID
	return created.ID, nil
}

func (c *otClient) toTasks(in []otAPITask) ([]otTask, error) {
	if err := c.loadLabels(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []otTask{}
	for _, a := range in {
		if a.CompletedAt != nil || a.DeletedAt != nil {
			continue
		}
		t := otTask{ID: a.ID, Title: a.Title, Priority: a.Priority, Labels: []string{}, FlowMode: a.FlowMode}
		if a.ProjectID != nil {
			t.ProjectID = *a.ProjectID
		}
		if a.ParentID != nil {
			t.ParentID = *a.ParentID
		}
		if a.Deadline != nil {
			t.Deadline = *a.Deadline
		}
		for _, id := range a.Labels {
			if name, ok := c.labelByID[id]; ok {
				t.Labels = append(t.Labels, name)
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func (c *otClient) OpenTasks() ([]otTask, error) {
	var resp struct {
		Tasks []otAPITask `json:"tasks"`
	}
	if err := c.do(http.MethodGet, "tasks", nil, &resp); err != nil {
		return nil, err
	}
	return c.toTasks(resp.Tasks)
}

func (c *otClient) Projects() ([]otProject, error) {
	var resp struct {
		Projects []otAPIProject `json:"projects"`
	}
	if err := c.do(http.MethodGet, "projects", nil, &resp); err != nil {
		return nil, err
	}
	out := []otProject{}
	for _, a := range resp.Projects {
		if a.DeletedAt != nil {
			continue
		}
		p := otProject{ID: a.ID, Name: a.Name, Color: a.Color, Description: a.Description, Position: a.Position}
		if a.ParentID != nil {
			p.ParentID = *a.ParentID
		}
		out = append(out, p)
	}
	return out, nil
}

// ViewTasks reads the saved view called name, creating it or fixing its query first.
func (c *otClient) ViewTasks(name, query string) ([]otTask, error) {
	var views struct {
		Views []otAPINamed `json:"views"`
	}
	if err := c.do(http.MethodGet, "views", nil, &views); err != nil {
		return nil, err
	}
	id := ""
	for _, v := range views.Views {
		if v.DeletedAt == nil && v.Name == name {
			id = v.ID
			if v.Query != query {
				if err := c.do(http.MethodPatch, "views/"+id, map[string]any{"query": query}, nil); err != nil {
					return nil, err
				}
			}
			break
		}
	}
	if id == "" {
		var created otAPINamed
		if err := c.do(http.MethodPost, "views", map[string]any{"name": name, "query": query, "kind": "list"}, &created); err != nil {
			return nil, err
		}
		id = created.ID
	}
	var resp struct {
		Tasks []otAPITask `json:"tasks"`
	}
	if err := c.do(http.MethodGet, "views/"+id+"/tasks", nil, &resp); err != nil {
		return nil, err
	}
	return c.toTasks(resp.Tasks)
}

func (c *otClient) SetLabels(taskID string, names []string) error {
	ids := []string{}
	for _, n := range names {
		id, err := c.labelID(n)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	return c.do(http.MethodPatch, "tasks/"+taskID, map[string]any{"labels": ids}, nil)
}

func (c *otClient) SetFlowMode(taskID, mode string) error {
	return c.do(http.MethodPatch, "tasks/"+taskID, map[string]any{"flow_mode": mode}, nil)
}

func (c *otClient) SetPriority(taskID string, priority int) error {
	return c.do(http.MethodPatch, "tasks/"+taskID, map[string]any{"priority": priority}, nil)
}

func (c *otClient) Comments(taskID string) ([]otComment, error) {
	var resp struct {
		Comments []otComment `json:"comments"`
	}
	if err := c.do(http.MethodGet, "tasks/"+taskID+"/comments", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Comments, nil
}

func (c *otClient) CreateComment(taskID, body string) error {
	return c.do(http.MethodPost, "tasks/"+taskID+"/comments", map[string]any{"body": body}, nil)
}

func (c *otClient) UpdateComment(id, body string) error {
	return c.do(http.MethodPatch, "comments/"+id, map[string]any{"body": body}, nil)
}

func (c *otClient) DeleteComment(id string) error {
	return c.do(http.MethodDelete, "comments/"+id, nil, nil)
}

func (c *otClient) SetProjectDescription(id, description string) error {
	return c.do(http.MethodPatch, "projects/"+id, map[string]any{"description": description}, nil)
}
