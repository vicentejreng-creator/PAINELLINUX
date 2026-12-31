package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.6.0", "0.5.0", true}, {"0.10.0", "0.9.9", true}, {"1.0", "1.0.0", false}, {"0.5.0", "0.5.0", false}, {"0.4.9", "0.5.0", false}, {"0.6.0", "dev", false}, {"", "0.5.0", false}, {"1;rm", "0.5.0", false}} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestParseApt(t *testing.T) {
	pkgs, kept := parseApt(`Reading package lists...
The following packages have been kept back:
  foo
Inst libssl3t64 [3.5.1-1] (3.5.1-1+deb13u1 Debian-Security:13/stable-security [amd64])
Inst linux-image-6.12.48-amd64 (6.12.48-1 Debian:13.1/stable [amd64])
Inst base-files [13.8] (13.8+deb13u1 Debian:13.1/stable [amd64]) []
Conf libssl3t64 (3.5.1-1+deb13u1 Debian-Security:13/stable-security [amd64])
2 upgraded, 1 newly installed, 0 to remove and 4 not upgraded.
`)
	if len(pkgs) != 3 || kept != 4 {
		t.Fatalf("%d pacotes, %d retidos: %+v", len(pkgs), kept, pkgs)
	}
	if p := pkgs[0]; p.Name != "libssl3t64" || p.From != "3.5.1-1" || p.To != "3.5.1-1+deb13u1" || !p.Security {
		t.Errorf("%+v", p)
	}
	if p := pkgs[1]; p.From != "" || p.Security {
		t.Errorf("%+v", p)
	}
}

func TestNewerKernel(t *testing.T) {
	gt := func(a, b string) bool { return a > b }
	if !newerKernel("6.1.0-1-amd64", []string{"6.1.0-1-amd64", "6.1.0-2-amd64"}, gt) {
		t.Error("não viu o kernel novo")
	}
	if newerKernel("6.1.0-rpi-v8", []string{"6.1.0-rpi-v8", "6.2.0-rpi-2712"}, gt) {
		t.Error("comparou kernels de tipos diferentes")
	}
	if newerKernel("5.0-host", []string{"6.1-host"}, gt) {
		t.Error("em contêiner não dá para saber")
	}
}

func TestPowerSchedule(t *testing.T) {
	now := time.Unix(1000, 0)
	s := parseSchedule("USEC=1600000000\nWARN_WALL=1\nMODE=reboot\n", now)
	if s == nil || s.Action != "reboot" || s.In != 600 {
		t.Fatalf("%+v", s)
	}
	if parseSchedule("MODE=halt\nUSEC=1\n", now) != nil || parseSchedule("", now) != nil {
		t.Error("aceitou agendamento desconhecido")
	}
}

func TestPowerRefuses(t *testing.T) {
	s := testServer(t)
	s.power.jobs = newJobs()
	stop := make(chan struct{})
	defer close(stop)
	s.power.jobs.start("Formatar disco", func(*job) error { <-stop; return nil })
	for body, want := range map[string]string{
		`{"action":"halt"}`:                  "desconhecida",
		`{"action":"reboot","in":-1}`:        "30 dias",
		`{"action":"reboot","in":999999999}`: "30 dias",
		`{"action":"reboot"}`:                "Formatar disco",
	} {
		_, err := s.power.set(httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func TestParseRef(t *testing.T) {
	for in, want := range map[string]imageRef{
		"nginx":                       {"registry-1.docker.io", "library/nginx", "latest"},
		"nginx:alpine":                {"registry-1.docker.io", "library/nginx", "alpine"},
		"jellyfin/jellyfin:latest":    {"registry-1.docker.io", "jellyfin/jellyfin", "latest"},
		"docker.io/library/redis:7":   {"registry-1.docker.io", "library/redis", "7"},
		"ghcr.io/wg-easy/wg-easy:15":  {"ghcr.io", "wg-easy/wg-easy", "15"},
		"localhost:5000/meu/app":      {"localhost:5000", "meu/app", "latest"},
		"registro.casa:5000/app:v1.2": {"registro.casa:5000", "app", "v1.2"},
	} {
		if got, err := parseRef(in); err != nil || got != want {
			t.Errorf("%s: %+v %v", in, got, err)
		}
	}
	if _, err := parseRef("nginx@sha256:abc"); err != errPinned {
		t.Error(err)
	}
}

func TestRemoteDigest(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:meu/app:pull" {
				t.Errorf("escopo: %s", r.URL.RawQuery)
			}
			w.Write([]byte(`{"token":"abc"}`))
		case r.Header.Get("Authorization") != "Bearer abc":
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="x",scope="repository:meu/app:pull"`)
			w.WriteHeader(401)
		case r.Method == http.MethodHead && r.URL.Path == "/v2/meu/app/manifests/1":
			w.Header().Set("Docker-Content-Digest", "sha256:novo")
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	a := newAppUpdates(nil)
	a.scheme = "http"
	host := strings.TrimPrefix(srv.URL, "http://")
	if d, err := a.remote(context.Background(), imageRef{host, "meu/app", "1"}); err != nil || d != "sha256:novo" {
		t.Fatal(d, err)
	}
	if _, err := a.remote(context.Background(), imageRef{host, "meu/app", "2"}); err == nil {
		t.Error("aceitou imagem inexistente")
	}
}

func TestReleaseAndDownload(t *testing.T) {
	var srv *httptest.Server
	body, code := "", 200
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pkg" {
			w.Write([]byte("não é o publicado"))
			return
		}
		w.WriteHeader(code)
		w.Write([]byte(strings.ReplaceAll(body, "URL", srv.URL)))
	}))
	defer srv.Close()
	u := newUpdates(t.TempDir(), srv.URL, newJobs(), nil)
	code = 404
	if v, _, _, err := u.fetchRelease("amd64"); v != "" || err != nil {
		t.Errorf("sem versão publicada: %q %v", v, err)
	}
	code, body = 200, `{"tag_name":"v9.1.0","body":"novidades","assets":[{"name":"painel-linux_9.1.0_arm64.deb"},{"name":"painel-linux_9.1.0_amd64.deb","browser_download_url":"URL/pkg","digest":"sha256:`+strings.Repeat("0", 64)+`"}]}`
	v, notes, as, err := u.fetchRelease("amd64")
	if err != nil || v != "9.1.0" || notes != "novidades" || as.URL != srv.URL+"/pkg" {
		t.Fatal(v, notes, as, err)
	}
	if _, err := u.download(as, v); err == nil || !strings.Contains(err.Error(), "não confere") {
		t.Errorf("aceitou um arquivo trocado: %v", err)
	}
	if _, err := os.Stat(filepath.Join(u.dir, "painel-linux.deb")); err == nil {
		t.Error("o arquivo recusado ficou no disco")
	}
}

func TestTaskState(t *testing.T) {
	u := newUpdates(t.TempDir(), "off", newJobs(), nil)
	if s := u.task(); s.State != "" {
		t.Fatalf("%+v", s)
	}
	_ = os.MkdirAll(u.dir, 0o700)
	put := func(n, v string) { _ = os.WriteFile(filepath.Join(u.dir, n), []byte(v), 0o600) }
	put("tarefa", "painel 9.1.0\n")
	if s := u.task(); s.State != "error" || !strings.Contains(s.Error, "interrompida") {
		t.Errorf("%+v", s)
	}
	put("codigo", "0\n")
	if s := u.task(); s.State != "ok" || s.Kind != "painel" || s.Target != "9.1.0" {
		t.Errorf("%+v", s)
	}
	put("codigo", "3\n")
	if s := u.task(); s.State != "error" || !strings.Contains(s.Error, "anterior foi mantida") {
		t.Errorf("%+v", s)
	}
}
