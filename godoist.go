package main

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/harlequix/godoist"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/cliflagv2"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	"github.com/urfave/cli/v2"
)

type config struct {
	Token         string            `koanf:"token"`
	Target        string            `koanf:"target"`
	OpenTodo      OpenTodoConfig    `koanf:"opentodo"`
	NextItems     NextItemsConfig   `koanf:"next_items"`
	ReviewsConfig ReviewsConfig     `koanf:"reviews"`
	DefaultTags   DefaultTagsConfig `koanf:"default_tags"`
}

func (c config) Verify() error {
	if c.Token == "" {
		return fmt.Errorf("token is required")
	}
	switch c.Target {
	case "", "todoist":
	case "opentodo":
		if c.OpenTodo.URL == "" {
			return fmt.Errorf("opentodo.url is required for target opentodo")
		}
		if c.OpenTodo.View == "" {
			return fmt.Errorf("opentodo.view must not be empty")
		}
	default:
		return fmt.Errorf("target must be todoist or opentodo, got %q", c.Target)
	}
	if err := c.NextItems.verify(); err != nil {
		return fmt.Errorf("next_items: %w", err)
	}
	if err := c.ReviewsConfig.verify(); err != nil {
		return fmt.Errorf("reviews: %w", err)
	}
	return nil
}

func (c NextItemsConfig) verify() error {
	if len(c.ManagedLabels) == 0 {
		return fmt.Errorf("managed_labels must contain at least one label")
	}
	if c.EntryPoint == "" {
		return fmt.Errorf("entry_point must not be empty")
	}
	if len(c.ManagedLabels) > 1 {
		logger.Warn("managed_labels has multiple entries; the first label will be used as the primary label",
			"primary", c.ManagedLabels[0],
			"all", c.ManagedLabels,
		)
	}
	return nil
}

func (c ReviewsConfig) verify() error {
	if c.Label == "" {
		return fmt.Errorf("label must not be empty")
	}
	return nil
}

var logger *slog.Logger
var level *slog.LevelVar
var k = koanf.New(".")
var ENV_PREFIX = "GODOIST_"

func init() {
	level = new(slog.LevelVar)
	level.Set(slog.LevelInfo)
	logger = slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: level,
		AddSource: true,
	}))
	slog.SetDefault(logger)
}

var defaultConfig = config{
	Token:         "",
	Target:        "todoist",
	OpenTodo:      OpenTodoConfig{View: "automadoist", SequentialPattern: `!\s*$`},
	NextItems:     defaultNextItemsConfig(),
	ReviewsConfig: defaultReviewsConfig(NextItemsConfig{}),
}

func ParseLevel(s string) (slog.Level, error) {
	var level slog.Level
	var err = level.UnmarshalText([]byte(s))
	return level, err
}

func getConfig(c *cli.Context) (*config, error) {
	var cfg = defaultConfig
	var loglevel string
	if c.Bool("debug") {
		loglevel = "debug"
	} else {
		loglevel = c.String("log-level")
	}
	lvl, err := ParseLevel(loglevel)
	if err != nil {
		return nil, err
	}
	level.Set(lvl)
	logger.Info("Todoist client created")
	if c.String("config") != "" {
		logger.Debug("Loading configuration from file", "file", c.String("config"))
		if err := k.Load(file.Provider(c.String("config")), yaml.Parser()); err != nil {
			return nil, fmt.Errorf("loading config file: %w", err)
		}
	}
	p := cliflagv2.Provider(c, "godoist")
	if err := k.Load(p, nil); err != nil {
		return nil, fmt.Errorf("loading cli flags: %w", err)
	}
	if err := k.Load(env.Provider(ENV_PREFIX, ".", func(s string) string {
		return strings.ReplaceAll(strings.ToLower(
			strings.TrimPrefix(s, ENV_PREFIX)), "_", ".")
	}), nil); err != nil {
		return nil, fmt.Errorf("loading env vars: %w", err)
	}
	logger.Debug("Loaded configuration", "config", k.Raw())
	err = k.Unmarshal("", &cfg)
	if err != nil {
		return nil, err
	}
	err = cfg.Verify()
	if err != nil {
		return nil, err
	}
	return &cfg, nil
}

func main() {
	start := time.Now()

	app := &cli.App{
		Name:  "godoist",
		Usage: "Manage Todoist tasks",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:    "debug",
				Aliases: []string{"d"},
				Usage:   "Enable debug logging",
				Value:   false,
			},
			&cli.StringFlag{
				Name:    "config",
				Aliases: []string{"c"},
				Usage:   "Path to the configuration file",
				Value:   "",
			},
			&cli.StringFlag{
				Name:    "token",
				Aliases: []string{"t"},
				Usage:   "Todoist API token",
				Value:   "",
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "With target opentodo: read and plan, but change no task",
				Value: false,
			},
			&cli.StringFlag{
				Name:    "log-level",
				Aliases: []string{"l"},
				Usage:   "Log level",
				Value:   "warn",
			},
		},
		Commands: []*cli.Command{
			{
				Name:  "next_items",
				Usage: "Manage next items in Todoist",
				Action: func(c *cli.Context) error {
					cfg, err := getConfig(c)
					if err != nil {
						return err
					}
					logger.Debug("loaded and verified config", "config", cfg)
					if cfg.Target == "opentodo" {
						s := otStoreFor(c, cfg)
						if err := otMakeSequential(s, cfg.OpenTodo.SequentialPattern); err != nil {
							return err
						}
						return otNextItems(s, cfg.NextItems, cfg.OpenTodo.View, time.Now().Format(time.DateOnly))
					}
					client := godoist.NewTodoist(cfg.Token)
					if err := client.Sync(); err != nil {
						return err
					}
					process_next_items(client, cfg.NextItems)
					if err := client.Commit(); err != nil {
						return err
					}
					finish := time.Now()
					logger.Info("Finished", "duration", finish.Sub(start))
					return nil
				},
			},
			{
				Name:  "default_tags",
				Usage: "Configure default tags for projects",
				Action: func(c *cli.Context) error {
					cfg, err := getConfig(c)
					if err != nil {
						return err
					}
					if cfg.Target == "opentodo" {
						return otDefaultTagsCommand(otStoreFor(c, cfg), cfg.DefaultTags)
					}
					client := godoist.NewTodoist(cfg.Token)
					if err := client.Sync(); err != nil {
						return err
					}
					return defaultTagsCommand(client, cfg.DefaultTags)
				},
			},
			{
				Name:  "reviews",
				Usage: "Manage review items in Todoist",
				Action: func(c *cli.Context) error {
					cfg, err := getConfig(c)
					if err != nil {
						return err
					}
					logger.Debug("loaded and verified config", "config", cfg)
					if cfg.ReviewsConfig.NextItemsConfig.EntryPoint == "" {
						cfg.ReviewsConfig.NextItemsConfig = cfg.NextItems
					}
					if cfg.Target == "opentodo" {
						return otReviews(otStoreFor(c, cfg), cfg.ReviewsConfig, cfg.OpenTodo.View, time.Now().Format(time.DateOnly))
					}
					client := godoist.NewTodoist(cfg.Token)
					if err := client.Sync(); err != nil {
						return err
					}
					reviews(client, cfg.ReviewsConfig)
					if err := client.Commit(); err != nil {
						return err
					}
					finish := time.Now()
					logger.Info("Finished", "duration", finish.Sub(start))
					return nil
				},
			},
		},
	}

	logger.Debug("Starting godoist")
	err := app.Run(os.Args)
	if err != nil {
		logger.Error("Error", "error", err)
		os.Exit(1)
	}
}
