package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// bkOut grava no servidor o que sai de uma versão. Tudo passa por os.Root, para
// que um link criado por outro usuário não desvie a gravação, feita como root.
type bkOut struct {
	ctx    context.Context
	set    *bkSet
	v      *bkVersion
	idx    int
	names  bool // acha o dono pelo nome, e não só pelo número
	logf   func(string, ...any)
	prog   *bkProgress
	ids    map[string]uint32
	bad    int
	direct int // veja netWrite
}

// pick percorre o que está em sel ("." é tudo) dentro de uma raiz. O caminho
// passado para fn é relativo a sel.
func (o *bkOut) pick(sel string, fn func(rel string, e *bkEntry) error) error {
	n := 0
	err := o.set.entries(o.v.ID, o.idx, func(e *bkEntry) error {
		p := string(e.Path)
		rel := p
		if sel != "." {
			if p == sel {
				rel = "."
			} else if rest, ok := strings.CutPrefix(p, sel+"/"); ok {
				rel = rest
			} else {
				return nil
			}
		}
		n++
		return fn(rel, e)
	})
	if err == nil && n == 0 {
		return &httpError{404, "este item não está nesta versão do backup"}
	}
	return err
}

func (o *bkOut) id(m map[string]string, n uint32, group bool) uint32 {
	k := strconv.FormatUint(uint64(n), 10)
	name := m[k]
	if !o.names || name == "" {
		return n
	}
	ck := fmt.Sprint(group, k)
	if v, ok := o.ids[ck]; ok {
		return v
	}
	s := k
	if group {
		if g, err := user.LookupGroup(name); err == nil {
			s = g.Gid
		}
	} else if u, err := user.Lookup(name); err == nil {
		s = u.Uid
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		v = uint64(n)
	}
	if o.ids == nil {
		o.ids = map[string]uint32{}
	}
	o.ids[ck] = uint32(v)
	return uint32(v)
}

// meta devolve dono, permissões, atributos e data. Em discos do Windows parte
// disso não existe, e a falha não importa.
func (o *bkOut) meta(w *os.Root, name string, e *bkEntry) {
	uid, gid := o.id(o.v.Users, e.UID, false), o.id(o.v.Groups, e.GID, true)
	_ = w.Lchown(name, int(uid), int(gid))
	if e.Type == "l" {
		return
	}
	if f, err := w.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0); err == nil {
		// Mudar o dono apaga o setuid, por isso as permissões vêm depois.
		_ = syscall.Fchmod(int(f.Fd()), e.Mode)
		for k, v := range e.Xattr {
			if keepXattr(k) {
				_ = syscall.Setxattr(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), k, v, 0)
			}
		}
		f.Close()
	}
	t := time.Unix(0, e.MTime)
	_ = w.Chtimes(name, t, t)
}

func (o *bkOut) problem(name, why string) {
	o.bad++
	if o.bad <= 40 {
		o.logf("Aviso: %s: %s", name, why)
	}
}

// tree grava em w o que está em sel. base é o nome dado à própria seleção
// quando ela é um arquivo; as pastas são abertas direto em w.
func (o *bkOut) tree(w *os.Root, sel, base string) error {
	type made struct {
		name string
		e    *bkEntry
	}
	var dirs []made
	o.direct = netWrite(w)
	err := o.pick(sel, func(rel string, e *bkEntry) error {
		if err := o.ctx.Err(); err != nil {
			return err
		}
		name := rel
		if rel == "." && e.Type != "d" {
			name = base
		}
		if d := path.Dir(name); d != "." {
			if err := w.MkdirAll(d, 0o700); err != nil {
				o.problem(name, "existe um arquivo no lugar da pasta dele")
				return nil
			}
		}
		st, serr := w.Lstat(name)
		if serr != nil && !errors.Is(serr, fs.ErrNotExist) {
			o.problem(name, reason(serr))
			return nil
		}
		there := serr == nil
		if there && st.IsDir() != (e.Type == "d") {
			o.problem(name, "existe outro item com este nome no servidor; ele foi mantido")
			return nil
		}
		switch e.Type {
		case "d":
			if there && rel != "." {
				return nil
			}
			if !there {
				if err := w.Mkdir(name, 0o700); err != nil {
					return err
				}
			}
			dirs = append(dirs, made{name, e})
		case "l":
			if there {
				if l, err := w.Readlink(name); err == nil && l == string(e.Link) {
					return nil
				}
				if err := w.Remove(name); err != nil {
					return err
				}
			}
			if err := w.Symlink(string(e.Link), name); err != nil {
				o.problem(name, reason(err))
				return nil
			}
			o.meta(w, name, e)
		case "f":
			if there && st.Mode().IsRegular() && st.Size() == e.Size && st.ModTime().UnixNano() == e.MTime {
				o.prog.bytes.Add(e.Size)
				o.prog.files.Add(1)
				return nil // já está igual
			}
			return o.file(w, name, e)
		}
		return nil
	})
	// Do fim para o começo: gravar numa pasta muda a data dela.
	for _, d := range slices.Backward(dirs) {
		o.meta(w, d.name, d.e)
	}
	return err
}

func (o *bkOut) file(w *os.Root, name string, e *bkEntry) error {
	tmp := path.Join(path.Dir(name), ".painel-restaurando-"+o.v.ID)
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
			_ = w.Remove(tmp)
		}
	}()
	err := o.set.extract(o.ctx, o.v.ID, o.v.Roots[o.idx], e, func() (io.Writer, error) {
		if f != nil {
			f.Close()
		}
		_ = w.Remove(tmp)
		var err error
		f, err = w.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|o.direct, 0o600)
		return countWriter{f, o.prog}, err
	})
	if err != nil {
		if o.ctx.Err() != nil || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || errors.Is(err, syscall.EROFS) {
			return fileError(err)
		}
		o.problem(name, reason(err))
		return nil
	}
	if err := f.Close(); err != nil {
		return fileError(err)
	}
	f = nil
	o.meta(w, tmp, e)
	o.prog.files.Add(1)
	if err := w.Rename(tmp, name); err != nil {
		_ = w.Remove(tmp)
		return fileError(err)
	}
	return nil
}

type countWriter struct {
	w io.Writer
	p *bkProgress
}

func (c countWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.p.bytes.Add(int64(n))
	return n, err
}

// ---- restaurar uma pasta ----

type restoreReq struct {
	Disk, Set, Version string
	Root               int
	Path               string // dentro da raiz; "" é tudo
	App                string // restaura o aplicativo inteiro
	Original           bool   // grava no lugar de origem, e não em uma cópia ao lado
}

// besideName é o nome da cópia separada, ao lado da original.
func besideName(base string, when time.Time, dir bool) string {
	tag := when.Local().Format(" (backup de 02-01-2006 15h04)")
	ext := path.Ext(base)
	if dir || ext == base {
		ext = ""
	}
	base = strings.TrimSuffix(base, ext)
	for len(base)+len(tag)+len(ext) > 250 && base != "" {
		r := []rune(base)
		base = string(r[:len(r)-1])
	}
	return base + tag + ext
}

func enoughSpace(dir string, need int64) error {
	if _, _, free := usage(dir); uint64(need) > free {
		return fmt.Errorf("falta espaço em %s: são necessários %s e há %s livres", dir, human(need), human(int64(free)))
	}
	return nil
}

func (b *backup) restoreFolder(ctx context.Context, j *job, s *bkSet, v *bkVersion, in restoreReq) (string, error) {
	root := v.Roots[in.Root]
	sel := path.Clean(strings.Trim(in.Path, "/"))
	if !filepath.IsLocal(sel) || !filepath.IsAbs(root.Path) || filepath.Clean(root.Path) != root.Path || root.Path == "/" {
		return "", bad("caminho inválido")
	}
	o := &bkOut{ctx: ctx, set: s, v: v, idx: in.Root, names: true, logf: j.logf, prog: &b.prog}
	var need int64
	var top *bkEntry
	if err := o.pick(sel, func(rel string, e *bkEntry) error {
		need += e.Size
		if rel == "." {
			top = e
		}
		return nil
	}); err != nil {
		return "", err
	}
	if top == nil {
		return "", errors.New("a lista do backup está danificada")
	}
	b.prog.total.Store(need)
	abs := filepath.Join(root.Path, sel)
	dir, base := filepath.Dir(abs), filepath.Base(abs)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fileError(err)
	}
	if err := realPath(dir); err != nil {
		return "", err
	}
	if err := enoughSpace(dir, need); err != nil {
		return "", err
	}
	w, err := os.OpenRoot(dir)
	if err != nil {
		return "", fileError(err)
	}
	defer w.Close()
	if !in.Original {
		name := besideName(base, v.Started, top.Type == "d")
		base = name
		for i := 2; ; i++ {
			if _, err := w.Lstat(base); errors.Is(err, fs.ErrNotExist) {
				break
			}
			ext := path.Ext(name)
			if top.Type == "d" {
				ext = ""
			}
			base = fmt.Sprintf("%s %d%s", strings.TrimSuffix(name, ext), i, ext)
		}
	}
	out := filepath.Join(dir, base)
	if top.Type == "d" {
		if err := w.Mkdir(base, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", fileError(err)
		}
		if st, err := w.Lstat(base); err != nil || !st.IsDir() {
			return "", fmt.Errorf("%s não é uma pasta no servidor", out)
		}
		sub, err := w.OpenRoot(base)
		if err != nil {
			return "", fileError(err)
		}
		defer sub.Close()
		err = o.tree(sub, sel, base)
		if err != nil {
			return "", err
		}
	} else if err := o.tree(w, sel, base); err != nil {
		return "", err
	}
	j.logf("Restaurado em %s", out)
	if o.bad > 0 {
		return out, fmt.Errorf("%d itens não puderam ser restaurados; os outros estão em %s", o.bad, out)
	}
	return out, nil
}

// ---- restaurar um aplicativo ----

// bkSwap é uma pasta preparada ao lado da que será trocada.
type bkSwap struct {
	Path  string `json:"path"`
	Stage string `json:"stage"`
}

func (s bkSwap) fresh() string { return filepath.Join(s.Stage, "novo") }
func (s bkSwap) old() string   { return filepath.Join(s.Stage, "antes") }

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func (s bkSwap) do() error {
	if exists(s.Path) {
		if err := os.Rename(s.Path, s.old()); err != nil {
			return err
		}
	}
	return os.Rename(s.fresh(), s.Path)
}

// undo volta ao que estava antes. Pode ser repetida, inclusive depois de uma
// queda de energia no meio da troca.
func (s bkSwap) undo() error {
	if !exists(s.fresh()) && exists(s.Path) && exists(s.Stage) {
		if err := os.Rename(s.Path, s.fresh()); err != nil {
			return err
		}
	}
	if exists(s.old()) {
		return os.Rename(s.old(), s.Path)
	}
	return nil
}

func (b *backup) restoreApp(ctx context.Context, j *job, s *bkSet, v *bkVersion, name string) error {
	if !reApp.MatchString(name) {
		return bad("aplicativo inválido")
	}
	if err := b.apps.lock(name); err != nil {
		return err
	}
	defer b.apps.unlock(name)
	existed := b.apps.exists(name)
	var need int64
	var idx []int
	for i, r := range v.Roots {
		if r.App == name {
			idx = append(idx, i)
			need += r.Bytes
		}
	}
	if len(idx) == 0 {
		return &httpError{404, "este aplicativo não está nesta versão do backup"}
	}
	b.prog.total.Store(need)
	var swaps []bkSwap
	defer func() {
		for _, w := range swaps {
			if w.Stage == "" {
				continue
			}
			if err := os.RemoveAll(w.Stage); err != nil {
				j.logf("Aviso: não consegui apagar a pasta temporária %s", w.Stage)
			}
		}
		_ = b.setState(func(st *bkState) { st.Swaps, st.Stages = nil, nil })
	}()
	// Primeiro prepara e confere tudo ao lado, com o aplicativo ainda ligado.
	for _, i := range idx {
		r := v.Roots[i]
		to := r.Path
		switch {
		case r.Volume != "":
			p, err := b.volumePath(j, r)
			if err != nil {
				return err
			}
			to = p
		case r.Store == path.Join(bkApps, name, bkInstall):
			to = b.apps.path(name)
		}
		if !filepath.IsAbs(to) || filepath.Clean(to) != to || systemBind(to) && r.Volume == "" {
			return bad("não é possível restaurar em %s: é uma pasta do sistema", to)
		}
		j.logf("Preparando %s", to)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return fileError(err)
		}
		if err := realPath(filepath.Dir(to)); err != nil {
			return err
		}
		if err := enoughSpace(filepath.Dir(to), r.Bytes); err != nil {
			return err
		}
		stage, err := os.MkdirTemp(filepath.Dir(to), ".painel-restaurar-")
		if err != nil {
			return fileError(err)
		}
		w := bkSwap{Path: to, Stage: stage}
		swaps = append(swaps, w)
		if err := b.setState(func(st *bkState) { st.Stages = append(st.Stages, stage) }); err != nil {
			return err
		}
		o := &bkOut{ctx: ctx, set: s, v: v, idx: i, logf: j.logf, prog: &b.prog}
		if !r.File {
			if err := os.Mkdir(w.fresh(), 0o700); err != nil {
				return fileError(err)
			}
		}
		at := stage
		if !r.File {
			at = w.fresh()
		}
		dst, err := os.OpenRoot(at)
		if err != nil {
			return fileError(err)
		}
		err = o.tree(dst, ".", "novo")
		dst.Close()
		if err != nil {
			return err
		}
		if o.bad > 0 {
			return fmt.Errorf("%d arquivos da cópia não puderam ser lidos. O aplicativo não foi alterado; tente outra versão", o.bad)
		}
	}
	running := !existed
	if existed {
		svcs, err := b.apps.running(name)
		if err != nil {
			return err
		}
		running = len(svcs) > 0
		if running {
			if err := b.stopApp(j, name, svcs); err != nil {
				return errors.Join(err, b.startApps(j))
			}
		}
	}
	back := func(why error) error {
		for i, w := range slices.Backward(swaps) {
			if err := w.undo(); err != nil {
				j.logf("Aviso: não consegui devolver %s. Os dados de antes estão em %s: %v", w.Path, w.old(), err)
				swaps[i].Stage = "" // não apaga a única cópia
			}
		}
		if existed && running {
			if err := b.startApps(j); err != nil {
				j.logf("Aviso: %v", err)
			}
		}
		return fmt.Errorf("não consegui trocar os dados, e o aplicativo ficou como estava: %w", why)
	}
	if err := b.setState(func(st *bkState) { st.Swaps = swaps }); err != nil {
		return back(err)
	}
	for _, w := range swaps {
		if err := w.do(); err != nil {
			if errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.EXDEV) {
				err = fmt.Errorf("há um disco montado direto em %s", w.Path)
			}
			return back(err)
		}
	}
	syscall.Sync()
	if err := b.setState(func(st *bkState) { st.Swaps = nil; delete(st.Stopped, name) }); err != nil {
		return back(err)
	}
	if !running {
		j.logf("Dados restaurados. O aplicativo estava parado e continua assim.")
		return nil
	}
	if err := b.apps.compose(j, name, "up", "-d"); err != nil {
		return fmt.Errorf("os dados foram restaurados, mas o aplicativo não ligou: %w", err)
	}
	if b.apps.changed != nil { // a cópia pode ter trazido outra versão
		b.apps.changed(name)
	}
	return nil
}

type volumeInfo struct {
	Name, Driver, Mountpoint string
	Labels, Options          map[string]string
}

func (d *docker) volume(name string) (v volumeInfo, err error) {
	if !reID.MatchString(name) {
		return v, bad("volume inválido")
	}
	return v, d.call("GET", "/volumes/"+name, nil, &v)
}

// volumePath acha a pasta de um volume, criando o volume se ele não existir mais.
func (b *backup) volumePath(j *job, r bkRoot) (string, error) {
	v, err := b.docker.volume(r.Volume)
	var he *httpError
	if errors.As(err, &he) && he.code == 404 {
		args := []string{"volume", "create"}
		for _, k := range slices.Sorted(maps.Keys(r.Labels)) {
			// O resumo da configuração é do Compose antigo; sem ele, o volume é aceito.
			if k != "com.docker.compose.config-hash" {
				args = append(args, "--label", k+"="+r.Labels[k])
			}
		}
		if err := j.run("docker", append(args, "--", r.Volume)...); err != nil {
			return "", err
		}
		v, err = b.docker.volume(r.Volume)
	}
	if err != nil {
		return "", err
	}
	if v.Driver != "local" || len(v.Options) > 0 || !filepath.IsAbs(v.Mountpoint) {
		return "", fmt.Errorf("o volume %s não fica neste servidor", r.Volume)
	}
	return v.Mountpoint, nil
}

// ---- navegar em uma versão ----

type browseItem struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Raw   string `json:"path"`
}

const maxBrowse = 3000

func (s *bkSet) browse(v *bkVersion, root int, dir string) (any, error) {
	dir = path.Clean(strings.Trim(dir, "/"))
	items, more := []browseItem{}, false
	err := s.entries(v.ID, root, func(e *bkEntry) error {
		p := string(e.Path)
		if p == "." && e.Type == "d" || path.Dir(p) != dir && !(p == "." && dir == ".") {
			return nil
		}
		if len(items) >= maxBrowse {
			more = true
			return nil
		}
		name := path.Base(p)
		if p == "." {
			name = filepath.Base(v.Roots[root].Path)
		}
		items = append(items, browseItem{strings.ToValidUTF8(name, "?"), e.Type, e.Size, e.MTime / 1e6, p})
		return nil
	})
	return map[string]any{"items": items, "more": more}, err
}

func decodeJSONFile(file string, v any) error {
	b, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return json.Unmarshal(b, v)
}
