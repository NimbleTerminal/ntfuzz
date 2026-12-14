package orchestrator

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"nimbleterminal.dev/ntfuzz/configs"
	"nimbleterminal.dev/ntfuzz/internal/store"
)

// Config defines the YAML configuration for the ntfuzz orchestrator.
type Config struct {
	CorpusDir       string          `yaml:"corpus_dir"`
	WorkDir         string          `yaml:"work_dir"`
	DefaultFuzzTime string          `yaml:"default_fuzztime"`
	Projects        []ProjectConfig `yaml:"projects"`
}

// ProjectConfig defines a single repository/module to fuzz.
type ProjectConfig struct {
	Name         string `yaml:"name"`
	Repo         string `yaml:"repo"`
	Branch       string `yaml:"branch,omitempty"`
	FuzzTime     string `yaml:"fuzztime,omitempty"`
	CorpusDir    string `yaml:"corpus_dir,omitempty"`
	PublicInputs bool   `yaml:"public_inputs,omitempty"`
}

// EffectiveFuzzTime returns the configured fuzz duration for a project,
// falling back to the top-level default or 10s.
func (p ProjectConfig) EffectiveFuzzTime(defaultRaw string) time.Duration {
	for _, candidate := range []string{p.FuzzTime, defaultRaw} {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		if d, err := time.ParseDuration(candidate); err == nil && d > 0 {
			return d
		}
	}
	return 10 * time.Second
}

// EffectiveCorpusDir returns the persistent corpus directory for this project.
func (p ProjectConfig) EffectiveCorpusDir(rootCorpusDir string) string {
	if p.CorpusDir != "" {
		return p.CorpusDir
	}
	if rootCorpusDir == "" {
		rootCorpusDir = filepath.Join(".ntfuzz", "corpus")
	}
	return filepath.Join(rootCorpusDir, p.Name)
}

// LoadConfig loads configuration from path, or from the embedded default config if path is empty
// or does not exist on disk.
func LoadConfig(path string) (Config, error) {
	var data []byte
	var err error

	if path != "" {
		data, err = os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) && path == "configs/projects.yaml" {
				data = configs.DefaultProjectsYAML
			} else {
				return Config{}, fmt.Errorf("read config %q: %w", path, err)
			}
		}
	} else {
		data = configs.DefaultProjectsYAML
	}

	return ParseConfig(data)
}

// ParseConfig unmarshals YAML bytes into a validated Config.
func ParseConfig(data []byte) (Config, error) {
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config yaml: %w", err)
	}
	cfg.CorpusDir = strings.TrimSpace(cfg.CorpusDir)
	if cfg.CorpusDir == "" {
		cfg.CorpusDir = filepath.Join(".ntfuzz", "corpus")
	}
	cfg.WorkDir = strings.TrimSpace(cfg.WorkDir)
	if cfg.WorkDir == "" {
		cfg.WorkDir = filepath.Join(".ntfuzz", "repos")
	}
	cfg.DefaultFuzzTime = strings.TrimSpace(cfg.DefaultFuzzTime)
	if cfg.DefaultFuzzTime == "" {
		cfg.DefaultFuzzTime = "10s"
	} else if d, err := time.ParseDuration(cfg.DefaultFuzzTime); err != nil || d <= 0 {
		return Config{}, fmt.Errorf("invalid default_fuzztime %q: must be a positive Go duration (e.g. \"10s\")", cfg.DefaultFuzzTime)
	}

	for i := range cfg.Projects {
		p := &cfg.Projects[i]
		p.Name = strings.TrimSpace(p.Name)
		p.Repo = strings.TrimSpace(p.Repo)
		p.Branch = strings.TrimSpace(p.Branch)
		p.FuzzTime = strings.TrimSpace(p.FuzzTime)
		p.CorpusDir = strings.TrimSpace(p.CorpusDir)

		if p.Name == "" {
			return Config{}, fmt.Errorf("project[%d] is missing name", i)
		}
		if err := validateProjectName(p.Name); err != nil {
			return Config{}, fmt.Errorf("project[%d] invalid name %q: %w", i, p.Name, err)
		}
		if p.Repo == "" {
			return Config{}, fmt.Errorf("project %q is missing repo", p.Name)
		}
		if strings.HasPrefix(p.Repo, "-") {
			return Config{}, fmt.Errorf("project %q invalid repo %q: must not start with '-'", p.Name, store.RedactRepoURL(p.Repo))
		}
		if store.HasEmbeddedRepoCredentials(p.Repo) {
			return Config{}, fmt.Errorf("project %q repo URL must not contain embedded credentials; see docs/deployment-cookbook.md 'Private repositories'", p.Name)
		}
		if p.Branch != "" {
			if err := validateBranchName(p.Branch); err != nil {
				return Config{}, fmt.Errorf("project %q invalid branch %q: %w", p.Name, p.Branch, err)
			}
		}
		if p.FuzzTime != "" {
			if d, err := time.ParseDuration(p.FuzzTime); err != nil || d <= 0 {
				return Config{}, fmt.Errorf("project %q has invalid fuzztime %q: must be a positive Go duration (e.g. \"10s\")", p.Name, p.FuzzTime)
			}
		}
	}
	return cfg, nil
}

func validateProjectName(name string) error {
	if name == "." || name == ".." || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("path separators and traversal segments are not allowed")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("control characters are not allowed")
		}
	}
	return nil
}

// validateBranchName enforces Git branch naming rules (matching git-check-ref-format
// for refs/heads/<branch>) and rejects leading '-' so a branch name cannot be parsed
// as a command-line option by git subprocesses.
func validateBranchName(branch string) error {
	if branch == "" {
		return fmt.Errorf("branch name must not be empty")
	}
	if !utf8.ValidString(branch) {
		return fmt.Errorf("must be valid UTF-8")
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("must not start with '-'")
	}
	if branch == "HEAD" || branch == "@" {
		return fmt.Errorf("%q is not a valid branch name", branch)
	}
	if strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") {
		return fmt.Errorf("must not start or end with '/' or end with '.'")
	}
	if strings.Contains(branch, "..") || strings.Contains(branch, "@{") || strings.Contains(branch, "//") {
		return fmt.Errorf("must not contain '..', '@{', or '//'")
	}
	for _, r := range branch {
		if r <= 0x20 || r == 0x7f || unicode.IsControl(r) {
			return fmt.Errorf("control characters and spaces are not allowed")
		}
		switch r {
		case '~', '^', ':', '?', '*', '[', '\\':
			return fmt.Errorf("character %q is not allowed in a Git branch name", r)
		}
	}
	for _, part := range strings.Split(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("path component %q must not start with '.' or end with '.lock'", part)
		}
	}
	return nil
}
