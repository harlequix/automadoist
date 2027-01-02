package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

type OpenTodoConfig struct {
	URL               string `koanf:"url"`
	View              string `koanf:"view"`
	SequentialPattern string `koanf:"sequential_pattern"`
}

type otStore interface {
	OpenTasks() ([]otTask, error)
	Projects() ([]otProject, error)
	ViewTasks(name, query string) ([]otTask, error)
	SetLabels(taskID string, names []string) error
	SetPriority(taskID string, priority int) error
	SetFlowMode(taskID, mode string) error
	Comments(taskID string) ([]otComment, error)
	CreateComment(taskID, body string) error
	UpdateComment(id, body string) error
	DeleteComment(id string) error
	SetProjectDescription(id, description string) error
}

type otContext struct {
	Labels   []string
	Priority int
}

var otSlots = map[string]string{
	"red": "#ef4444", "orange": "#f97316", "yellow": "#eab308", "lime": "#84cc16",
	"green": "#22c55e", "teal": "#14b8a6", "cyan": "#06b6d4", "blue": "#3b82f6",
	"indigo": "#6366f1", "violet": "#8b5cf6", "pink": "#ec4899", "slate": "#64748b",
}

// otTodoistSlots is where the migration put each Todoist colour.
var otTodoistSlots = map[string]string{
	"salmon": "red", "red": "lime", "orange": "orange", "yellow": "yellow",
	"olive_green": "green", "lime_green": "green", "green": "green", "mint_green": "teal",
	"teal": "cyan", "sky_blue": "cyan", "light_blue": "blue", "blue": "blue",
	"grape": "indigo", "violet": "indigo", "lavender": "violet", "magenta": "pink",
	"berry_red": "pink", "charcoal": "slate", "grey": "slate", "taupe": "slate",
}

func otTodoistToPriority(p int) int {
	if p < 1 || p > 4 {
		return otDefaultPriority
	}
	return 5 - p
}

func otViewQuery(entryPoint string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `*`, `\*`).Replace(entryPoint)
	return `##"` + escaped + `" & available`
}

func otSelectNext(candidates, open []otTask, cfg NextItemsConfig, today string) []otTask {
	hasOpenChild := map[string]bool{}
	for _, t := range open {
		if t.ParentID != "" {
			hasOpenChild[t.ParentID] = true
		}
	}
	ignore := toSet(cfg.IgnoreLabels)
	out := []otTask{}
	for _, t := range candidates {
		if hasOpenChild[t.ID] || hasPrefix(t.Title, cfg.SkipPrefixes) {
			continue
		}
		if cfg.SkipDeadline == "not_overdue" && t.Deadline != "" && t.Deadline > today {
			continue
		}
		ignored := false
		for _, l := range t.Labels {
			if ignore[l] {
				ignored = true
			}
		}
		if !ignored {
			out = append(out, t)
		}
	}
	return out
}

func otColorPriority(hex string, colorPriority map[string]int) (int, bool) {
	hex = strings.ToLower(hex)
	keys := make([]string, 0, len(colorPriority))
	for k := range colorPriority {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		slot := k
		if s, ok := otTodoistSlots[k]; ok {
			slot = s
		}
		target := strings.ToLower(k)
		if h, ok := otSlots[slot]; ok {
			target = h
		}
		if target == hex {
			return otTodoistToPriority(colorPriority[k]), true
		}
	}
	return 0, false
}

func otParseContext(body string) (*otContext, bool) {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, contextPrefixGodoist) {
			continue
		}
		var raw struct {
			Labels   []string `json:"labels"`
			Priority *int     `json:"priority"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, contextPrefixGodoist))), &raw); err != nil {
			continue
		}
		ctx := &otContext{Labels: raw.Labels, Priority: otDefaultPriority}
		if ctx.Labels == nil {
			ctx.Labels = []string{}
		}
		if raw.Priority != nil {
			ctx.Priority = otTodoistToPriority(*raw.Priority)
		}
		return ctx, true
	}
	return nil, false
}

const contextPrefixGodoist = "[CONTEXT]"

func otFormatContext(labels []string, priority int) string {
	if labels == nil {
		labels = []string{}
	}
	raw, _ := json.Marshal(struct {
		Labels   []string `json:"labels"`
		Priority int      `json:"priority"`
	}{labels, otTodoistToPriority(priority)})
	return contextPrefixGodoist + " " + string(raw)
}

func otEntryTree(projects []otProject, entryPoint string) ([]otProject, error) {
	var roots []otProject
	children := map[string][]otProject{}
	for _, p := range projects {
		if p.Name == entryPoint {
			roots = append(roots, p)
		}
		children[p.ParentID] = append(children[p.ParentID], p)
	}
	if len(roots) != 1 {
		return nil, fmt.Errorf("entry point %q: found %d projects with that name, want 1", entryPoint, len(roots))
	}
	tree := []otProject{}
	var walk func(p otProject)
	walk = func(p otProject) {
		tree = append(tree, p)
		for _, c := range children[p.ID] {
			walk(c)
		}
	}
	walk(roots[0])
	return tree, nil
}

func otSortedLabels(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for l := range set {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

type otErrors struct {
	mu   sync.Mutex
	errs []error
}

func (e *otErrors) add(err error, what string, t otTask) {
	if err == nil {
		return
	}
	logger.Error("Failed to "+what, "task", t.Title, "error", err)
	e.mu.Lock()
	e.errs = append(e.errs, fmt.Errorf("%s %q: %w", what, t.Title, err))
	e.mu.Unlock()
}

func (e *otErrors) err() error {
	return errors.Join(e.errs...)
}

func otFindContext(s otStore, taskID string) (*otComment, *otContext, error) {
	comments, err := s.Comments(taskID)
	if err != nil {
		return nil, nil, err
	}
	for i := range comments {
		if ctx, ok := otParseContext(comments[i].Body); ok {
			return &comments[i], ctx, nil
		}
	}
	return nil, nil, nil
}

func otMakeSequential(s otStore, pattern string) error {
	if pattern == "" {
		return nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return fmt.Errorf("opentodo.sequential_pattern: %w", err)
	}
	open, err := s.OpenTasks()
	if err != nil {
		return err
	}
	hasOpenChild := map[string]bool{}
	for _, t := range open {
		if t.ParentID != "" {
			hasOpenChild[t.ParentID] = true
		}
	}
	errs := &otErrors{}
	for _, t := range open {
		if hasOpenChild[t.ID] && t.FlowMode != "sequential" && re.MatchString(t.Title) {
			logger.Info("Switching to one at a time", "task", t.Title)
			errs.add(s.SetFlowMode(t.ID, "sequential"), "set flow", t)
		}
	}
	return errs.err()
}

func otNextItems(s otStore, cfg NextItemsConfig, view, today string) error {
	projects, err := s.Projects()
	if err != nil {
		return err
	}
	tree, err := otEntryTree(projects, cfg.EntryPoint)
	if err != nil {
		return err
	}
	candidates, err := s.ViewTasks(view, otViewQuery(cfg.EntryPoint))
	if err != nil {
		return err
	}
	open, err := s.OpenTasks()
	if err != nil {
		return err
	}
	next := otSelectNext(candidates, open, cfg, today)
	isNext := map[string]bool{}
	for _, t := range next {
		isNext[t.ID] = true
	}

	var removals, additions []otTask
	if cfg.Prune {
		for _, t := range open {
			if !isNext[t.ID] && otHasAny(t, cfg.ManagedLabels) {
				removals = append(removals, t)
			}
		}
	}
	for _, t := range next {
		if !otHasAny(t, cfg.ManagedLabels) {
			additions = append(additions, t)
		}
	}

	projectTags := map[string][]string{}
	projectColor := map[string]string{}
	for _, p := range tree {
		if tags := parseDefaultTags(p.Description); len(tags) > 0 {
			projectTags[p.ID] = tags
		}
		projectColor[p.ID] = p.Color
	}
	contextEnabled := len(cfg.ContextLabels) > 0
	primary := cfg.ManagedLabels[0]
	errs := &otErrors{}

	defaults := func(t otTask) ([]string, int) {
		ctxSet := toSet(cfg.ContextLabels)
		var labels []string
		for _, tag := range projectTags[t.ProjectID] {
			if ctxSet[tag] {
				labels = append(labels, tag)
			}
		}
		sort.Strings(labels)
		priority := otDefaultPriority
		if p, ok := otColorPriority(projectColor[t.ProjectID], cfg.ColorPriority); ok {
			priority = p
		}
		return labels, priority
	}

	runParallel(removals, func(t otTask) {
		logger.Debug("Processing removal", "task", t.Title, "label", primary)
		if contextEnabled {
			defLabels, defPriority := defaults(t)
			saveable := otSaveable(t, cfg.ContextLabels)
			if t.Priority != defPriority || strings.Join(saveable, ",") != strings.Join(defLabels, ",") {
				existing, _, err := otFindContext(s, t.ID)
				if err == nil {
					body := otFormatContext(saveable, t.Priority)
					if existing != nil {
						err = s.UpdateComment(existing.ID, body)
					} else {
						err = s.CreateComment(t.ID, body)
					}
				}
				errs.add(err, "save context", t)
			}
		}
		retained := []string{}
		managed := toSet(cfg.ManagedLabels)
		context := toSet(cfg.ContextLabels)
		for _, l := range t.Labels {
			if !managed[l] && !context[l] {
				retained = append(retained, l)
			}
		}
		errs.add(s.SetLabels(t.ID, retained), "update labels", t)
		if t.Priority != otDefaultPriority {
			errs.add(s.SetPriority(t.ID, otDefaultPriority), "update priority", t)
		}
	})

	runParallel(additions, func(t otTask) {
		logger.Debug("Processing addition", "task", t.Title, "label", primary)
		labels := toSet(t.Labels)
		labels[primary] = true
		var comment *otComment
		var saved *otContext
		if contextEnabled {
			var err error
			comment, saved, err = otFindContext(s, t.ID)
			if err != nil {
				errs.add(err, "restore context", t)
				return
			}
		}
		if saved != nil {
			known := toSet(cfg.ContextLabels)
			for _, l := range saved.Labels {
				if !known[l] && known["@"+l] {
					l = "@" + l
				}
				labels[l] = true
			}
			if err := s.SetPriority(t.ID, saved.Priority); err != nil {
				errs.add(err, "update priority", t)
				return
			}
			if err := s.SetLabels(t.ID, otSortedLabels(labels)); err != nil {
				errs.add(err, "update labels", t)
				return
			}
			errs.add(s.DeleteComment(comment.ID), "delete context", t)
			return
		}
		for _, tag := range projectTags[t.ProjectID] {
			labels[tag] = true
		}
		if t.Priority == otDefaultPriority {
			if p, ok := otColorPriority(projectColor[t.ProjectID], cfg.ColorPriority); ok && p != t.Priority {
				if err := s.SetPriority(t.ID, p); err != nil {
					errs.add(err, "update priority", t)
					return
				}
			}
		}
		errs.add(s.SetLabels(t.ID, otSortedLabels(labels)), "update labels", t)
	})
	logger.Info("Next items", "next", len(next), "added", len(additions), "removed", len(removals))
	return errs.err()
}

func otHasAny(t otTask, labels []string) bool {
	set := toSet(labels)
	for _, l := range t.Labels {
		if set[l] {
			return true
		}
	}
	return false
}

func otSaveable(t otTask, contextLabels []string) []string {
	set := toSet(contextLabels)
	var out []string
	for _, l := range t.Labels {
		if set[l] {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out
}

func otReviews(s otStore, cfg ReviewsConfig, view, today string) error {
	nextCfg := prepare(cfg, cfg.NextItemsConfig)
	projects, err := s.Projects()
	if err != nil {
		return err
	}
	tree, err := otEntryTree(projects, nextCfg.EntryPoint)
	if err != nil {
		return err
	}
	candidates, err := s.ViewTasks(view, otViewQuery(nextCfg.EntryPoint))
	if err != nil {
		return err
	}
	open, err := s.OpenTasks()
	if err != nil {
		return err
	}
	isReview := map[string]bool{}
	var add []otTask
	for _, t := range otSelectNext(candidates, open, nextCfg, today) {
		if !hasPrefix(t.Title, cfg.Prefixes) {
			continue
		}
		isReview[t.ID] = true
		if !otHasAny(t, []string{cfg.Label}) {
			add = append(add, t)
		}
	}
	inTree := map[string]bool{}
	for _, p := range tree {
		inTree[p.ID] = true
	}
	var remove []otTask
	for _, t := range open {
		if !cfg.Purge && (!cfg.Clean || !inTree[t.ProjectID]) {
			continue
		}
		if otHasAny(t, []string{cfg.Label}) && !isReview[t.ID] {
			remove = append(remove, t)
		}
	}
	errs := &otErrors{}
	runParallel(remove, func(t otTask) {
		labels := toSet(t.Labels)
		delete(labels, cfg.Label)
		errs.add(s.SetLabels(t.ID, otSortedLabels(labels)), "remove review label", t)
	})
	runParallel(add, func(t otTask) {
		labels := toSet(t.Labels)
		labels[cfg.Label] = true
		errs.add(s.SetLabels(t.ID, otSortedLabels(labels)), "add review label", t)
	})
	logger.Info("Reviews", "added", len(add), "removed", len(remove))
	return errs.err()
}
