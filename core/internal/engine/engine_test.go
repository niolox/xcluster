package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitImage(t *testing.T) {
	cases := map[string][2]string{
		"caddy:2":                       {"caddy", "2"},
		"wordpress":                     {"wordpress", "latest"},
		"registry:5000/team/app":        {"registry:5000/team/app", "latest"},
		"registry:5000/team/app:1.2":    {"registry:5000/team/app", "1.2"},
		"cloudflare/cloudflared:latest": {"cloudflare/cloudflared", "latest"},
	}
	for in, want := range cases {
		r, tag := SplitImage(in)
		if r != want[0] || tag != want[1] {
			t.Errorf("%s: got %s %s", in, r, tag)
		}
	}
}

func TestCreateContainerBody(t *testing.T) {
	var body map[string]any
	var name string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name = r.URL.Query().Get("name")
		json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"Id":"abc"}`)
	}))
	defer srv.Close()
	c := New(srv.URL, srv.Client())
	id, err := c.CreateContainer(context.Background(), ContainerSpec{
		Name: "mf-blog-db", Image: "mariadb:11.4", Env: map[string]string{"A": "1"},
		Binds: []string{"/d:/var/lib/mysql"}, Network: "mf-blog", Aliases: []string{"db"},
		Ports: []PortMapping{{HostIP: "127.0.0.1", HostPort: 2019, ContainerPort: 2019}},
	})
	if err != nil || id != "abc" || name != "mf-blog-db" {
		t.Fatalf("id=%q name=%q err=%v", id, name, err)
	}
	hc := body["HostConfig"].(map[string]any)
	if hc["NetworkMode"] != "mf-blog" || hc["RestartPolicy"].(map[string]any)["Name"] != "unless-stopped" {
		t.Fatalf("host config: %v", hc)
	}
	pb := hc["PortBindings"].(map[string]any)["2019/tcp"].([]any)[0].(map[string]any)
	if pb["HostIp"] != "127.0.0.1" || pb["HostPort"] != "2019" {
		t.Fatalf("port bindings: %v", pb)
	}
	ep := body["NetworkingConfig"].(map[string]any)["EndpointsConfig"].(map[string]any)["mf-blog"].(map[string]any)
	if ep["Aliases"].([]any)[0] != "db" {
		t.Fatalf("aliases: %v", ep)
	}
	if body["Env"].([]any)[0] != "A=1" {
		t.Fatalf("env: %v", body["Env"])
	}
}

func TestEnsureNetworkCreatesWhenMissing(t *testing.T) {
	created := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/networks/mf-x":
			http.Error(w, `{"message":"network not found"}`, http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/networks/create":
			created = true
			io.WriteString(w, `{"Id":"n1"}`)
		default:
			http.Error(w, "unexpected "+r.URL.Path, 500)
		}
	}))
	defer srv.Close()
	if err := New(srv.URL, srv.Client()).EnsureNetwork(context.Background(), "mf-x", nil); err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func TestPullReportsStreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("fromImage") != "nope" || r.URL.Query().Get("tag") != "1" {
			http.Error(w, "bad query", 400)
			return
		}
		io.WriteString(w, `{"status":"Pulling"}`+"\n"+`{"error":"manifest unknown"}`+"\n")
	}))
	defer srv.Close()
	err := New(srv.URL, srv.Client()).PullImage(context.Background(), "nope:1")
	if err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("got %v", err)
	}
}

func TestErrorsAndNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			http.Error(w, `{"message":"no such container"}`, http.StatusNotFound)
			return
		}
		http.Error(w, `{"message":"port is already allocated"}`, http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := New(srv.URL, srv.Client())
	if err := c.RemoveContainer(context.Background(), "x"); err != nil {
		t.Fatalf("remove of missing container should succeed: %v", err)
	}
	err := c.StartContainer(context.Background(), "x")
	if err == nil || !strings.Contains(err.Error(), "port is already allocated") || errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestListContainersFilter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filters") != `{"label":["metaflare.app=blog"]}` || r.URL.Query().Get("all") != "1" {
			http.Error(w, "bad filter "+r.URL.RawQuery, 400)
			return
		}
		io.WriteString(w, `[{"Id":"1","Names":["/mf-blog-db"],"State":"running","Labels":{"metaflare.app":"blog"}}]`)
	}))
	defer srv.Close()
	cs, err := New(srv.URL, srv.Client()).ListContainers(context.Background(), "metaflare.app", "blog")
	if err != nil || len(cs) != 1 || cs[0].Name() != "mf-blog-db" {
		t.Fatalf("cs=%v err=%v", cs, err)
	}
}

func TestUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "mf")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "e.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("unix sockets unavailable:", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "OK") })}
	go srv.Serve(l)
	defer srv.Close()
	if err := NewUnix(sock).Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONTAINER_HOST", "unix://"+sock)
	if got, _ := DetectSocket(); got != sock {
		t.Fatalf("DetectSocket = %q", got)
	}
}

func frame(stream byte, s string) []byte {
	n := len(s)
	return append([]byte{stream, 0, 0, 0, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}, s...)
}

func TestExec(t *testing.T) {
	exit := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/containers/mf-blog-db/exec":
			var b struct{ Cmd []string }
			json.NewDecoder(r.Body).Decode(&b)
			if b.Cmd[0] != "dump" {
				http.Error(w, "bad cmd", 400)
				return
			}
			io.WriteString(w, `{"Id":"e1"}`)
		case r.URL.Path == "/exec/e1/start":
			w.Write(frame(1, "hello "))
			w.Write(frame(2, "warning on stderr"))
			w.Write(frame(1, "world"))
		case r.URL.Path == "/exec/e1/json":
			json.NewEncoder(w).Encode(map[string]any{"ExitCode": exit})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, srv.Client())
	var out strings.Builder
	if err := c.Exec(context.Background(), "mf-blog-db", []string{"dump"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "hello world" {
		t.Fatalf("stdout %q", out.String())
	}
	exit = 2
	err := c.Exec(context.Background(), "mf-blog-db", []string{"dump"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "exited with 2") || !strings.Contains(err.Error(), "warning on stderr") {
		t.Fatalf("got %v", err)
	}
}
