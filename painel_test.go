package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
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

func testServer(t *testing.T) *server {
	t.Helper()
	users := map[string]*linuxUser{
		"chefe": {Name: "chefe", UID: 1000, Admin: true},
		"dock":  {Name: "dock", UID: 1001, Groups: []uint32{1001, 4242}},
		"comum": {Name: "comum", UID: 1002, Groups: []uint32{1002}},
	}
	a := newAuth()
	a.password = func(name, pw string) (bool, error) { return pw == "certa", nil }
	a.lookup = func(name string) (*linuxUser, error) {
		if u := users[name]; u != nil {
			return u, nil
		}
		return nil, errNoUser
	}
	sock := filepath.Join(t.TempDir(), "docker.sock")
	d := newDocker(sock)
	return &server{auth: a, docker: d, terminals: newTerminals(), jobs: newJobs(), system: &system{},
		apps: &apps{dir: t.TempDir(), docker: d}, storage: &storage{docker: d, fstab: "/dev/null"}}
}

func login(a *auth, name, pw string) (string, error) {
	v, err := a.login(httptest.NewRequest("POST", "/", strings.NewReader(`{"user":"`+name+`","password":"`+pw+`"}`)))
	if err != nil {
		return "", err
	}
	return v.(map[string]string)["token"], nil
}

func withToken(tok string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}

func TestAuth(t *testing.T) {
	a := testServer(t).auth
	if a.user(httptest.NewRequest("GET", "/", nil)) != nil {
		t.Error("aceitou pedido sem token")
	}
	tok, err := login(a, "comum", "certa")
	if err != nil {
		t.Fatal(err)
	}
	if u := a.user(withToken(tok)); u == nil || u.Name != "comum" {
		t.Fatalf("usuário da sessão: %+v", u)
	}
	for _, n := range []string{"ninguem", "-comum", "a:b", "../x"} {
		if _, err := login(a, n, "certa"); err == nil {
			t.Errorf("entrou como %q", n)
		}
	}
	// Trocar a senha no Linux derruba as sessões antigas.
	a.users = map[string]cachedUser{}
	a.lookup = func(string) (*linuxUser, error) {
		return &linuxUser{Name: "comum", secret: [32]byte{1}}, nil
	}
	if a.user(withToken(tok)) != nil {
		t.Error("sessão continuou valendo depois da troca de senha")
	}
}

// Quem tem uma conta não pode usá-la para testar a senha dos outros sem limite.
func TestLoginLimit(t *testing.T) {
	a := testServer(t).auth
	for i := range maxFails {
		if _, err := login(a, "chefe", "errada"); err.(*httpError).code != 403 {
			t.Fatalf("tentativa %d: %v", i, err)
		}
		if i < maxFails-1 {
			if _, err := login(a, "comum", "certa"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := login(a, "chefe", "certa"); err == nil || err.(*httpError).code != 429 {
		t.Errorf("limite de tentativas não funcionou: %v", err)
	}
}

func TestPermissions(t *testing.T) {
	s := testServer(t)
	if err := os.WriteFile(s.docker.socket, nil, 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(s.docker.socket, -1, 4242); err != nil {
		t.Skip("precisa de root para mudar o grupo do socket")
	}
	_ = os.Chmod(s.docker.socket, 0o660)
	h := s.routes()
	for _, c := range []struct {
		path               string
		chefe, dock, comum bool
	}{
		{"GET /api/me", true, true, true},
		{"GET /api/system", true, true, true},
		{"GET /api/docker/containers", true, true, false},
		{"GET /api/apps", true, true, false},
		{"POST /api/apps", true, true, false},
		{"POST /api/storage/mount", true, false, false},
		{"POST /api/storage/format", true, false, false},
		{"GET /api/storage/sda/smart", true, false, false},
	} {
		for name, want := range map[string]bool{"chefe": c.chefe, "dock": c.dock, "comum": c.comum} {
			tok, err := login(s.auth, name, "certa")
			if err != nil {
				t.Fatal(err)
			}
			method, path, _ := strings.Cut(c.path, " ")
			r := httptest.NewRequest(method, path, strings.NewReader("x"))
			r.Header.Set("Authorization", "Bearer "+tok)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if (w.Code != 403) != want {
				t.Errorf("%s como %s: %d", c.path, name, w.Code)
			}
		}
	}
}

func TestParsePasswd(t *testing.T) {
	u, err := parsePasswd("ana:x:1000:1001:Ana,,,:/home/ana:/bin/bash", "ana")
	if err != nil || u.UID != 1000 || u.GID != 1001 || u.Home != "/home/ana" || u.Shell != "/bin/bash" {
		t.Errorf("%+v %v", u, err)
	}
	if _, err := parsePasswd("root:x:0:0:root:/root:/bin/bash", "0"); err == nil {
		t.Error("aceitou uid no lugar do nome")
	}
}

func TestCatalog(t *testing.T) {
	var c []struct{ ID, Title, YAML, Icon string }
	if err := json.Unmarshal(catalogJSON, &c); err != nil {
		t.Fatal(err)
	}
	js, _ := os.ReadFile("web/app.js")
	ph := regexp.MustCompile(`{{(\w+)}}`)
	for _, a := range c {
		if !reApp.MatchString(a.ID) {
			t.Errorf("id inválido: %s", a.ID)
		}
		if !strings.Contains(string(js), "  "+a.Icon+": '") && !strings.Contains(string(js), " "+a.Icon+": '") {
			t.Errorf("%s: ícone %s não existe", a.ID, a.Icon)
		}
		for _, m := range ph.FindAllStringSubmatch(a.YAML, -1) {
			if !strings.Contains("PORT DATA MEDIA SECRET TZ", m[1]) {
				t.Errorf("%s: campo desconhecido %s", a.ID, m[1])
			}
		}
	}
}

func TestDemux(t *testing.T) {
	in := []byte("\x01\x00\x00\x00\x00\x00\x00\x03oi\n\x02\x00\x00\x00\x00\x00\x00\x02ab")
	if got := string(demux(in)); got != "oi\nab" {
		t.Errorf("%q", got)
	}
}

func TestMetrics(t *testing.T) {
	const stat = "cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 50 0 50 350 50 0 0 0\ncpu2 50 0 50 350 50 0 0 0\nintr 1 2 3 4 5\n"
	all, names, cores := parseCPU(stat)
	if all != (cpuTime{800, 1000}) || len(names) != 2 || names[1] != "cpu2" || cores["cpu0"] != (cpuTime{400, 500}) {
		t.Errorf("cpu: %+v %v %+v", all, names, cores)
	}
	if v := (cpuTime{850, 1200}).busy(all); v != 75 {
		t.Errorf("uso = %v, esperado 75", v)
	}
	if v := all.busy(all); v != 0 {
		t.Errorf("sem tempo decorrido, uso = %v", v)
	}

	m := parseMem("MemTotal: 1000 kB\nMemFree: 200 kB\nMemAvailable: 600 kB\nSwapTotal: 100 kB\nSwapFree: 75 kB\n")
	if m != (memInfo{1000 << 10, 400 << 10, 400 << 10, 100 << 10, 25 << 10}) {
		t.Errorf("memória: %+v", m)
	}
	// O livre pode passar do disponível quando a reserva do kernel é grande.
	if m := parseMem("MemTotal: 100 kB\nMemFree: 90 kB\nMemAvailable: 80 kB\n"); m.cache != 0 {
		t.Errorf("cache = %d", m.cache)
	}

	const ds = "8 0 sda 9 0 10 0 9 0 20 0 0 0 0\n8 1 sda1 9 0 10 0 9 0 20 0 0 0 0\n253 0 dm-0 9 0 10 0 9 0 20 0 0 0 0\n"
	if r, w := parseDiskstats(ds, func(n string) bool { return n == "sda" }); r != 5120 || w != 10240 {
		t.Errorf("disco: %d lidos, %d gravados", r, w)
	}

	var h history
	for i := range histLen + 10 {
		h.add(time.UnixMilli(int64(i)), &sysInfo{})
	}
	if len(h.Time) != histLen || len(h.Write) != histLen || h.Time[histLen-1] != histLen+9 {
		t.Errorf("histórico com %d amostras", len(h.Time))
	}
}
