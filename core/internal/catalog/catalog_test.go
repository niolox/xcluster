package catalog

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestBuiltinLoads(t *testing.T) {
	c, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"wordpress", "static"} {
		if _, ok := c.Get(id); !ok {
			t.Errorf("template %s missing", id)
		}
	}
}

func TestRenderWordPress(t *testing.T) {
	c, _ := Builtin()
	tpl, _ := c.Get("wordpress")
	secrets, err := GenerateSecrets(tpl, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets["db_password"]) < 20 || secrets["db_password"] == secrets["db_root_password"] {
		t.Fatalf("weak or repeated secrets: %v", secrets)
	}
	svcs, err := Render(tpl, Vars{AppID: "blog", Host: "blog.example.com", Secrets: secrets})
	if err != nil {
		t.Fatal(err)
	}
	var db, wp Service
	for _, s := range svcs {
		switch s.Name {
		case "db":
			db = s
		case "wordpress":
			wp = s
		}
	}
	if db.Env["MARIADB_PASSWORD"] != secrets["db_password"] || wp.Env["WORDPRESS_DB_PASSWORD"] != secrets["db_password"] {
		t.Fatalf("db password not shared between services")
	}
	if !strings.Contains(wp.Env["WORDPRESS_CONFIG_EXTRA"], "HTTP_X_FORWARDED_PROTO") {
		t.Fatalf("missing reverse-proxy HTTPS fix")
	}
	// The template itself must stay untouched.
	if tpl.Services[0].Env["MARIADB_PASSWORD"] != "{{.Secrets.db_password}}" {
		t.Fatalf("render mutated the template")
	}
}

func TestGenerateSecretsKeepsExisting(t *testing.T) {
	tpl := &Template{Secrets: []string{"a", "b"}}
	s, _ := GenerateSecrets(tpl, map[string]string{"a": "keep"})
	if s["a"] != "keep" || s["b"] == "" {
		t.Fatalf("got %v", s)
	}
}

func TestRenderMissingSecretFails(t *testing.T) {
	tpl := &Template{ID: "x", Services: []Service{{Name: "s", Image: "i", Env: map[string]string{"P": "{{.Secrets.nope}}"}}}}
	if _, err := Render(tpl, Vars{Secrets: map[string]string{}}); err == nil {
		t.Fatal("expected error for unknown secret")
	}
}

func TestLoadRejectsBadTemplates(t *testing.T) {
	cases := map[string]string{
		"unknown field": `{"id":"a","name":"A","bogus":1,"static":true}`,
		"bad data":      `{"id":"a","name":"A","entry":{"service":"s","port":80},"services":[{"name":"s","image":"i","data":["../x:/y"]}]}`,
		"bad entry":     `{"id":"a","name":"A","entry":{"service":"other","port":80},"services":[{"name":"s","image":"i"}]}`,
		"no services":   `{"id":"a","name":"A"}`,
	}
	for name, body := range cases {
		fsys := fstest.MapFS{"t/a.json": {Data: []byte(body)}}
		if _, err := Load(fsys, "t"); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
