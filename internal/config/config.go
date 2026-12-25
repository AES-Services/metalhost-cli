package config

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

type File struct {
	CurrentProfile string              `json:"current_profile" yaml:"current_profile"`
	Profiles       map[string]*Profile `json:"profiles" yaml:"profiles"`
}

type Profile struct {
	Endpoint     string `json:"endpoint" yaml:"endpoint"`
	APIKey       string `json:"api_key,omitempty" yaml:"api_key,omitempty"`
	Organization string `json:"organization,omitempty" yaml:"organization,omitempty"`
	Project      string `json:"project,omitempty" yaml:"project,omitempty"`
	Region       string `json:"region,omitempty" yaml:"region,omitempty"`
	Format       string `json:"format,omitempty" yaml:"format,omitempty"`
}

func DefaultPath() (string, error) {
	if runtime.GOOS == "windows" {
		base := os.Getenv("AppData")
		if base == "" {
			return "", errors.New("AppData is not set")
		}
		return filepath.Join(base, "Metalhost", "config.yaml"), nil
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "metalhost", "config.yaml"), nil
}

func Load(path string) (*File, error) {
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return nil, err
		}
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &File{Profiles: map[string]*Profile{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var out File
	if err := yaml.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("the configuration file %s is not valid: %s", path, withoutValues(err))
	}
	if out.Profiles == nil {
		out.Profiles = map[string]*Profile{}
	}
	// "prod:" with nothing below it is a profile without settings.
	for name, prof := range out.Profiles {
		if prof == nil {
			out.Profiles[name] = &Profile{}
		}
	}
	return &out, nil
}

var quotedValue = regexp.MustCompile("`[^`]*`")

// withoutValues is a YAML error without the values it quotes: one of them can be an API key.
func withoutValues(err error) string {
	return quotedValue.ReplaceAllString(strings.TrimPrefix(err.Error(), "yaml: "), "a value")
}

func Save(path string, f *File) error {
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return err
		}
	}
	if f.Profiles == nil {
		f.Profiles = map[string]*Profile{}
	}
	b, err := yaml.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return replaceFile(path, b)
}

// replaceFile writes a new file and puts it in place of path in one step. An interrupted write then
// leaves the old file, and the new one is readable by its owner only, whatever the old one was.
func replaceFile(path string, content []byte) error {
	// A link to the file stays a link.
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(content)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ErrProfileNotFound is the selected profile missing from the config file.
var ErrProfileNotFound = errors.New("profile not found")

// ActiveName is the profile that commands use: the given one, else METALHOST_PROFILE, else the
// current one. It is "" when none is selected, and the profile may not exist.
func (f *File) ActiveName(given string) string {
	return cmp.Or(strings.TrimSpace(given), strings.TrimSpace(os.Getenv("METALHOST_PROFILE")), strings.TrimSpace(f.CurrentProfile))
}

// Active is the profile that commands use, with the values of the environment in place of its own.
func (f *File) Active(profileName string) (*Profile, string, error) {
	profileName = f.ActiveName(profileName)
	if profileName == "" {
		return mergeEnv(&Profile{}), "", nil
	}
	p := f.Profiles[profileName]
	if p == nil {
		return nil, profileName, fmt.Errorf("%w: %s", ErrProfileNotFound, profileName)
	}
	return mergeEnv(p), profileName, nil
}

func mergeEnv(p *Profile) *Profile {
	out := *p
	if v := strings.TrimSpace(os.Getenv("METALHOST_ENDPOINT")); v != "" {
		out.Endpoint = v
	}
	if v := strings.TrimSpace(os.Getenv("METALHOST_API_KEY")); v != "" {
		out.APIKey = v
	}
	if v := strings.TrimSpace(os.Getenv("METALHOST_ORGANIZATION")); v != "" {
		out.Organization = v
	}
	if v := strings.TrimSpace(os.Getenv("METALHOST_PROJECT")); v != "" {
		out.Project = v
	}
	if v := strings.TrimSpace(os.Getenv("METALHOST_REGION")); v != "" {
		out.Region = v
	}
	if v := strings.TrimSpace(os.Getenv("METALHOST_FORMAT")); v != "" {
		out.Format = v
	}
	return &out
}
