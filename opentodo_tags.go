package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/charmbracelet/huh"
	"github.com/urfave/cli/v2"
)

func otStoreFor(c *cli.Context, cfg *config) otStore {
	var s otStore = newOTClient(cfg.OpenTodo.URL, cfg.Token)
	if c.Bool("dry-run") {
		logger.Warn("Dry run: no task is changed")
		s = otDryRun{otStore: s, titles: &sync.Map{}}
	}
	return s
}

type otDryRun struct {
	otStore
	titles *sync.Map
}

func (d otDryRun) OpenTasks() ([]otTask, error) {
	tasks, err := d.otStore.OpenTasks()
	for _, t := range tasks {
		if d.titles != nil {
			d.titles.Store(t.ID, t.Title)
		}
	}
	return tasks, err
}

func (d otDryRun) title(taskID string) string {
	if d.titles != nil {
		if v, ok := d.titles.Load(taskID); ok {
			return v.(string)
		}
	}
	return taskID
}

func (d otDryRun) SetLabels(taskID string, names []string) error {
	logger.Warn("would set labels", "task", d.title(taskID), "labels", names)
	return nil
}

func (d otDryRun) SetPriority(taskID string, priority int) error {
	logger.Warn("would set priority", "task", d.title(taskID), "priority", priority)
	return nil
}

func (d otDryRun) SetFlowMode(taskID, mode string) error {
	logger.Warn("would set flow", "task", d.title(taskID), "flow", mode)
	return nil
}

func (d otDryRun) CreateComment(taskID, body string) error {
	logger.Warn("would add comment", "task", d.title(taskID), "body", body)
	return nil
}

func (d otDryRun) UpdateComment(id, body string) error {
	logger.Warn("would update comment", "comment", id, "body", body)
	return nil
}

func (d otDryRun) DeleteComment(id string) error {
	logger.Warn("would delete comment", "comment", id)
	return nil
}

func (d otDryRun) SetProjectDescription(id, description string) error {
	logger.Warn("would set project note", "project", id, "description", description)
	return nil
}

func otSortProjects(projects []otProject) []otProject {
	children := map[string][]otProject{}
	known := map[string]bool{}
	for _, p := range projects {
		known[p.ID] = true
	}
	for _, p := range projects {
		parent := p.ParentID
		if !known[parent] {
			parent = ""
		}
		children[parent] = append(children[parent], p)
	}
	for _, c := range children {
		sort.SliceStable(c, func(i, j int) bool { return c[i].Position < c[j].Position })
	}
	out := make([]otProject, 0, len(projects))
	var walk func(id string)
	walk = func(id string) {
		for _, p := range children[id] {
			out = append(out, p)
			walk(p.ID)
		}
	}
	walk("")
	return out
}

func otDefaultTagsCommand(s otStore, cfg DefaultTagsConfig) error {
	if len(cfg.AvailableTags) == 0 {
		return fmt.Errorf("no available tags configured; set default_tags.available_tags in config")
	}
	for {
		projects, err := s.Projects()
		if err != nil {
			return err
		}
		if len(projects) == 0 {
			return fmt.Errorf("no projects found")
		}
		projects = otSortProjects(projects)
		byID := make(map[string]otProject, len(projects))
		options := make([]huh.Option[string], 0, len(projects))
		for _, p := range projects {
			byID[p.ID] = p
			label := p.Name
			if tags := parseDefaultTags(p.Description); len(tags) > 0 {
				label += " [" + strings.Join(tags, ", ") + "]"
			}
			options = append(options, huh.NewOption(label, p.ID))
		}

		var projectID string
		if err := huh.NewForm(huh.NewGroup(
			huh.NewSelect[string]().Title("Select a project").Options(options...).Value(&projectID),
		)).Run(); err != nil {
			return nil
		}
		project := byID[projectID]

		current := toSet(parseDefaultTags(project.Description))
		tagOptions := make([]huh.Option[string], 0, len(cfg.AvailableTags))
		for _, tag := range cfg.AvailableTags {
			tagOptions = append(tagOptions, huh.NewOption(tag, tag).Selected(current[tag]))
		}
		var selected []string
		if err := huh.NewForm(huh.NewGroup(
			huh.NewMultiSelect[string]().Title("Default tags for " + project.Name).Options(tagOptions...).Value(&selected),
		)).Run(); err != nil {
			return nil
		}

		if err := s.SetProjectDescription(project.ID, setDefaultTagsInDescription(project.Description, selected)); err != nil {
			return fmt.Errorf("updating project description: %w", err)
		}
		if len(selected) > 0 {
			fmt.Printf("Set default tags for %q: %s\n", project.Name, strings.Join(selected, ", "))
		} else {
			fmt.Printf("Cleared default tags for %q\n", project.Name)
		}
	}
}
