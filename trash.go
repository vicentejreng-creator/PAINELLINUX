package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// A lixeira segue o padrão do freedesktop.org, o mesmo dos ambientes gráficos do
// Linux: ~/.local/share/Trash para o disco da pasta pessoal e .Trash-UID na raiz
// dos outros discos. Assim, excluir é só trocar o item de lugar no mesmo disco.

var reTopTrash = regexp.MustCompile(`^\.Trash-[0-9]+$`)

// isTrash reconhece a pasta de uma lixeira, de qualquer usuário.
func isTrash(p string) bool {
	return reTopTrash.MatchString(filepath.Base(p)) || strings.HasSuffix(p, "/.local/share/Trash")
}

// ---- lado do servidor ----

// trashHome diz de quem é a lixeira. O modo administrador usa a do root.
func (f *files) trashHome(u *linuxUser) string {
	if u.UID == 0 {
		return f.rootHome
	}
	return u.Home
}

func (f *files) trash(r *http.Request) (any, error) {
	u, err := f.actor(r)
	if err != nil {
		return nil, err
	}
	b, _, err := f.call(r.Context(), u, fileReq{Op: "trash-list", Home: f.trashHome(u)}, nil, nil)
	return b, err
}

// trashJob atende "trash-restore" e "trash-purge".
func (f *files) trashJob(op, title string) handler {
	return func(r *http.Request) (any, error) {
		var in fileReq
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		u, err := f.actor(r)
		if err != nil {
			return nil, err
		}
		q := fileReq{Op: op, Home: f.trashHome(u), Paths: in.Paths, All: in.All && op == "trash-purge"}
		if len(q.Paths) == 0 && !q.All {
			return nil, bad("nenhum item escolhido")
		}
		f.record(r, op, q.Paths...)
		return f.jobs.start(title, func(j *job) error {
			_, _, err := f.call(context.Background(), u, q, nil, j)
			return err
		}), nil
	}
}

// openTrashes cria, como root, a pasta .Trash-UID nos discos em que o usuário não
// pode escrever na raiz. A pasta já nasce fechada e passa a ser dele.
func (f *files) openTrashes(ctx context.Context, u *linuxUser, q fileReq) error {
	q.Op = "trash-prepare"
	b, _, err := f.call(ctx, u, q, nil, nil)
	if err != nil {
		return err
	}
	var tops []string
	if err := json.Unmarshal(b, &tops); err != nil {
		return err
	}
	mounts := mountPoints()
	for _, top := range tops {
		if slices.ContainsFunc(mounts, func(m [2]string) bool { return m[0] == top }) {
			// Se falhar, a exclusão explica o motivo e oferece excluir de vez.
			_ = grantTrash(top, u)
		}
	}
	return nil
}

func grantTrash(top string, u *linuxUser) error {
	p := filepath.Join(top, ".Trash-"+strconv.FormatUint(uint64(u.UID), 10))
	if err := os.Mkdir(p, 0o700); err != nil {
		return err
	}
	d, err := os.OpenFile(p, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer d.Close()
	if left, _ := d.Readdirnames(1); len(left) > 0 {
		return errors.New("a pasta mudou enquanto era criada")
	}
	return d.Chown(int(u.UID), int(u.GID))
}

// ---- lado sem privilégios ----

type trashDir struct {
	dir string
	top string // raiz do disco; vazio na lixeira da pasta pessoal
}

func (t trashDir) files() string           { return filepath.Join(t.dir, "files") }
func (t trashDir) info(name string) string { return filepath.Join(t.dir, "info", name+".trashinfo") }

func homeTrash(home string) (trashDir, bool) {
	if st, err := os.Stat(home); home == "" || home == "/" || err != nil || !st.IsDir() {
		return trashDir{}, false
	}
	real, err := filepath.EvalSymlinks(home)
	return trashDir{dir: filepath.Join(real, ".local/share/Trash")}, err == nil
}

func topTrash(top string) trashDir {
	return trashDir{dir: filepath.Join(top, ".Trash-"+strconv.Itoa(os.Geteuid())), top: top}
}

// mountOf devolve a raiz do disco onde o caminho está.
func mountOf(p string, mounts [][2]string) string {
	best := "/"
	for _, m := range mounts {
		if len(m[0]) >= len(best) && (m[0] == p || strings.HasPrefix(p, strings.TrimSuffix(m[0], "/")+"/")) {
			best = m[0]
		}
	}
	return best
}

// own confere se a lixeira é mesmo de quem está agindo: em um disco onde todos
// escrevem, outra pessoa poderia deixar uma pasta ou um atalho no lugar.
func (t trashDir) own() error {
	st, err := os.Lstat(t.dir)
	if err != nil {
		return err
	}
	var disk syscall.Statfs_t
	_ = syscall.Statfs(t.dir, &disk)
	// vfat, exFAT, NTFS (fuse e do kernel) e unidades de rede não guardam donos.
	ownerless := slices.Contains([]uint32{0x4d44, 0x2011bab0, 0x65735546, 0x7366746e, 0x5346544e}, uint32(disk.Type)) || isCifs(uint32(disk.Type))
	if !st.IsDir() || (!ownerless && st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid())) {
		return bad("a pasta %s não pertence a este usuário", t.dir)
	}
	return nil
}

func (t trashDir) prepare() error {
	if t.top == "" {
		if err := os.MkdirAll(t.dir, 0o700); err != nil {
			return err
		}
	} else if err := os.Mkdir(t.dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := t.own(); err != nil {
		return err
	}
	for _, n := range []string{"files", "info"} {
		if err := os.Mkdir(filepath.Join(t.dir, n), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}

// trashFor escolhe a lixeira do disco onde está o item e a deixa pronta.
func trashFor(real, home string, mounts [][2]string) (trashDir, error) {
	top := mountOf(filepath.Dir(real), mounts)
	if t, ok := homeTrash(home); ok && mountOf(t.dir, mounts) == top && t.prepare() == nil {
		return t, nil
	}
	t := topTrash(top)
	return t, t.prepare()
}

func realItem(p string) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(p))
	return filepath.Join(parent, filepath.Base(p)), err
}

// trashPrepare lista os discos em que só o root consegue criar a lixeira.
func trashPrepare(paths []string, home string) ([]string, error) {
	mounts, out := mountPoints(), []string{}
	for _, p := range paths {
		real, err := realItem(p)
		if err != nil {
			return nil, err
		}
		if t, err := trashFor(real, home, mounts); errors.Is(err, fs.ErrPermission) && !slices.Contains(out, t.top) {
			out = append(out, t.top)
		}
	}
	return out, nil
}

func trashAll(paths []string, home string, out io.Writer) error {
	mounts := mountPoints()
	for _, p := range paths {
		if err := guardPath(p, "excluir"); err != nil {
			return err
		}
	}
	for _, p := range paths {
		real, err := realItem(p)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(real); err != nil {
			return err
		}
		t, err := trashFor(real, home, mounts)
		if err != nil {
			return &httpError{409, "não consegui usar a lixeira deste disco (" + fileError(err).msg + "). Para excluir mesmo assim, marque “Excluir de vez”"}
		}
		if strings.HasPrefix(real, t.dir+"/") {
			return bad("%s já está na lixeira", filepath.Base(p))
		}
		if real == t.dir || strings.HasPrefix(t.dir, real+"/") {
			return bad("%s contém a própria lixeira e não pode ir para ela", filepath.Base(p))
		}
		if err := t.put(real); err != nil {
			if errors.Is(err, syscall.EXDEV) {
				return &httpError{409, filepath.Base(p) + " não pode ir para a lixeira deste disco. Para excluir mesmo assim, marque “Excluir de vez”"}
			}
			return err
		}
		fmt.Fprintf(out, "Na lixeira: %s\n", p)
	}
	return nil
}

func (t trashDir) put(real string) error {
	orig := real
	if t.top != "" {
		orig, _ = filepath.Rel(t.top, real)
	}
	text := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: orig}).EscapedPath(), time.Now().Format("2006-01-02T15:04:05"))
	base := filepath.Base(real)
	for len(base) > 230 || !utf8.ValidString(base) && len(base) > 200 { // sobra lugar para o número e a extensão
		base = base[:len(base)-1]
	}
	for i := 1; i < 100000; i++ {
		name := base
		if i > 1 {
			ext := filepath.Ext(base)
			if ext == base {
				ext = ""
			}
			name = fmt.Sprintf("%s.%d%s", strings.TrimSuffix(base, ext), i, ext)
		}
		dst := filepath.Join(t.files(), name)
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		f, err := os.OpenFile(t.info(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		_, err = f.WriteString(text)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(real, dst)
		}
		if err != nil {
			os.Remove(t.info(name))
		}
		return err
	}
	return errors.New("há itens demais com o mesmo nome na lixeira")
}

// origin lê de onde o item veio. Uma lixeira de disco só devolve para o próprio
// disco, mesmo que o arquivo de informações diga outra coisa.
func (t trashDir) origin(name string) (string, time.Time) {
	var at time.Time
	f, _, err := openRegular(t.info(name))
	if err != nil {
		return "", at
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 64<<10))
	p := ""
	for l := range strings.Lines(string(b)) {
		k, v, _ := strings.Cut(strings.TrimRight(l, "\r\n"), "=")
		switch k {
		case "Path":
			p, _ = url.PathUnescape(v)
		case "DeletionDate":
			at, _ = time.ParseInLocation("2006-01-02T15:04:05", v, time.Local)
		}
	}
	if t.top != "" && !filepath.IsAbs(p) {
		if !filepath.IsLocal(p) {
			return "", at
		}
		p = filepath.Join(t.top, p)
	}
	p, err = cleanPath(p)
	if err != nil || p == "/" || (t.top != "" && !strings.HasPrefix(p, strings.TrimSuffix(t.top, "/")+"/")) {
		return "", at
	}
	return p, at
}

// trashes devolve as lixeiras que já existem para este usuário.
func trashes(home string) []trashDir {
	var out []trashDir
	seen := map[[2]uint64]bool{}
	add := func(t trashDir) {
		if t.own() != nil {
			return
		}
		st, err := os.Stat(t.files())
		if err != nil {
			return
		}
		s := st.Sys().(*syscall.Stat_t)
		if id := [2]uint64{uint64(s.Dev), s.Ino}; !seen[id] { // o mesmo disco pode aparecer em dois lugares
			seen[id] = true
			out = append(out, t)
		}
	}
	if t, ok := homeTrash(home); ok {
		add(t)
	}
	for _, m := range liveMounts() {
		add(topTrash(m[0]))
	}
	return out
}

type trashEntry struct {
	fileEntry
	Path string `json:"path"` // de onde veio
	File string `json:"file"` // onde está agora
	At   int64  `json:"at"`   // quando foi excluído
}

func trashList(home string) (any, error) {
	n, items := newNames(), []trashEntry{}
	var total int64
	partial, end := false, time.Now().Add(3*time.Second)
	for _, t := range trashes(home) {
		des, err := os.ReadDir(t.files())
		if err != nil {
			return nil, err
		}
		for _, d := range des {
			st, err := d.Info()
			if err != nil {
				continue
			}
			e := trashEntry{File: filepath.Join(t.files(), d.Name())}
			e.fileEntry = n.entry(e.File, st)
			var at time.Time
			if e.Path, at = t.origin(d.Name()); e.Path != "" {
				e.Name = filepath.Base(e.Path)
			}
			if !at.IsZero() {
				e.At = at.UnixMilli()
			}
			switch {
			case d.IsDir():
				if m, err := measure(e.File, max(time.Until(end), 0)); err == nil {
					u := m.(fileUsage)
					e.Size, partial = u.Bytes, partial || u.Partial
				}
			case e.Link != "":
				e.Size = 0
			}
			total += e.Size
			items = append(items, e)
		}
	}
	return map[string]any{"items": items, "bytes": total, "partial": partial}, nil
}

// pick confere que o caminho é um item direto de uma lixeira deste usuário.
func pickTrash(all []trashDir, p string) (trashDir, string, error) {
	for _, t := range all {
		if filepath.Dir(p) == t.files() {
			return t, filepath.Base(p), nil
		}
	}
	return trashDir{}, "", bad("este item não está na lixeira")
}

func trashRestore(q fileReq, out io.Writer) error {
	all := trashes(q.Home)
	for _, p := range q.Paths {
		t, name, err := pickTrash(all, p)
		if err != nil {
			return err
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		dst, _ := t.origin(name)
		if dst == "" {
			return bad("não sei de onde veio %s; abra a pasta %s para movê-lo", name, t.files())
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o777); err != nil {
			return err
		}
		if _, err := os.Lstat(dst); err == nil {
			dst = freeName(dst)
		}
		c := &copier{keepOwner: true, out: out, last: time.Now(), total: st.Size()}
		if err := c.move(p, dst); err != nil {
			return err
		}
		os.Remove(t.info(name))
		fmt.Fprintf(out, "Restaurado: %s\n", dst)
	}
	return nil
}

// trashPurge exclui de vez. Um item com problema não impede os outros.
func trashPurge(q fileReq, out io.Writer) error {
	all := trashes(q.Home)
	paths := q.Paths
	if q.All {
		paths = nil
		for _, t := range all {
			des, err := os.ReadDir(t.files())
			if err != nil {
				return err
			}
			for _, d := range des {
				paths = append(paths, filepath.Join(t.files(), d.Name()))
			}
		}
	}
	var first error
	failed := 0
	for _, p := range paths {
		t, name, err := pickTrash(all, p)
		if err == nil {
			err = guardPath(p, "excluir")
		}
		if err == nil {
			err = removeTree(p)
		}
		if err == nil {
			err = os.Remove(t.info(name))
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		}
		if err != nil {
			fmt.Fprintf(out, "Não excluído: %s (%s)\n", p, fileError(err).msg)
			failed++
			if first == nil {
				first = err
			}
			continue
		}
		fmt.Fprintf(out, "Excluído: %s\n", name)
	}
	if failed > 1 {
		return fmt.Errorf("%d itens não puderam ser excluídos; o primeiro erro foi: %s", failed, fileError(first).msg)
	}
	return first
}

// removeTree também apaga pastas do próprio usuário marcadas como somente leitura,
// que podem entrar inteiras na lixeira e depois não sairiam mais.
func removeTree(p string) error {
	err := os.RemoveAll(p)
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	_ = filepath.WalkDir(p, func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() && err == nil {
			if st, e := d.Info(); e == nil && st.Mode().Perm()&0o700 != 0o700 {
				_ = os.Chmod(p, st.Mode().Perm()|0o700) // o WalkDir só lê a pasta depois disto
			}
		}
		return nil
	})
	return os.RemoveAll(p)
}
