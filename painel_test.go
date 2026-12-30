package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

const lsblkSample = `{"blockdevices":[
 {"name":"sda","path":"/dev/sda","type":"disk","size":100,"children":[
   {"name":"sda1","path":"/dev/sda1","type":"part","size":1,"fstype":"vfat","mountpoints":["/boot/efi"]},
   {"name":"sda2","path":"/dev/sda2","type":"part","size":99,"fstype":"ext4","uuid":"r","mountpoints":["/"]}]},
 {"name":"sdb","path":"/dev/sdb","type":"disk","size":100,"children":[
   {"name":"sdb1","path":"/dev/sdb1","type":"part","size":99,"fstype":"ext4","uuid":"d","mountpoints":["/mnt/dados"]}]},
 {"name":"sdc","path":"/dev/sdc","type":"disk","size":100,"children":[
   {"name":"sdc1","path":"/dev/sdc1","type":"part","size":99,"fstype":"swap","mountpoints":["[SWAP]"]}]},
 {"name":"sdd","path":"/dev/sdd","type":"disk","size":100,"fstype":"LVM2_member","mountpoints":[null]},
 {"name":"sde","path":"/dev/sde","type":"disk","size":100,"children":[
   {"name":"sde1","path":"/dev/sde1","type":"part","size":99,"fstype":"crypto_LUKS","mountpoints":[null],"children":[
     {"name":"cofre","path":"/dev/mapper/cofre","type":"crypt","size":98,"fstype":"ext4","mountpoints":[null]}]}]},
 {"name":"sdf","path":"/dev/sdf","type":"disk","size":100,"fstype":"btrfs","uuid":"b","mountpoints":["/mnt/pool"]},
 {"name":"sdg","path":"/dev/sdg","type":"disk","size":100,"fstype":"btrfs","uuid":"b","mountpoints":[null]},
 {"name":"sdh","path":"/dev/sdh","type":"disk","size":100,"mountpoint":null},
 {"name":"sdi","path":"/dev/sdi","type":"disk","size":100,"fstype":"ext4","mountpoint":"/home"},
 {"name":"sdj","path":"/dev/sdj","type":"disk","size":100,"fstype":"zfs_member","mountpoints":[null]}]}`

func TestProtection(t *testing.T) {
	disks, err := parseLsblk([]byte(lsblkSample))
	if err != nil {
		t.Fatal(err)
	}
	type want struct{ system, locked bool }
	wants := map[string]want{
		"sda": {true, true}, "sdb": {false, false}, "sdc": {true, true}, "sdd": {false, true}, "sde": {false, true},
		"sdf": {false, false}, "sdg": {false, true}, "sdh": {false, false}, "sdi": {true, true}, "sdj": {false, true},
	}
	u := mountedByUUID(disks)
	for _, d := range disks {
		sys, why := protection(d, "/var/lib/docker", u)
		if got := (want{sys, why != ""}); got != wants[d.Name] {
			t.Errorf("%s: %+v (%s), esperado %+v", d.Name, got, why, wants[d.Name])
		}
	}
	if _, why := protection(disks[1], "/mnt/dados/docker", u); why == "" {
		t.Error("disco com os dados do Docker deveria estar protegido")
	}
}

func TestUserMount(t *testing.T) {
	for p, want := range map[string]bool{"/mnt/a": true, "/media/u/x": true, "/": false, "/mnt": false, "/mnt/../etc": false, "/mntx/a": false, "/home": false} {
		if userMount(p) != want {
			t.Errorf("userMount(%q) != %v", p, want)
		}
	}
}

func TestFstab(t *testing.T) {
	orig := "# comentário\nUUID=r / ext4 defaults 0 1\nUUID=manual /mnt/x ext4 defaults 0 2"
	added := fstabAdd(orig, "novo", "/mnt/novo", "ext4")
	if !strings.HasPrefix(added, orig+"\n") || !strings.Contains(added, "nofail") {
		t.Fatalf("fstab alterado de forma inesperada:\n%s", added)
	}
	if has, managed := fstabHas(added, "novo"); !has || !managed {
		t.Error("linha nova não reconhecida")
	}
	if has, managed := fstabHas(added, "manual"); !has || managed {
		t.Error("linha manual não pode ser tratada como do painel")
	}
	if got := fstabRemove(added, "novo"); got != orig+"\n" {
		t.Errorf("remoção não voltou ao original: %q", got)
	}
	if got := fstabRemove(added, "manual"); got != added {
		t.Error("linha manual foi removida")
	}
}

func TestMkfsRejectsBadLabel(t *testing.T) {
	for _, l := range []string{"", "-F", "a b", "../x", "nome-comprido-demais"} {
		if _, err := mkfsCmd("exfat", l, "/dev/x"); err == nil {
			t.Errorf("aceitou o nome %q", l)
		}
	}
}

func TestAuth(t *testing.T) {
	a, err := newAuth(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	do := func(h handler, body string) (string, error) {
		v, err := h(httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if err != nil {
			return "", err
		}
		return v.(map[string]string)["token"], nil
	}
	if _, err := do(a.setup, `{"code":"errado","user":"a","password":"12345678"}`); err == nil {
		t.Fatal("aceitou código errado")
	}
	tok, err := do(a.setup, `{"code":"`+strings.ToLower(a.code)+`","user":"admin","password":"12345678"}`)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	if a.valid(r) {
		t.Error("aceitou pedido sem token")
	}
	r.Header.Set("Authorization", "Bearer "+tok)
	if !a.valid(r) {
		t.Error("recusou token válido")
	}
	if _, err := do(a.setup, `{"code":"","user":"x","password":"12345678"}`); err == nil {
		t.Error("permitiu configurar duas vezes")
	}
	// Reabrir do disco e entrar.
	b, err := newAuth(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := do(b.login, `{"user":"admin","password":"12345678"}`); err != nil {
		t.Error(err)
	}
	for range maxFails {
		do(b.login, `{"user":"admin","password":"errada"}`)
	}
	if _, err := do(b.login, `{"user":"admin","password":"12345678"}`); err == nil || err.(*httpError).code != 429 {
		t.Errorf("limite de tentativas não funcionou: %v", err)
	}
}

func TestCatalog(t *testing.T) {
	apps, skipped, err := parseCatalog(catalogJSON)
	if err != nil || len(skipped) > 0 {
		t.Fatal(err, skipped)
	}
	js, _ := os.ReadFile("web/app.js")
	for _, a := range apps {
		if !strings.Contains(string(js), " "+a.Icon+": '") {
			t.Errorf("%s: ícone %s não existe", a.ID, a.Icon)
		}
		// Sem tela, sem porta para escolher; com porta escolhida, tem que haver tela.
		if a.Port == 0 && strings.Contains(a.YAML, "{{PORT}}") {
			t.Errorf("%s: usa PORT mas não informa a porta padrão", a.ID)
		}
		if a.Media != strings.Contains(a.YAML, "{{MEDIA}}") {
			t.Errorf("%s: media não combina com o yaml", a.ID)
		}
		for _, f := range a.Fields {
			if !strings.Contains(a.YAML, `"{{`+f.Key+`}}"`) {
				t.Errorf("%s: o campo %s precisa aparecer entre aspas duplas no yaml", a.ID, f.Key)
			}
		}
	}
}

func TestParseCatalogSkipsBadApps(t *testing.T) {
	ok := `{"id":"bom","title":"Bom","category":"X","yaml":"a: {{PORT}}","arch":["amd64"]}`
	apps, skipped, err := parseCatalog([]byte(`[` + ok + `,` + ok + `,
		{"id":"../x","title":"a","category":"X","yaml":"a","arch":["amd64"]},
		{"id":"campo","title":"a","category":"X","yaml":"{{NADA}}","arch":["amd64"]},
		{"id":"link","title":"a","category":"X","yaml":"a","arch":["amd64"],"path":"@evil.com"},
		{"id":"tipo","port":"oitenta"},
		{"id":"futuro","format":99,"yaml":{"novo":true}}]`))
	if err != nil || len(apps) != 1 || apps[0].ID != "bom" || len(skipped) != 6 {
		t.Fatalf("%v %v %v", apps, skipped, err)
	}
	for _, b := range []string{``, `<html>`, `{}`, `[]`, `[{"id":"x"}]`} {
		if _, _, err := parseCatalog([]byte(b)); err == nil {
			t.Errorf("aceitou %q", b)
		}
	}
}

func TestCatalogRefresh(t *testing.T) {
	list := func(id string) string {
		return `[{"id":"` + id + `","title":"T","category":"X","yaml":"a","arch":["amd64"]}]`
	}
	body, code, hits304 := list("um"), 200, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := `"` + strings.ReplaceAll(body[:min(len(body), 20)], `"`, "") + `"`
		if code == 200 && r.Header.Get("If-None-Match") == tag {
			hits304++
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", tag)
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	file := t.TempDir() + "/catalog.json"
	first := func(c *catalog) string { return c.apps[0].ID }

	c := newCatalog(file, srv.URL)
	if len(c.apps) < 2 {
		t.Fatal("deveria começar com a lista interna")
	}
	if _, err := c.get(nil); err != nil || first(c) != "um" {
		t.Fatalf("não buscou a lista: %v %s", err, first(c))
	}
	if err := c.refresh(t.Context()); err != nil || hits304 != 1 {
		t.Errorf("deveria aproveitar o ETag: %v, %d", err, hits304)
	}
	for _, bad := range []struct {
		code int
		body string
	}{{500, list("x")}, {200, "<html>"}, {200, "[]"}, {200, strings.Repeat(" ", maxCatalog+1)}} {
		code, body = bad.code, bad.body
		if err := c.refresh(t.Context()); err == nil || first(c) != "um" || c.err == "" {
			t.Errorf("lista ruim (%d) substituiu a boa", bad.code)
		}
	}
	srv.Close()
	// Sem rede, reabrir usa a cópia em disco.
	if d := newCatalog(file, srv.URL); first(d) != "um" || d.updated.IsZero() {
		t.Error("não usou a cópia em disco")
	}
	// Outro endereço, busca desligada ou outra versão do painel: usa a interna.
	if first(newCatalog(file, "http://outro")) == "um" || first(newCatalog(file, "off")) == "um" {
		t.Error("usou a cópia de outro endereço")
	}
	old := version
	version = "nova"
	defer func() { version = old }()
	if first(newCatalog(file, srv.URL)) == "um" {
		t.Error("depois de atualizar o painel, uma cópia velha escondeu a lista nova")
	}
}

func TestDemux(t *testing.T) {
	in := []byte("\x01\x00\x00\x00\x00\x00\x00\x03oi\n\x02\x00\x00\x00\x00\x00\x00\x02ab")
	if got := string(demux(in)); got != "oi\nab" {
		t.Errorf("%q", got)
	}
}
