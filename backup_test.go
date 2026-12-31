package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// bkFix é um disco de backup e uma pasta de origem de mentira.
type bkFix struct {
	*testing.T
	src, disk string
	set       *bkSet
}

func newFix(t *testing.T) *bkFix {
	f := &bkFix{T: t, src: filepath.Join(t.TempDir(), "origem"), disk: t.TempDir()}
	if d := os.Getenv("PAINEL_TESTE_DISCO"); d != "" { // para testar em exFAT ou NTFS de verdade
		var err error
		if f.disk, err = os.MkdirTemp(d, "t"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(f.disk) })
	}
	f.must(os.Mkdir(f.src, 0o755))
	r, err := os.OpenRoot(f.disk)
	f.must(err)
	f.set, err = openSet(r, "servidor-abc", true)
	f.must(err)
	return f
}

func (f *bkFix) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f *bkFix) write(name, text string) {
	f.Helper()
	p := filepath.Join(f.src, name)
	f.must(os.MkdirAll(filepath.Dir(p), 0o755))
	f.must(os.WriteFile(p, []byte(text), 0o640))
}

func (f *bkFix) begin(ctx context.Context) *bkRun {
	f.Helper()
	r, err := newRun(ctx, f.set, "servidor", f.Logf, &bkProgress{})
	f.must(err)
	return r
}

func (f *bkFix) root() bkRoot { return bkRoot{Path: f.src, Store: "pastas/origem"} }

func (f *bkFix) backup() *bkVersion {
	f.Helper()
	r := f.begin(context.Background())
	f.must(r.add(f.root()))
	f.must(r.finish())
	return r.v
}

// tree restaura uma versão numa pasta nova e devolve o conteúdo dela.
func (f *bkFix) tree(v *bkVersion) map[string]string {
	f.Helper()
	dir := f.TempDir()
	w, err := os.OpenRoot(dir)
	f.must(err)
	defer w.Close()
	o := &bkOut{ctx: context.Background(), set: f.set, v: v, logf: f.Logf, prog: &bkProgress{}}
	f.must(o.tree(w, ".", "arquivo"))
	if o.bad > 0 {
		f.Errorf("%d itens com problema em %s", o.bad, v.ID)
	}
	return snapshot(f.T, dir)
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		s := st.Sys().(*syscall.Stat_t)
		head := fmt.Sprintf("%s %d:%d ", st.Mode(), s.Uid, s.Gid)
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			out[rel] = head + l
		case st.Mode().IsRegular():
			b, _ := os.ReadFile(p)
			out[rel] = head + st.ModTime().String() + string(b)
		default:
			out[rel] = head + st.ModTime().String()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func same(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q = %q, esperado %q", what, k, got[k], v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: %q não deveria existir", what, k)
		}
	}
}

func TestBackupVersions(t *testing.T) {
	f := newFix(t)
	f.write("a.txt", "um")
	f.write("sub/b.txt", "bê")
	f.write("Foto.jpg", "maiúscula")
	f.write("foto.jpg", "minúscula")
	f.write(`rel: "10?" *.txt`, "símbolos")
	f.write("fim.", "ponto")
	f.write("fim", "sem ponto")
	f.write("ruim\xff", "não é UTF-8")
	f.write(strings.Repeat("ã", 120), "nome longo")
	f.write("vira-pasta", "arquivo")
	f.write("vira-arquivo/x", "pasta")
	f.write("Caixa/y", "y")
	f.must(os.Mkdir(filepath.Join(f.src, "vazia"), 0o700))
	f.must(os.Symlink("/etc/passwd", filepath.Join(f.src, "link")))
	f.must(syscall.Mkfifo(filepath.Join(f.src, "fila"), 0o600))
	f.must(os.Chmod(filepath.Join(f.src, "a.txt"), 0o4751))
	if os.Getuid() == 0 {
		f.must(os.Lchown(filepath.Join(f.src, "sub/b.txt"), 1234, 4321))
	}
	want := func() map[string]string {
		m := snapshot(t, f.src)
		delete(m, "fila")
		return m
	}
	type step struct {
		v *bkVersion
		w map[string]string
	}
	var steps []step
	do := func() *bkVersion {
		t.Helper()
		v := f.backup()
		steps = append(steps, step{v, want()})
		for i, s := range steps {
			same(t, fmt.Sprintf("versão %d depois de %d", i+1, len(steps)), f.tree(s.v), s.w)
		}
		return v
	}
	do()
	if v := do(); v.Copied != 0 {
		t.Errorf("sem mudanças, copiou %d bytes", v.Copied)
	}
	f.write("a.txt", "dois!")
	f.must(os.Remove(filepath.Join(f.src, "sub/b.txt")))
	f.must(os.Remove(filepath.Join(f.src, "vira-pasta")))
	f.write("vira-pasta/dentro", "agora é pasta")
	f.must(os.RemoveAll(filepath.Join(f.src, "vira-arquivo")))
	f.write("vira-arquivo", "agora é arquivo")
	f.must(os.Remove(filepath.Join(f.src, "Foto.jpg")))
	f.must(os.Rename(filepath.Join(f.src, "Caixa"), filepath.Join(f.src, "caixa")))
	do()
	f.write("sub/b.txt", "voltou")
	f.write("Foto.jpg", "voltou também")
	f.must(os.Rename(filepath.Join(f.src, "fim."), filepath.Join(f.src, "FIM")))
	do()
	do()
	n, err := f.set.prune(3)
	f.must(err)
	if n != 2 {
		t.Errorf("apagou %d versões, esperado 2", n)
	}
	steps = steps[2:]
	f.write("a.txt", "três")
	do()
	_, err = f.set.prune(1)
	f.must(err)
	steps = steps[len(steps)-1:]
	do()
	if l, _ := os.ReadDir(filepath.Join(f.disk, bkTop, "servidor-abc", bkVers)); len(l) != 2 {
		t.Errorf("sobraram %d versões no disco", len(l))
	}
}

func TestBackupInterrupted(t *testing.T) {
	f := newFix(t)
	for i := range 20 {
		f.write(fmt.Sprintf("d%d/x", i%4)+fmt.Sprint(i), fmt.Sprint("antes ", i))
	}
	// Interrompido antes de existir qualquer versão: não sobra nada.
	r := f.begin(context.Background())
	f.must(r.add(f.root()))
	f.must(f.set.recover())
	if exists(filepath.Join(f.disk, bkTop, "servidor-abc", bkNow)) {
		t.Error("sobrou a cópia pela metade")
	}
	v, w := f.backup(), snapshot(t, f.src)
	base := snapshot(t, filepath.Join(f.disk, bkTop, "servidor-abc", bkNow))

	for i := range 20 {
		f.write(fmt.Sprintf("d%d/x", i%4)+fmt.Sprint(i), fmt.Sprint("depois ", i*1000))
	}
	f.must(os.RemoveAll(filepath.Join(f.src, "d3")))
	f.write("d3", "virou arquivo")
	f.write("novo/arquivo", "novo")
	r = f.begin(context.Background())
	f.must(r.add(f.root())) // e cai aqui, sem o finish
	f.must(f.set.recover())
	now := snapshot(t, filepath.Join(f.disk, bkTop, "servidor-abc", bkNow))
	for k := range base {
		if !strings.HasPrefix(base[k], "d") && base[k] != now[k] {
			t.Errorf("%s não voltou ao que era", k)
		}
	}
	if len(base) != len(now) {
		t.Errorf("eram %d itens e ficaram %d", len(base), len(now))
	}
	same(t, "depois da queda", f.tree(v), w)

	ctx, cancel := context.WithCancel(context.Background())
	r = f.begin(ctx)
	cancel()
	if err := r.add(f.root()); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelar devolveu %v", err)
	}
	v2 := f.backup()
	same(t, "versão nova", f.tree(v2), snapshot(t, f.src))
	same(t, "versão antiga", f.tree(v), w)
}

// Uma pasta que sumiu ou ficou vazia (disco desmontado) não pode apagar a cópia.
func TestBackupMissingSource(t *testing.T) {
	f := newFix(t)
	f.write("a", "importante")
	v, w := f.backup(), snapshot(t, f.src)
	f.must(os.Remove(filepath.Join(f.src, "a")))
	for range 3 {
		n := f.backup()
		if n.Roots[0].Error == "" || len(n.Warnings) == 0 || n.Files != 1 {
			t.Fatalf("pasta vazia passou sem aviso: %+v", n)
		}
		_, err := f.set.prune(1)
		f.must(err)
		v = n
	}
	f.must(os.Remove(f.src))
	v = f.backup()
	if v.Roots[0].Error == "" {
		t.Error("pasta sumida passou sem aviso")
	}
	if got := f.tree(v); got["a"] != w["a"] {
		t.Errorf("perdeu o arquivo: %q", got["a"])
	}
}

func TestBackupDroppedRoot(t *testing.T) {
	f := newFix(t)
	f.write("a", "1")
	v, w := f.backup(), snapshot(t, f.src)
	r := f.begin(context.Background())
	sub := filepath.Join(filepath.Dir(f.src), "outra")
	f.must(os.Mkdir(sub, 0o755))
	f.must(os.WriteFile(filepath.Join(sub, "b"), []byte("2"), 0o600))
	f.must(r.add(bkRoot{Path: sub, Store: "pastas/outra"}))
	f.must(r.finish())
	if exists(filepath.Join(f.disk, bkTop, "servidor-abc", bkNow, "pastas/origem/a")) {
		t.Error("a pasta tirada da lista continua em atual")
	}
	same(t, "pasta tirada da lista", f.tree(v), w)
}

func TestBackupDamaged(t *testing.T) {
	f := newFix(t)
	f.write("a", "bom")
	v := f.backup()
	f.must(os.WriteFile(filepath.Join(f.disk, bkTop, "servidor-abc", bkNow, "pastas/origem/a"), []byte("mau"), 0o600))
	dir := t.TempDir()
	w, err := os.OpenRoot(dir)
	f.must(err)
	o := &bkOut{ctx: context.Background(), set: f.set, v: v, logf: t.Logf, prog: &bkProgress{}}
	f.must(o.tree(w, ".", ""))
	if o.bad != 1 || exists(filepath.Join(dir, "a")) {
		t.Error("arquivo adulterado foi restaurado")
	}
	if l, _ := os.ReadDir(dir); len(l) != 0 {
		t.Error("sobrou arquivo temporário")
	}
}

// Quem controla a pasta de destino não pode desviar a restauração, que roda como root.
func TestRestoreSymlink(t *testing.T) {
	f := newFix(t)
	f.write("sub/a", "x")
	v := f.backup()
	out, victim := t.TempDir(), t.TempDir()
	f.must(os.Symlink(victim, filepath.Join(out, "sub")))
	w, err := os.OpenRoot(out)
	f.must(err)
	o := &bkOut{ctx: context.Background(), set: f.set, v: v, logf: t.Logf, prog: &bkProgress{}}
	_ = o.tree(w, ".", "")
	if l, _ := os.ReadDir(victim); len(l) != 0 {
		t.Error("gravou fora da pasta")
	}
}

func TestSwap(t *testing.T) {
	for stop := range 3 {
		dir := t.TempDir()
		s := bkSwap{Path: filepath.Join(dir, "dados"), Stage: filepath.Join(dir, "stage")}
		for _, d := range []string{s.Path, s.fresh()} {
			if err := errors.Join(os.MkdirAll(d, 0o755), os.WriteFile(filepath.Join(d, filepath.Base(d)), nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		switch stop {
		case 1:
			_ = os.Rename(s.Path, s.old())
		case 2:
			if err := s.do(); err != nil || !exists(filepath.Join(s.Path, "novo")) {
				t.Fatal("a troca não aconteceu", err)
			}
		}
		for range 2 {
			if err := s.undo(); err != nil {
				t.Fatal(err)
			}
			if !exists(filepath.Join(s.Path, "dados")) || !exists(filepath.Join(s.fresh(), "novo")) {
				t.Errorf("parada %d: não voltou ao que era", stop)
			}
		}
	}
}

func TestSchedule(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	c := bkConfig{Enabled: true, Time: "03:00", Days: []int{1, 4}} // segunda e quinta
	last, next := c.slots(at("2026-12-31 03:00"))                  // quinta
	if !last.Equal(at("2026-12-31 03:00")) || !next.Equal(at("2027-01-04 03:00")) {
		t.Errorf("horários: %v e %v", last, next)
	}
	if last, _ = c.slots(at("2026-12-31 02:59")); !last.Equal(at("2026-12-28 03:00")) {
		t.Errorf("antes da hora: %v", last)
	}
	b := &backup{conf: c, state: bkState{Slot: at("2026-12-28 03:01")}}
	if b.due(at("2026-12-31 02:59")) || !b.due(at("2026-12-31 03:00")) {
		t.Error("horário errado")
	}
	if !b.due(at("2027-01-02 10:00")) {
		t.Error("deveria recuperar o horário perdido com o servidor desligado")
	}
	b.state.Slot = at("2026-12-31 03:00")
	if b.due(at("2027-01-03 23:00")) {
		t.Error("repetiu um horário já atendido")
	}
}

func TestSafeNames(t *testing.T) {
	m := storeNames([]string{"A", "a", "b.", "b%2E", "ok.txt"})
	seen := map[string]bool{}
	for _, v := range m {
		if seen[strings.ToLower(v)] {
			t.Errorf("nomes repetidos: %v", m)
		}
		seen[strings.ToLower(v)] = true
	}
	if m["ok.txt"] != "ok.txt" || m["A"] != "A" {
		t.Errorf("trocou nomes comuns: %v", m)
	}
}

func TestSameDisk(t *testing.T) {
	disks, err := parseLsblk([]byte(lsblkSample))
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{"/mnt/dados/x": true, "/mnt/dados": true, "/mnt/dados2": false, "/home/a": false, "/srv": false} {
		if sameDisk(disks, p, "d") != want {
			t.Errorf("sameDisk(%s) != %v", p, want)
		}
	}
	if !sameDisk(disks, "/srv", "r") || slices.Contains([]bool{sameDisk(disks, "/srv", "")}, true) {
		t.Error("disco do sistema")
	}
}

func TestNotifyBackup(t *testing.T) {
	var got []string
	b := &backup{dir: t.TempDir(), notify: func(k, title, text string) { got = append(got, k+"|"+title+"|"+text) }}
	b.record(bkResult{Status: "error", Message: "manual"})
	b.record(bkResult{Auto: true, Status: "ok"})
	b.record(bkResult{Auto: true, Status: "error", Message: "sem disco"})
	if len(got) != 1 || got[0] != "backup|O backup automático falhou|sem disco" {
		t.Errorf("avisos: %q", got)
	}
}
