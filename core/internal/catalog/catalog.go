// Package catalog holds the app templates (WordPress, static site, ...) and
// renders them into concrete container specs for one installed app.
//
// Templates are JSON files embedded into the binary. Env values and commands
// may use Go text/template placeholders: {{.Host}}, {{.AppID}},
// {{.Secrets.<name>}} and {{.Params.<id>}}.
package catalog

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"text/template"
)

//go:embed templates/*.json
var builtin embed.FS

// Entry names the service and port the reverse proxy forwards to.
type Entry struct {
	Service string `json:"service"`
	Port    int    `json:"port"`
}

// Service is one container of an app.
type Service struct {
	Name  string            `json:"name"`
	Image string            `json:"image"`
	Cmd   []string          `json:"cmd,omitempty"`
	Env   map[string]string `json:"env,omitempty"`
	// Data lists "subdir:/container/path" pairs. Each subdir becomes a folder
	// under the app's data directory, so backups and moves are plain copies.
	Data []string `json:"data,omitempty"`
	// Mounts are "hostpath:/container/path[:ro]" binds whose host path comes
	// from a parameter, e.g. "{{.Params.media}}:/media:ro".
	Mounts     []string `json:"mounts,omitempty"`
	Entrypoint []string `json:"entrypoint,omitempty"`
	// ShmSizeMB sets /dev/shm (PostgreSQL needs more than the 64 MB default).
	ShmSizeMB int `json:"shmSizeMB,omitempty"`
}

// Param is a value the user enters at install time.
type Param struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Help     string `json:"help,omitempty"`
	Type     string `json:"type"` // "path" (existing folder on the host) or "text"
	Required bool   `json:"required,omitempty"`
}

// Credential is a login shown to the user after install, e.g. the admin
// password. Value may use placeholders.
type Credential struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// BackupStep runs Cmd inside the app's Service container and stores its
// standard output in File (e.g. a database dump or a tar of the files).
// Running inside the container avoids file ownership problems on the host.
type BackupStep struct {
	Service string   `json:"service"`
	File    string   `json:"file"`
	Cmd     []string `json:"cmd"`
}

// Template is a catalog entry.
type Template struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	MinRAMMB    int          `json:"minRamMB"`
	Static      bool         `json:"static,omitempty"`
	Secrets     []string     `json:"secrets,omitempty"`
	Entry       Entry        `json:"entry"`
	Services    []Service    `json:"services,omitempty"`
	Backup      []BackupStep `json:"backup,omitempty"`
	Params      []Param      `json:"params,omitempty"`
	Credentials []Credential `json:"credentials,omitempty"`
	// Notes are shown after install (first steps, caveats).
	Notes string `json:"notes,omitempty"`
}

// Validate checks a template for obvious mistakes.
func (t *Template) Validate() error {
	if t.ID == "" || t.Name == "" {
		return fmt.Errorf("template needs id and name")
	}
	if t.Static {
		if len(t.Services) > 0 {
			return fmt.Errorf("template %s: static templates have no services", t.ID)
		}
		return nil
	}
	if len(t.Services) == 0 {
		return fmt.Errorf("template %s: no services", t.ID)
	}
	seen := map[string]bool{}
	for _, s := range t.Services {
		if s.Name == "" || s.Image == "" {
			return fmt.Errorf("template %s: service needs name and image", t.ID)
		}
		if seen[s.Name] {
			return fmt.Errorf("template %s: duplicate service %s", t.ID, s.Name)
		}
		seen[s.Name] = true
		for _, d := range s.Data {
			sub, target, ok := strings.Cut(d, ":")
			if !ok || sub == "" || !strings.HasPrefix(target, "/") || strings.Contains(sub, "..") || strings.Contains(sub, "/") {
				return fmt.Errorf("template %s: bad data mapping %q", t.ID, d)
			}
		}
	}
	params := map[string]bool{}
	for _, p := range t.Params {
		if p.ID == "" || p.Label == "" || (p.Type != "path" && p.Type != "text") || params[p.ID] {
			return fmt.Errorf("template %s: bad param %q", t.ID, p.ID)
		}
		params[p.ID] = true
	}
	for _, s := range t.Services {
		for _, m := range s.Mounts {
			if !strings.HasPrefix(m, "{{.Params.") || strings.Count(m, ":") < 1 {
				return fmt.Errorf("template %s: mount %q must start with a {{.Params.x}} placeholder", t.ID, m)
			}
		}
	}
	for _, b := range t.Backup {
		if !seen[b.Service] || len(b.Cmd) == 0 || b.File == "" || strings.ContainsAny(b.File, "/\\") || strings.HasPrefix(b.File, ".") {
			return fmt.Errorf("template %s: bad backup step for %q", t.ID, b.Service)
		}
	}
	if !seen[t.Entry.Service] || t.Entry.Port <= 0 {
		return fmt.Errorf("template %s: entry must name one of its services and a port", t.ID)
	}
	return nil
}

// Catalog is a set of templates by ID.
type Catalog struct {
	byID map[string]*Template
}

// Builtin loads the embedded templates.
func Builtin() (*Catalog, error) {
	return Load(builtin, "templates")
}

// Load reads every *.json in dir of fsys.
func Load(fsys fs.FS, dir string) (*Catalog, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	c := &Catalog{byID: map[string]*Template{}}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var t Template
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&t); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if err := t.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if _, dup := c.byID[t.ID]; dup {
			return nil, fmt.Errorf("duplicate template id %s", t.ID)
		}
		c.byID[t.ID] = &t
	}
	return c, nil
}

// Get returns a template by ID.
func (c *Catalog) Get(id string) (*Template, bool) {
	t, ok := c.byID[id]
	return t, ok
}

// List returns all templates sorted by name.
func (c *Catalog) List() []*Template {
	out := make([]*Template, 0, len(c.byID))
	for _, t := range c.byID {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// GenerateSecrets returns a random value for each secret the template needs,
// keeping values already present in existing.
func GenerateSecrets(t *Template, existing map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range existing {
		out[k] = v
	}
	for _, name := range t.Secrets {
		if out[name] != "" {
			continue
		}
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		out[name] = base64.RawURLEncoding.EncodeToString(b)
	}
	return out, nil
}

// Vars are the values available to template placeholders.
type Vars struct {
	AppID   string
	Host    string
	Secrets map[string]string
	Params  map[string]string
}

// Render fills placeholders in env values and commands. Unknown secrets are
// an error rather than an empty string.
func Render(t *Template, v Vars) ([]Service, error) {
	out := make([]Service, 0, len(t.Services))
	for _, s := range t.Services {
		r := Service{Name: s.Name, Image: s.Image, Data: append([]string(nil), s.Data...),
			Entrypoint: append([]string(nil), s.Entrypoint...), ShmSizeMB: s.ShmSizeMB}
		for _, m := range s.Mounts {
			res, err := fill(m, v)
			if err != nil {
				return nil, fmt.Errorf("%s/%s mount: %w", t.ID, s.Name, err)
			}
			r.Mounts = append(r.Mounts, res)
		}
		if len(s.Env) > 0 {
			r.Env = map[string]string{}
			for k, val := range s.Env {
				res, err := fill(val, v)
				if err != nil {
					return nil, fmt.Errorf("%s/%s env %s: %w", t.ID, s.Name, k, err)
				}
				r.Env[k] = res
			}
		}
		for _, arg := range s.Cmd {
			res, err := fill(arg, v)
			if err != nil {
				return nil, fmt.Errorf("%s/%s cmd: %w", t.ID, s.Name, err)
			}
			r.Cmd = append(r.Cmd, res)
		}
		out = append(out, r)
	}
	return out, nil
}

// RenderCredentials fills the credential values for one app.
func RenderCredentials(t *Template, v Vars) ([]Credential, error) {
	out := make([]Credential, 0, len(t.Credentials))
	for _, c := range t.Credentials {
		val, err := fill(c.Value, v)
		if err != nil {
			return nil, err
		}
		out = append(out, Credential{Label: c.Label, Value: val})
	}
	return out, nil
}

func fill(s string, v Vars) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	tpl, err := template.New("v").Option("missingkey=error").Parse(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := tpl.Execute(&b, v); err != nil {
		return "", err
	}
	return b.String(), nil
}
