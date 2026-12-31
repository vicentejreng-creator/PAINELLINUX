package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type trashView struct {
	Items []trashEntry
	Bytes int64
}

func (g *filesRig) trash(who, query string) (v trashView) {
	g.t.Helper()
	json.Unmarshal([]byte(g.want(200, who, "GET", "/api/files/trash"+query, "")), &v)
	return
}

func (g *filesRig) must(who, path string, body any) {
	g.t.Helper()
	if st, e := g.job(who, path, body); st != "ok" {
		g.t.Fatalf("%s %v: %s", path, body, e)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestTrash(t *testing.T) {
	g := newFilesRig(t)
	p := g.file("casa-ana/50% relatório?.txt", "um", g.ana, 0o640)
	one := map[string]any{"paths": []string{p}}
	g.must("ana", "/api/files/delete", one)
	g.file("casa-ana/50% relatório?.txt", "dois", g.ana, 0o640)
	g.must("ana", "/api/files/delete", one)
	v := g.trash("ana", "")
	if len(v.Items) != 2 || exists(p) || v.Items[0].Path != p || v.Items[0].Name != filepath.Base(p) || v.Bytes != 6 || time.Since(time.UnixMilli(v.Items[0].At)).Abs() > time.Minute {
		t.Fatalf("%+v", v)
	}
	if st, _ := os.Stat(g.dir + "/casa-ana/.local/share/Trash"); st.Mode().Perm() != 0o700 || st.Sys().(*syscall.Stat_t).Uid != 61001 {
		t.Error("lixeira aberta para outros")
	}
	files := []string{v.Items[0].File, v.Items[1].File}
	// Ninguém mexe na lixeira do outro, nem usa a rota para excluir fora dela.
	for who, path := range map[string]string{"rui": files[0], "ana": g.file("casa-ana/fica", "x", g.ana, 0o600)} {
		for _, op := range []string{"restore", "purge"} {
			if st, _ := g.job(who, "/api/files/trash/"+op, map[string]any{"paths": []string{path}}); st != "error" || !exists(path) {
				t.Error(who, op, path)
			}
		}
	}
	g.want(400, "ana", "POST", "/api/files/trash/purge", "{}")
	// Volta mesmo se a pasta de origem sumiu; o segundo ganha um número.
	g.must("ana", "/api/files/trash/restore", map[string]any{"paths": files})
	if !exists(p) || !exists(g.dir+"/casa-ana/50% relatório? (2).txt") || len(g.trash("ana", "").Items) != 0 {
		t.Error("restauração")
	}
	g.mk("casa-ana/x/y", g.ana, 0o755)
	os.Chown(g.dir+"/casa-ana/x", 61001, 61001)
	deep := g.file("casa-ana/x/y/z", "z", g.ana, 0o600)
	g.must("ana", "/api/files/delete", map[string]any{"paths": []string{deep}})
	os.RemoveAll(g.dir + "/casa-ana/x")
	g.must("ana", "/api/files/trash/restore", map[string]any{"paths": []string{g.trash("ana", "").Items[0].File}})
	if !exists(deep) {
		t.Error("pasta de origem não foi recriada")
	}

	// Pasta somente leitura do próprio usuário entra e sai da lixeira.
	ro := g.mk("casa-ana/ro", g.ana, 0o755)
	g.file("casa-ana/ro/a", "a", g.ana, 0o444)
	g.mk("casa-ana/ro/b", g.ana, 0o555)
	g.file("casa-ana/ro/b/c", "c", g.ana, 0o444)
	g.must("ana", "/api/files/delete", map[string]any{"paths": []string{ro}})
	g.must("ana", "/api/files/delete", map[string]any{"paths": []string{p}, "forever": true})
	if v := g.trash("ana", ""); len(v.Items) != 1 || v.Items[0].Size != 2 {
		t.Errorf("excluir de vez passou pela lixeira: %+v", v)
	}
	g.must("ana", "/api/files/trash/purge", map[string]any{"all": true})
	if v := g.trash("ana", ""); len(v.Items) != 0 {
		t.Errorf("%+v", v)
	}
	if left, _ := filepath.Glob(g.dir + "/casa-ana/.local/share/Trash/*/*"); len(left) > 0 {
		t.Error("sobras", left)
	}
	// A lixeira não pode ser jogada nela mesma.
	if st, _ := g.job("ana", "/api/files/delete", map[string]any{"paths": []string{g.dir + "/casa-ana/.local"}}); st != "error" {
		t.Error("lixeira dentro dela mesma")
	}
	// No modo administrador, vai para a lixeira do root e volta com o mesmo dono.
	q := g.file("casa-ana/dela", "x", g.ana, 0o600)
	g.must("eva", "/api/files/delete?admin=1", map[string]any{"paths": []string{q}})
	v = g.trash("eva", "?admin=1")
	if len(v.Items) != 1 || len(g.trash("ana", "").Items) != 0 {
		t.Fatalf("%+v", v)
	}
	g.must("eva", "/api/files/trash/restore?admin=1", map[string]any{"paths": []string{v.Items[0].File}})
	if st, err := os.Stat(q); err != nil || st.Sys().(*syscall.Stat_t).Uid != 61001 {
		t.Error("dono perdido", err)
	}
}

// Em outro disco cuja raiz é do root, o painel abre a lixeira para o usuário.
func TestTrashOnOtherDisk(t *testing.T) {
	g := newFilesRig(t)
	top := g.mk("disco dois", &linuxUser{}, 0o755)
	if err := syscall.Mount("tmpfs", top, "tmpfs", 0, "mode=755"); err != nil {
		t.Skip("sem permissão para montar")
	}
	defer syscall.Unmount(top, syscall.MNT_DETACH)
	g.mk("disco dois/TESTE", g.ana, 0o755)
	p := g.file("disco dois/TESTE/foto", "f", g.ana, 0o644)
	if g.must("ana", "/api/files/delete", map[string]any{"paths": []string{p}}); !exists(top + "/.Trash-61001/files/foto") {
		t.Fatal("não ficou no mesmo disco")
	}
	if b, _ := os.ReadFile(top + "/.Trash-61001/info/foto.trashinfo"); !strings.Contains(string(b), "Path=TESTE/foto\n") {
		t.Errorf("%s", b)
	}
	v := g.trash("ana", "")
	if len(v.Items) != 1 || v.Items[0].Path != p {
		t.Fatalf("%+v", v)
	}
	// Um arquivo de informações adulterado não leva nada para fora do disco.
	info := top + "/.Trash-61001/info/foto.trashinfo"
	for _, bad := range []string{"../../fora", "/etc/fora", ""} {
		os.WriteFile(info, []byte("[Trash Info]\nPath="+bad+"\n"), 0o600)
		if got := g.trash("ana", "").Items[0].Path; got != "" {
			t.Errorf("%q virou %q", bad, got)
		}
	}
	// Um atalho no lugar da lixeira de outro usuário é recusado.
	os.Symlink(g.dir+"/casa-rui", top+"/.Trash-0")
	q := g.file("disco dois/TESTE/b", "b", g.ana, 0o644)
	if st, _ := g.job("eva", "/api/files/delete?admin=1", map[string]any{"paths": []string{q}}); st != "error" || !exists(q) {
		t.Error("usou uma lixeira falsa")
	}
}

func (g *filesRig) search(who string, q url.Values) (paths []string, st searchState) {
	g.t.Helper()
	for l := range strings.Lines(g.want(200, who, "GET", "/api/files/search?"+q.Encode(), "")) {
		var e foundEntry
		if json.Unmarshal([]byte(l), &e); e.Path != "" {
			paths = append(paths, e.Path)
		} else {
			json.Unmarshal([]byte(l), &st)
		}
	}
	return
}

func TestSearch(t *testing.T) {
	g := newFilesRig(t)
	mine := g.file("casa-ana/Férias em Março.JPG", "", g.ana, 0o600)
	g.file("casa-ana/.ferias", "", g.ana, 0o600)
	pub := g.file("casa-rui/ferias.txt", "", g.rui, 0o600)
	g.mk("casa-rui/ferias fechada", g.rui, 0o700)
	hid := g.file("casa-rui/ferias fechada/ferias secreta", "", g.rui, 0o644)
	all := func(who string, extra ...string) (string, searchState) {
		q := url.Values{"path": {g.dir}, "q": {"FERIAS"}}
		for i := 0; i < len(extra); i += 2 {
			q.Set(extra[i], extra[i+1])
		}
		l, st := g.search(who, q)
		return strings.Join(l, "\n"), st
	}
	got, st := all("ana")
	if !strings.Contains(got, mine) || !strings.Contains(got, pub) || strings.Contains(got, "secreta") || strings.Contains(got, "/.ferias") || !st.Done || st.Denied == 0 {
		t.Errorf("ana: %s %+v", got, st)
	}
	if got, _ := all("rui"); strings.Contains(got, mine) || !strings.Contains(got, hid) {
		t.Errorf("rui: %s", got)
	}
	if got, _ := all("eva", "admin", "1", "hidden", "1"); !strings.Contains(got, mine) || !strings.Contains(got, hid) || !strings.Contains(got, "/.ferias") {
		t.Errorf("eva: %s", got)
	}
	if got, _ := all("ana", "q", "marco férias"); got != mine {
		t.Error("palavras", got)
	}
	if got, _ := all("ana", "q", "*.jpg"); got != mine {
		t.Error("modelo", got)
	}
	g.must("ana", "/api/files/delete", map[string]any{"paths": []string{mine}})
	if got, _ := all("ana", "hidden", "1"); strings.Contains(got, "Março") {
		t.Error("achou item da lixeira")
	}
	g.want(403, "rui", "GET", "/api/files/search?q=a&admin=1", "")
	g.want(403, "rui", "GET", "/api/files/search?q=a&"+at(g.dir+"/casa-ana"), "")
	g.want(400, "ana", "GET", "/api/files/search?q=+", "")
	// Sem pasta, começa pela pasta pessoal e não repete nada.
	os.WriteFile(g.dir+"/casa-ana/alvo-unico-7731", nil, 0o644)
	if l, st := g.search("ana", url.Values{"q": {"alvo-unico-7731"}}); len(l) != 1 || !st.Done {
		t.Error(l, st)
	}
}

func TestUnzip(t *testing.T) {
	g := newFilesRig(t)
	home := g.dir + "/casa-ana"
	mk := func(name string, fill func(*zip.Writer)) string {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		fill(z)
		z.Close()
		return g.file("casa-ana/"+name, b.String(), g.ana, 0o600)
	}
	add := func(z *zip.Writer, name, text string) { w, _ := z.Create(name); io.WriteString(w, text) }
	run := func(p string) (string, string) { return g.job("ana", "/api/files/unzip", map[string]any{"path": p}) }
	many := mk("fotos.zip", func(z *zip.Writer) {
		add(z, "a.txt", "um")
		add(z, "sub/b.txt", "dois")
		h := &zip.FileHeader{Name: "link"}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := z.CreateHeader(h)
		io.WriteString(w, "/etc")
		w, _ = z.CreateHeader(&zip.FileHeader{Name: "f\x82rias.txt", NonUTF8: true}) // CP850
		io.WriteString(w, "x")
	})
	for range 2 {
		if st, e := run(many); st != "ok" {
			t.Fatal(e)
		}
	}
	if b, _ := os.ReadFile(home + "/fotos (2)/sub/b.txt"); string(b) != "dois" || exists(home+"/fotos/link") || !exists(home+"/fotos/férias.txt") {
		t.Error("conteúdo")
	}
	if st, _ := os.Stat(home + "/fotos/sub"); st.Mode().Perm() != 0o755 || st.Sys().(*syscall.Stat_t).Uid != 61001 {
		t.Error(st.Mode())
	}
	if st, e := run(mk("uma.zip", func(z *zip.Writer) { add(z, "Viagem/1.txt", "1") })); st != "ok" || !exists(home+"/Viagem/1.txt") || exists(home+"/uma") {
		t.Error("pasta única", e)
	}
	before, _ := os.ReadDir(home)
	for name, p := range map[string]string{
		"fora":     mk("q1.zip", func(z *zip.Writer) { add(z, "ok", ""); add(z, "../fora", "x") }),
		"absoluto": mk("q2.zip", func(z *zip.Writer) { add(z, "/tmp/fora", "x") }),
		"lixo":     g.file("casa-ana/q3.zip", "não é zip", g.ana, 0o600),
	} {
		if st, _ := run(p); st != "error" {
			t.Error("aceitou", name)
		}
	}
	b, _ := os.ReadFile(many)
	i := bytes.Index(b, []byte("PK\x07\x08"))
	b[i+4] ^= 0xff // descritor
	j := bytes.Index(b, []byte("PK\x01\x02"))
	b[j+16] ^= 0xff // soma de verificação
	if st, e := run(g.file("casa-ana/q4.zip", string(b), g.ana, 0o600)); st != "error" || !strings.Contains(e, "danificado") {
		t.Error(st, e)
	}
	if after, _ := os.ReadDir(home); len(after) != len(before)+4 {
		t.Error("sobraram restos", after)
	}
	pub := g.file("casa-rui/z.zip", string(b), g.rui, 0o644)
	if st, _ := run(pub); st != "error" {
		t.Error("ana gravou na pasta do rui")
	}
}

func TestInflate64(t *testing.T) {
	if len(cp850) != 128 {
		t.Fatal(len(cp850))
	}
	sz, err := exec.LookPath("7z")
	if err != nil {
		t.Skip("sem o 7z para gerar os arquivos")
	}
	dir := t.TempDir()
	rnd := rand.New(rand.NewSource(1))
	noise := make([]byte, 60000)
	rnd.Read(noise)
	var words bytes.Buffer
	for words.Len() < 3e6 {
		words.WriteString([]string{"casa ", "disco ", "painel ", "foto\n"}[rnd.Intn(4)])
	}
	src := bytes.Join([][]byte{noise, noise, words.Bytes(), make([]byte, 500000), noise}, nil) // repetições a 60 mil bytes e longas
	for name, data := range map[string][]byte{"grande": src, "curto": []byte("oi oi oi oi oi"), "ruido": noise} {
		os.WriteFile(dir+"/"+name, data, 0o600)
		if out, err := exec.Command(sz, "a", "-tzip", "-mm=Deflate64", dir+"/"+name+".zip", dir+"/"+name).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
		z, err := zip.OpenReader(dir + "/" + name + ".zip")
		if err != nil {
			t.Fatal(err)
		}
		defer z.Close()
		z.RegisterDecompressor(9, newInflate64)
		r, err := z.File[0].Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s (método %d): %v, %d de %d bytes", name, z.File[0].Method, err, len(got), len(data))
		}
	}
	for i := range 2000 { // lixo não pode travar nem derrubar
		b := make([]byte, 200)
		rnd.Read(b)
		b[0] = b[0]&^7 | byte(i%3)<<1
		inflate64(bytes.NewReader(b), io.Discard)
	}
}
