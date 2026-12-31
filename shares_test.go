package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestShareNames(t *testing.T) {
	for _, n := range []string{"TESTE", "Fotos da família", "a.b-c_d", "2026"} {
		if err := checkShareName(n); err != nil {
			t.Errorf("%q recusado: %v", n, err)
		}
	}
	for _, n := range []string{"", " x", "x ", "x.", "a]b", "a\nb", "a/b", "a%U", "print$", "global", "HOMES", strings.Repeat("a", 41)} {
		if checkShareName(n) == nil {
			t.Errorf("%q aceito", n)
		}
	}
	for in, want := range map[string]string{"/mnt/usb1/TESTE": "TESTE", "/mnt/x/a[b]": "a b", "/mnt/x/.oculta": "oculta", "/mnt/x/###": "Pasta", "/mnt/homes": "Pasta"} {
		if got := suggestName(in); got != want {
			t.Errorf("suggestName(%q) = %q, quero %q", in, got, want)
		}
	}
}

func TestSharePaths(t *testing.T) {
	for _, p := range []string{"/mnt/usb1", "/mnt/usb1/TESTE", "/home/ana", "/run/media/ana/HD", "/srv/painel/jellyfin", "/dados", "/usrlocal"} {
		if err := allowedShare(p); err != nil {
			t.Errorf("%s recusado: %v", p, err)
		}
	}
	for _, p := range []string{"/", "/home", "/mnt", "/etc", "/etc/ssh", "/root/x", "/var/lib/painel-linux", "/run/x", "/mnt/a\nb", "/mnt/%U", `/mnt/a\`, "/mnt/a "} {
		if allowedShare(p) == nil {
			t.Errorf("%q aceito", p)
		}
	}
	dir := t.TempDir()
	os.Symlink("/etc", filepath.Join(dir, "atalho"))
	if _, err := sharePath(filepath.Join(dir, "atalho")); err == nil {
		t.Error("um atalho para /etc foi aceito")
	}
	os.WriteFile(filepath.Join(dir, "f"), nil, 0o600)
	if _, err := sharePath(filepath.Join(dir, "f")); err == nil {
		t.Error("um arquivo foi aceito")
	}
}

func TestShareConf(t *testing.T) {
	c := shareConf([]share{{Name: "TESTE", Path: "/mnt/usb1/TESTE", Users: []string{"ana", "rui"}, Write: true}, {Name: "Só ler", Path: "/mnt/b", Users: []string{"ana"}}})
	for _, want := range []string{"[TESTE]\n\tpath = /mnt/usb1/TESTE\n\tguest ok = no\n\tvalid users = ana rui\n", "read only = no", "[Só ler]\n\tpath = /mnt/b\n", "read only = yes"} {
		if !strings.Contains(c, want) {
			t.Errorf("falta %q em:\n%s", want, c)
		}
	}
	if strings.Contains(c, "map to guest") || strings.Contains(c, "guest ok = yes") {
		t.Errorf("convidados liberados sem pasta pública:\n%s", c)
	}
	c = shareConf([]share{{Name: "P", Path: "/mnt/p", Public: true, Owner: "ana"}, {Name: "R", Path: "/mnt/r", Users: []string{"ana"}}})
	for _, want := range []string{"map to guest = Bad User", "[P]\n\tpath = /mnt/p\n\tguest ok = yes\n\tforce user = ana\n", "[R]\n\tpath = /mnt/r\n\tguest ok = no\n\tvalid users = ana\n"} {
		if !strings.Contains(c, want) {
			t.Errorf("falta %q em:\n%s", want, c)
		}
	}
	if !hasInclude(baseConf("/etc/samba/x.conf"), "/etc/samba/x.conf") || hasInclude("# include = /a\ninclude = /b\n", "/a") {
		t.Error("hasInclude errou")
	}
	if got := sections("[global]\n\tx = [y]\n\n[A b]\n"); !slices.Equal(got, []string{"global", "A b"}) {
		t.Errorf("sections = %q", got)
	}
	if got := parseAccounts("root:x:0:0::/root:/bin/bash\nana:x:1000:1000::/h:/bin/bash\nsvc:x:1001:1001::/h:/usr/sbin/nologin\nnobody:x:65534:1::/:/bin/sh\n"); !slices.Equal(got, []string{"ana"}) {
		t.Errorf("contas = %q", got)
	}
}

func TestMeasureAndAccess(t *testing.T) {
	g := newFilesRig(t)
	g.mk("casa-ana/sub", g.ana, 0o755)
	g.file("casa-ana/a", "12345", g.ana, 0o600)
	g.file("casa-ana/sub/b", "123", g.ana, 0o600)
	v, err := measure(filepath.Join(g.dir, "casa-ana"), time.Minute)
	if u, ok := v.(fileUsage); err != nil || !ok || u.Bytes != 8 || u.Files != 2 || u.Dirs != 1 || u.Partial || u.Total == 0 {
		t.Errorf("measure = %+v, %v", v, err)
	}
	f := newFiles(nil, nil)
	for _, c := range []struct {
		u    *linuxUser
		dir  string
		want string
	}{{g.ana, "casa-ana", "write"}, {g.rui, "casa-ana", "none"}, {g.ana, "casa-rui", "read"}} {
		b, _, err := f.call(t.Context(), c.u, fileReq{Op: "access", Path: filepath.Join(g.dir, c.dir)}, nil, nil)
		var got string
		json.Unmarshal(b, &got)
		if err != nil || got != c.want {
			t.Errorf("%s em %s: %q, %v", c.u.Name, c.dir, got, err)
		}
	}
}
