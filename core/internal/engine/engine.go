// Package engine talks to a Docker-compatible container engine over its REST
// API. Podman exposes the same API (the "compat" API), so one client covers
// Docker on Linux, Podman rootless, and Podman inside the WSL2 distribution.
//
// Only the handful of calls the core needs are implemented, using the
// standard library alone.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound is returned when the engine answers 404.
var ErrNotFound = errors.New("not found")

// Client is a minimal Docker Engine API client.
type Client struct {
	hc   *http.Client
	base string // e.g. "http://engine"
}

// New returns a client that sends requests to base using hc. Tests use it with
// an httptest server.
func New(base string, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Client{hc: hc, base: strings.TrimRight(base, "/")}
}

// NewUnix returns a client that talks to the engine through a unix socket.
func NewUnix(socket string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	// No overall timeout: image pulls can take minutes. Calls carry contexts.
	return New("http://engine", &http.Client{Transport: tr})
}

// DetectSocket finds the engine socket. Order: CONTAINER_HOST and DOCKER_HOST
// (unix:// only), rootless Podman, rootful Podman, Docker.
func DetectSocket() (string, error) {
	for _, env := range []string{"CONTAINER_HOST", "DOCKER_HOST"} {
		if v := os.Getenv(env); strings.HasPrefix(v, "unix://") {
			return strings.TrimPrefix(v, "unix://"), nil
		}
	}
	var candidates []string
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		candidates = append(candidates, filepath.Join(xdg, "podman", "podman.sock"))
	}
	candidates = append(candidates, "/run/podman/podman.sock", "/var/run/docker.sock")
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return c, nil
		}
	}
	return "", fmt.Errorf("no container engine socket found (tried %s); install Podman or Docker, or set CONTAINER_HOST", strings.Join(candidates, ", "))
}

// PortMapping publishes a container port on the host.
type PortMapping struct {
	HostIP        string `json:"hostIp,omitempty"`
	HostPort      int    `json:"hostPort"`
	ContainerPort int    `json:"containerPort"`
	Protocol      string `json:"protocol,omitempty"` // tcp (default) or udp
}

// ContainerSpec describes a container to create.
type ContainerSpec struct {
	Name       string
	Image      string
	Cmd        []string
	Entrypoint []string
	ShmSize    int64 // bytes, 0 = engine default
	Env        map[string]string
	Labels     map[string]string
	Binds      []string // "hostpath:/container/path[:ro]"
	Ports      []PortMapping
	Network    string   // primary network
	Aliases    []string // DNS aliases on the primary network
	Restart    string   // e.g. "unless-stopped"
}

// Container is a summary returned by ListContainers.
type Container struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	ImageID string            `json:"ImageID"`
	State   string            `json:"State"`
	Status  string            `json:"Status"`
	Labels  map[string]string `json:"Labels"`
}

// Name returns the container name without the leading slash.
func (c Container) Name() string {
	if len(c.Names) == 0 {
		return ""
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("engine %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("engine %s %s: %w", method, path, ErrNotFound)
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil // already started / already stopped
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var e struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(msg, &e) == nil && e.Message != "" {
			return fmt.Errorf("engine %s %s: %s", method, path, e.Message)
		}
		return fmt.Errorf("engine %s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Ping checks that the engine answers.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.do(ctx, http.MethodGet, "/_ping", nil, nil, nil)
}

// EnsureNetwork creates a bridge network unless it exists.
func (c *Client) EnsureNetwork(ctx context.Context, name string, labels map[string]string) error {
	err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, nil, nil)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	return c.do(ctx, http.MethodPost, "/networks/create", nil, map[string]any{
		"Name":           name,
		"Driver":         "bridge",
		"CheckDuplicate": true,
		"Labels":         labels,
	}, nil)
}

// ConnectNetwork attaches a container to a network. Already connected is fine.
func (c *Client) ConnectNetwork(ctx context.Context, network, container string) error {
	err := c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", nil,
		map[string]any{"Container": container}, nil)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "already") {
		return nil
	}
	return err
}

// DisconnectNetwork detaches a container from a network. Not connected is fine.
func (c *Client) DisconnectNetwork(ctx context.Context, network, container string) error {
	err := c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/disconnect", nil,
		map[string]any{"Container": container, "Force": true}, nil)
	if err != nil && (errors.Is(err, ErrNotFound) || strings.Contains(strings.ToLower(err.Error()), "not connected")) {
		return nil
	}
	return err
}

// RemoveNetwork deletes a network. Missing is fine.
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// SplitImage splits "repo:tag" into repo and tag ("latest" when missing).
func SplitImage(image string) (repo, tag string) {
	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon > slash {
		return image[:colon], image[colon+1:]
	}
	return image, "latest"
}

// PullImage downloads an image. The engine streams progress; errors can
// arrive inside the stream, so it is scanned for an "error" field.
func (c *Client) PullImage(ctx context.Context, image string) error {
	repo, tag := SplitImage(image)
	q := url.Values{"fromImage": {repo}, "tag": {tag}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/images/create?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("pull %s: %w", image, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("pull %s: HTTP %d: %s", image, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var msg struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&msg); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("pull %s: %w", image, err)
		}
		if msg.Error != "" {
			return fmt.Errorf("pull %s: %s", image, msg.Error)
		}
	}
}

// CreateContainer creates a container and returns its ID.
func (c *Client) CreateContainer(ctx context.Context, s ContainerSpec) (string, error) {
	env := make([]string, 0, len(s.Env))
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	exposed := map[string]struct{}{}
	bindings := map[string][]map[string]string{}
	for _, p := range s.Ports {
		proto := p.Protocol
		if proto == "" {
			proto = "tcp"
		}
		key := strconv.Itoa(p.ContainerPort) + "/" + proto
		exposed[key] = struct{}{}
		bindings[key] = append(bindings[key], map[string]string{"HostIp": p.HostIP, "HostPort": strconv.Itoa(p.HostPort)})
	}
	restart := s.Restart
	if restart == "" {
		restart = "unless-stopped"
	}
	body := map[string]any{
		"Image":        s.Image,
		"Env":          env,
		"Labels":       s.Labels,
		"ExposedPorts": exposed,
		"HostConfig": map[string]any{
			"Binds":         s.Binds,
			"PortBindings":  bindings,
			"RestartPolicy": map[string]any{"Name": restart},
			"NetworkMode":   s.Network,
		},
	}
	if len(s.Cmd) > 0 {
		body["Cmd"] = s.Cmd
	}
	if len(s.Entrypoint) > 0 {
		body["Entrypoint"] = s.Entrypoint
	}
	if s.ShmSize > 0 {
		body["HostConfig"].(map[string]any)["ShmSize"] = s.ShmSize
	}
	if s.Network != "" {
		body["NetworkingConfig"] = map[string]any{
			"EndpointsConfig": map[string]any{s.Network: map[string]any{"Aliases": s.Aliases}},
		}
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/create", url.Values{"name": {s.Name}}, body, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// StartContainer starts a container (no-op when running).
func (c *Client) StartContainer(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil, nil)
}

// StopContainer stops a container (no-op when stopped).
func (c *Client) StopContainer(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop", url.Values{"t": {"20"}}, nil, nil)
}

// RemoveContainer force-removes a container. Missing is fine. Named data
// lives in bind-mounted folders, so nothing is lost here.
func (c *Client) RemoveContainer(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), url.Values{"force": {"true"}}, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// ListContainers lists all containers (running or not) carrying the label
// key=value. An empty value matches any value of key.
func (c *Client) ListContainers(ctx context.Context, key, value string) ([]Container, error) {
	label := key
	if value != "" {
		label += "=" + value
	}
	f, _ := json.Marshal(map[string][]string{"label": {label}})
	var out []Container
	err := c.do(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}, "filters": {string(f)}}, nil, &out)
	return out, err
}

// Exec runs cmd inside a running container, writes its stdout to stdout and
// fails when the command exits non-zero (with the end of stderr in the error).
// The output stream is the engine's multiplexed format: 8-byte frame headers
// (stream type, 3 zero bytes, big-endian payload length) before each chunk.
func (c *Client) Exec(ctx context.Context, container string, cmd []string, stdout io.Writer) error {
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(container)+"/exec", nil, map[string]any{
		"AttachStdout": true, "AttachStderr": true, "Tty": false, "Cmd": cmd,
	}, &created); err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"Detach": false, "Tty": false})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/exec/"+url.PathEscape(created.ID)+"/start", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("exec in %s: %w", container, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("exec in %s: HTTP %d: %s", container, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	stderr := &tailBuffer{max: 2048}
	if err := demux(resp.Body, stdout, stderr); err != nil {
		return fmt.Errorf("exec in %s: %w", container, err)
	}
	var info struct {
		ExitCode int  `json:"ExitCode"`
		Running  bool `json:"Running"`
	}
	if err := c.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(created.ID)+"/json", nil, nil, &info); err != nil {
		return err
	}
	if info.ExitCode != 0 {
		return fmt.Errorf("%s in %s exited with %d: %s", cmd[0], container, info.ExitCode, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func demux(r io.Reader, stdout, stderr io.Writer) error {
	hdr := make([]byte, 8)
	for {
		if _, err := io.ReadFull(r, hdr); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		n := int64(hdr[4])<<24 | int64(hdr[5])<<16 | int64(hdr[6])<<8 | int64(hdr[7])
		w := stdout
		if hdr[0] == 2 {
			w = stderr
		}
		if _, err := io.CopyN(w, r, n); err != nil {
			return err
		}
	}
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.b) }

// Version returns the engine's name and version, e.g. "Docker Engine 29.0"
// or "Podman Engine 5.4".
func (c *Client) Version(ctx context.Context) (string, error) {
	var v struct {
		Version    string `json:"Version"`
		Components []struct {
			Name string `json:"Name"`
		} `json:"Components"`
	}
	if err := c.do(ctx, http.MethodGet, "/version", nil, nil, &v); err != nil {
		return "", err
	}
	name := "Engine"
	if len(v.Components) > 0 {
		name = v.Components[0].Name // "Engine" for Docker, "Podman Engine" for Podman
	}
	if name == "Engine" {
		name = "Docker Engine"
	}
	return name + " " + v.Version, nil
}
