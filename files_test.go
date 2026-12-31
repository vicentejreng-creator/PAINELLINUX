package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// O auxiliar é o próprio binário, então o binário de teste também precisa saber
// se comportar como ele.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == helperArg {
		helperMain()
		return
	}
	os.Exit(m.Run())
}

type filesRig struct {
	t        *testing.T
	srv      *httptest.Server
	dir      string
	ana, rui *linuxUser
}

func newFilesRig(t *testing.T) *filesRig {
	if os.Geteuid() != 0 {
		t.Skip("precisa de root para trocar de usuário")
	}
	dir := t.TempDir()
	for p := dir; p != "/tmp" && p != "/"; p = filepath.Dir(p) {
		os.Chmod(p, 0o755)
	}
	g := &filesRig{t: t, dir: dir,
		ana: &linuxUser{Name: "ana", UID: 61001, GID: 61001, Groups: []uint32{61001, 61100}},
		rui: &linuxUser{Name: "rui", UID: 61002, GID: 61002, Groups: []uint32{61002}}}
	users := map[string]*linuxUser{"Bearer ana": g.ana, "Bearer rui": g.rui,
		"Bearer eva": {Name: "eva", UID: 61003, GID: 61003, Groups: []uint32{61003}, Admin: true}}
	js := newJobs()
	f := newFiles(func(r *http.Request) *linuxUser { return users[r.Header.Get("Authorization")] }, js)
	mux := http.NewServeMux()
	for p, h := range map[string]handler{"GET /api/files": f.list, "GET /api/files/text": f.text,
		"POST /api/files/mkdir": f.change("mkdir"), "POST /api/files/rename": f.change("rename"), "POST /api/files/chmod": f.change("chmod"),
		"POST /api/files/transfer": f.transfer, "POST /api/files/delete": f.remove, "POST /api/files/ticket": f.ticket, "GET /api/jobs/{id}": js.get} {
		mux.HandleFunc(p, wrap(h))
	}
	for p, h := range map[string]handler{"GET /api/files/trash": f.trash, "POST /api/files/trash/restore": f.trashJob("trash-restore", ""),
		"POST /api/files/trash/purge": f.trashJob("trash-purge", ""), "POST /api/files/unzip": f.unzip} {
		mux.HandleFunc(p, wrap(h))
	}
	mux.HandleFunc("GET /api/files/search", f.search)
	mux.HandleFunc("PUT /api/files/content", f.upload)
	mux.HandleFunc("GET /api/files/raw/{ticket}/{name}", f.raw)
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	g.mk("casa-ana", g.ana, 0o700)
	g.mk("casa-rui", g.rui, 0o755)
	g.ana.Home, g.rui.Home, f.rootHome = dir+"/casa-ana", dir+"/casa-rui", g.mk("casa-root", &linuxUser{}, 0o700)
	return g
}

func (g *filesRig) mk(name string, u *linuxUser, mode os.FileMode) string {
	p := filepath.Join(g.dir, name)
	os.MkdirAll(p, 0o755)
	os.Chmod(p, mode)
	os.Chown(p, int(u.UID), int(u.GID))
	return p
}

func (g *filesRig) file(name, text string, u *linuxUser, mode os.FileMode) string {
	p := filepath.Join(g.dir, name)
	os.WriteFile(p, []byte(text), 0o600)
	os.Chown(p, int(u.UID), int(u.GID))
	os.Chmod(p, mode)
	return p
}

func (g *filesRig) want(code int, who, method, path, body string) string {
	g.t.Helper()
	r, _ := http.NewRequest(method, g.srv.URL+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+who)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		g.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != code {
		g.t.Fatalf("%s %s %s: %d, esperado %d: %s", who, method, path, res.StatusCode, code, b)
	}
	return string(b)
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func (g *filesRig) job(who, path string, body any) (state, msg string) {
	g.t.Helper()
	var j struct{ Job, State, Error string }
	json.Unmarshal([]byte(g.want(200, who, "POST", path, asJSON(body))), &j)
	if j.Job == "" {
		g.t.Fatal("nenhuma tarefa criada")
	}
	for range 200 {
		json.Unmarshal([]byte(g.want(200, who, "GET", "/api/jobs/"+j.Job, "")), &j)
		if j.State != "running" {
			return j.State, j.Error
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.t.Fatal("tarefa não terminou")
	return "", ""
}

func at(p string) string { return "path=" + url.QueryEscape(p) }

func TestFilesFollowLinuxPermissions(t *testing.T) {
	g := newFilesRig(t)
	secret := g.file("casa-ana/segredo.txt", "da ana", g.ana, 0o600)
	group := g.file("casa-rui/grupo.txt", "do grupo", &linuxUser{UID: 61002, GID: 61100}, 0o640)
	pub := g.file("casa-rui/publico.txt", "de todos", g.rui, 0o644)

	g.want(401, "ninguem", "GET", "/api/files?"+at(g.dir), "")
	g.want(200, "ana", "GET", "/api/files?"+at(g.dir+"/casa-ana"), "")
	g.want(403, "rui", "GET", "/api/files?"+at(g.dir+"/casa-ana"), "")
	g.want(403, "rui", "GET", "/api/files/text?"+at(secret), "")
	g.want(403, "rui", "POST", "/api/files/ticket", asJSON(map[string]any{"paths": []string{secret}}))
	g.want(200, "ana", "GET", "/api/files/text?"+at(group), "") // pelo grupo suplementar
	g.want(200, "ana", "GET", "/api/files/text?"+at(pub), "")
	g.want(403, "ana", "PUT", "/api/files/content?conflict=replace&"+at(pub), "x")
	g.want(403, "ana", "POST", "/api/files/mkdir", asJSON(map[string]any{"path": g.dir + "/casa-rui/nova"}))
	g.want(403, "ana", "POST", "/api/files/rename", asJSON(map[string]any{"path": pub, "name": "outro"}))
	if st, _ := g.job("ana", "/api/files/delete", map[string]any{"paths": []string{pub}}); st != "error" {
		t.Error("ana apagou um arquivo do rui")
	}
	if _, err := os.Stat(pub); err != nil {
		t.Error(err)
	}

	// Modo administrador só para quem tem sudo, e só quando pedido.
	g.want(403, "rui", "GET", "/api/files?admin=1&"+at(g.dir+"/casa-ana"), "")
	g.want(403, "eva", "GET", "/api/files?"+at(g.dir+"/casa-ana"), "")
	g.want(200, "eva", "GET", "/api/files?admin=1&"+at(g.dir+"/casa-ana"), "")

	// O que é criado pertence ao usuário, e não ao root.
	g.want(200, "ana", "PUT", "/api/files/content?parents=1&"+at(g.dir+"/casa-ana/a/b.txt"), "oi")
	st, err := os.Stat(g.dir + "/casa-ana/a/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	if s := st.Sys().(*syscall.Stat_t); s.Uid != 61001 || s.Gid != 61001 || st.Mode().Perm() != 0o644 {
		t.Errorf("dono %d:%d, modo %v", s.Uid, s.Gid, st.Mode())
	}
}

func TestFilesWrite(t *testing.T) {
	g := newFilesRig(t)
	home := g.dir + "/casa-ana"
	p := g.file("casa-ana/nota.txt", "um", g.ana, 0o640)
	g.want(409, "ana", "PUT", "/api/files/content?"+at(p), "dois")
	if out := g.want(200, "ana", "PUT", "/api/files/content?conflict=rename&"+at(p), "dois"); !strings.Contains(out, "nota (2).txt") {
		t.Error(out)
	}
	g.want(200, "ana", "PUT", "/api/files/content?conflict=replace&"+at(p), "tres")
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Errorf("substituir mudou as permissões: %v", st.Mode())
	}

	// Edição com conferência de alteração por outro programa.
	var txt struct{ Text, MTime string }
	json.Unmarshal([]byte(g.want(200, "ana", "GET", "/api/files/text?"+at(p), "")), &txt)
	if txt.Text != "tres" {
		t.Error(txt.Text)
	}
	g.want(200, "ana", "PUT", "/api/files/content?mtime="+txt.MTime+"&"+at(p), "4")
	if b, _ := os.ReadFile(p); string(b) != "4" {
		t.Errorf("%q", b)
	}
	g.want(409, "ana", "PUT", "/api/files/content?mtime=123&"+at(p), "cinco")

	g.want(200, "ana", "POST", "/api/files/chmod", asJSON(map[string]any{"path": p, "mode": 0o600}))
	g.want(409, "ana", "POST", "/api/files/rename", asJSON(map[string]any{"path": p, "name": "nota (2).txt"}))
	g.want(400, "ana", "POST", "/api/files/rename", asJSON(map[string]any{"path": p, "name": "../fora"}))
	g.want(400, "ana", "GET", "/api/files?path=relativo", "")
	syscall.Mkfifo(home+"/fila", 0o666)
	g.want(400, "ana", "GET", "/api/files/text?"+at(home+"/fila"), "") // não pode travar

	if left, _ := filepath.Glob(home + "/.painel-*"); len(left) > 0 {
		t.Errorf("sobraram temporários: %v", left)
	}
}

func TestFilesTransfer(t *testing.T) {
	g := newFilesRig(t)
	home := g.dir + "/casa-ana"
	g.mk("casa-ana/origem", g.ana, 0o755)
	g.mk("casa-ana/destino", g.ana, 0o755)
	g.file("casa-ana/origem/a.txt", "novo", g.ana, 0o644)
	os.Symlink("a.txt", home+"/origem/link")
	body := func(move bool, conflict string) map[string]any {
		return map[string]any{"paths": []string{home + "/origem"}, "path": home + "/destino", "move": move, "conflict": conflict}
	}
	read := func(p string) string { b, _ := os.ReadFile(home + "/" + p); return string(b) }
	if st, e := g.job("ana", "/api/files/transfer", body(false, "")); st != "ok" || read("destino/origem/a.txt") != "novo" {
		t.Fatal(st, e)
	}
	if l, _ := os.Readlink(home + "/destino/origem/link"); l != "a.txt" {
		t.Errorf("link virou %q", l)
	}
	if out := g.want(200, "ana", "POST", "/api/files/transfer", asJSON(body(true, ""))); !strings.Contains(out, `"conflicts":["origem"]`) {
		t.Error(out)
	}
	g.file("casa-ana/origem/a.txt", "mais novo", g.ana, 0o644)
	g.file("casa-ana/destino/origem/so-destino.txt", "fica", g.ana, 0o644)
	if st, e := g.job("ana", "/api/files/transfer", body(true, "replace")); st != "ok" {
		t.Fatal(e)
	}
	if read("destino/origem/a.txt") != "mais novo" || read("destino/origem/so-destino.txt") != "fica" {
		t.Error("a união das pastas falhou")
	}
	if _, err := os.Lstat(home + "/origem"); err == nil {
		t.Error("a origem continuou depois de mover")
	}
	inside := map[string]any{"paths": []string{home + "/destino"}, "path": home + "/destino/origem", "conflict": "rename"}
	if st, _ := g.job("ana", "/api/files/transfer", inside); st != "error" {
		t.Error("copiou a pasta para dentro dela mesma")
	}
	same := map[string]any{"paths": []string{home + "/destino"}, "path": home}
	if st, e := g.job("ana", "/api/files/transfer", same); st != "ok" || read("destino (2)/origem/a.txt") != "mais novo" {
		t.Error("cópia na mesma pasta", e)
	}
	if st, e := g.job("ana", "/api/files/delete", map[string]any{"paths": []string{home + "/destino (2)"}}); st != "ok" {
		t.Error(e)
	}
}

// Confere só a decisão: nada é apagado neste teste.
func TestGuardPath(t *testing.T) {
	for _, p := range []string{"/", "/etc", "/usr", "/proc", "/home"} {
		if guardPath(p, "excluir") == nil {
			t.Errorf("%s deveria ser protegido", p)
		}
	}
	link := filepath.Join(t.TempDir(), "raiz")
	os.Symlink("/", link)
	if guardPath(link+"/etc", "excluir") == nil {
		t.Error("um atalho contornou a proteção")
	}
	for _, m := range mountPoints() {
		if m[0] != "/" && guardPath(m[0], "excluir") == nil {
			t.Errorf("%s tem um disco montado e deveria ser protegido", m[0])
		}
	}
	if err := guardPath(filepath.Join(t.TempDir(), "comum"), "excluir"); err != nil {
		t.Error(err)
	}
}

func TestMoveBetweenDisks(t *testing.T) {
	g := newFilesRig(t)
	other, err := os.MkdirTemp("/dev/shm", "painel-")
	if err != nil {
		t.Skip("sem /dev/shm")
	}
	defer os.RemoveAll(other)
	os.Chown(other, 61001, 61001)
	src := g.mk("casa-ana/viagem", g.ana, 0o750)
	g.file("casa-ana/viagem/foto", "dados", g.ana, 0o600)
	if st, e := g.job("ana", "/api/files/transfer", map[string]any{"paths": []string{src}, "path": other, "move": true}); st != "ok" {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(other + "/viagem/foto"); string(b) != "dados" {
		t.Error("conteúdo perdido")
	}
	if _, err := os.Stat(src); err == nil {
		t.Error("origem não foi removida")
	}
}

func TestFilesDownload(t *testing.T) {
	g := newFilesRig(t)
	link := func(path string) string {
		t.Helper()
		var v struct{ URL string }
		json.Unmarshal([]byte(g.want(200, "ana", "POST", "/api/files/ticket", asJSON(map[string]any{"paths": []string{path}}))), &v)
		return v.URL
	}
	get := func(u, rng string) (*http.Response, []byte) {
		r, _ := http.NewRequest("GET", g.srv.URL+u, nil)
		if rng != "" {
			r.Header.Set("Range", rng)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, b
	}
	page := g.file("casa-ana/página.html", "<script>1</script>", g.ana, 0o600)
	res, b := get(link(page)+"?ver=1", "")
	if string(b) != "<script>1</script>" || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") || res.Header.Get("Content-Type") != "application/octet-stream" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("HTML pode rodar no painel: %v %s", res.Header, b)
	}
	video := g.file("casa-ana/v.mp4", "0123456789", g.ana, 0o600)
	if res, b := get(link(video)+"?ver=1", "bytes=2-4"); res.StatusCode != 206 || string(b) != "234" || res.Header.Get("Content-Type") != "video/mp4" {
		t.Errorf("%d %q %v", res.StatusCode, b, res.Header)
	}
	if res, _ := get("/api/files/raw/inventado/v.mp4", ""); res.StatusCode != 404 {
		t.Error("aceitou ticket inventado")
	}
	g.mk("casa-ana/fechada", g.rui, 0o700)
	res, b = get(link(g.dir+"/casa-ana"), "")
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(res.StatusCode, err)
	}
	names := ""
	for _, f := range z.File {
		names += f.Name + "\n"
	}
	if !strings.Contains(names, "casa-ana/v.mp4") || !strings.Contains(names, "NAO-INCLUIDOS.txt") {
		t.Error(names)
	}
}
