// Package testutil provides in-memory fakes of the container engine and the
// Caddy admin API for tests.
package testutil

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/niolox/xcluster/core/internal/engine"
)

// FakeEngine records calls and keeps containers and networks in memory.
type FakeEngine struct {
	mu         sync.Mutex
	next       int
	Containers map[string]*FakeContainer // by ID
	Networks   map[string][]string       // network → connected container names
	Pulled     []string
	PingErr    error
	FailCreate string // container name whose creation fails
	Execs      []string
	ExecErr    error
	// Crash makes containers of these images exit right after start.
	Crash map[string]bool
}

// FakeContainer is a container in the fake engine.
type FakeContainer struct {
	engine.ContainerSpec
	ID    string
	State string
}

// NewFakeEngine returns an empty fake.
func NewFakeEngine() *FakeEngine {
	return &FakeEngine{Containers: map[string]*FakeContainer{}, Networks: map[string][]string{}}
}

func (f *FakeEngine) Ping(context.Context) error { return f.PingErr }

func (f *FakeEngine) EnsureNetwork(_ context.Context, name string, _ map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Networks[name]; !ok {
		f.Networks[name] = nil
	}
	return nil
}

func (f *FakeEngine) ConnectNetwork(_ context.Context, network, container string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.Networks[network]; !ok {
		return fmt.Errorf("network %s: %w", network, engine.ErrNotFound)
	}
	for _, c := range f.Networks[network] {
		if c == container {
			return nil
		}
	}
	f.Networks[network] = append(f.Networks[network], container)
	return nil
}

func (f *FakeEngine) DisconnectNetwork(_ context.Context, network, container string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.Networks[network]
	for i, c := range list {
		if c == container {
			f.Networks[network] = append(list[:i], list[i+1:]...)
			break
		}
	}
	return nil
}

func (f *FakeEngine) RemoveNetwork(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.Networks[name]) > 0 {
		return fmt.Errorf("network %s has active endpoints", name)
	}
	delete(f.Networks, name)
	return nil
}

func (f *FakeEngine) PullImage(_ context.Context, image string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Pulled = append(f.Pulled, image)
	return nil
}

func (f *FakeEngine) CreateContainer(_ context.Context, s engine.ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.Name == f.FailCreate {
		return "", fmt.Errorf("create %s: boom", s.Name)
	}
	for _, c := range f.Containers {
		if c.Name == s.Name {
			return "", fmt.Errorf("name %s already in use", s.Name)
		}
	}
	f.next++
	id := fmt.Sprintf("c%d", f.next)
	f.Containers[id] = &FakeContainer{ContainerSpec: s, ID: id, State: "created"}
	if s.Network != "" {
		f.Networks[s.Network] = append(f.Networks[s.Network], s.Name)
	}
	return id, nil
}

func (f *FakeEngine) StartContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.Containers[id]
	if !ok {
		return engine.ErrNotFound
	}
	c.State = "running"
	if f.Crash[c.Image] {
		c.State = "exited"
	}
	return nil
}

func (f *FakeEngine) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.Containers[id]
	if !ok {
		return nil
	}
	for n, list := range f.Networks {
		for i, name := range list {
			if name == c.Name {
				f.Networks[n] = append(list[:i], list[i+1:]...)
				break
			}
		}
	}
	delete(f.Containers, id)
	return nil
}

func (f *FakeEngine) ListContainers(_ context.Context, key, value string) ([]engine.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []engine.Container
	for _, c := range f.Containers {
		v, ok := c.Labels[key]
		if !ok || (value != "" && v != value) {
			continue
		}
		out = append(out, engine.Container{ID: c.ID, Names: []string{"/" + c.Name}, Image: c.Image, ImageID: "sha256:" + c.Image, State: c.State, Labels: c.Labels})
	}
	return out, nil
}

// Exec writes "exec <container>: <cmd>" to stdout, or fails with ExecErr.
func (f *FakeEngine) Exec(_ context.Context, container string, cmd []string, stdout io.Writer) error {
	f.mu.Lock()
	err := f.ExecErr
	f.Execs = append(f.Execs, container+": "+strings.Join(cmd, " "))
	f.mu.Unlock()
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintf(stdout, "exec %s: %s", container, strings.Join(cmd, " "))
	return werr
}

// ByName returns the container with a name, or nil.
func (f *FakeEngine) ByName(name string) *FakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.Containers {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// FakeProxy records the last loaded config.
type FakeProxy struct {
	mu    sync.Mutex
	Last  []byte
	Loads int
	Err   error
}

func (p *FakeProxy) Load(_ context.Context, cfg []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Err != nil {
		return p.Err
	}
	p.Last = append([]byte(nil), cfg...)
	p.Loads++
	return nil
}
