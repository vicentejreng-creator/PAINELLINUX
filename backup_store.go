package main

// Armazenamento do backup. Cada versão é um retrato completo das pastas, mas só
// o que mudou é copiado. O formato funciona em qualquer disco (ext4, NTFS, exFAT):
//
//	painel-backup/SERVIDOR-xxxxxx/
//	  atual/          os arquivos da versão mais nova, em pastas comuns
//	  anteriores/ID/  o que a versão ID tirou de "atual" (trocado ou apagado)
//	  versoes/ID/     a lista de arquivos da versão, com dono, permissões e sha256
//
// O arquivo de uma versão está na primeira pasta "anteriores" mais nova que ela
// que o tiver ou, se nada mudou desde então, em "atual". Uma versão só existe
// depois que o versao.json dela é gravado; sem ele, a cópia é desfeita.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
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
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	bkTop    = "painel-backup"
	bkNow    = "atual"
	bkOld    = "anteriores"
	bkVers   = "versoes"
	bkTmp    = "copiando.tmp"
	bkDone   = "versao.json"
	bkFormat = 1
	bkIDTime = "20060102-150405"
)

// rawName é um nome de arquivo. No Linux ele pode não ser UTF-8, e o JSON
// trocaria os bytes inválidos: nesse caso vai em base64, dentro de uma lista.
type rawName string

func (n rawName) MarshalJSON() ([]byte, error) {
	if utf8.ValidString(string(n)) {
		return json.Marshal(string(n))
	}
	return json.Marshal([]string{base64.StdEncoding.EncodeToString([]byte(n))})
}

func (n *rawName) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		var l []string
		if err := json.Unmarshal(b, &l); err != nil || len(l) != 1 {
			return errors.New("nome inválido na lista do backup")
		}
		d, err := base64.StdEncoding.DecodeString(l[0])
		*n = rawName(d)
		return err
	}
	return json.Unmarshal(b, (*string)(n))
}

// bkEntry é um arquivo, pasta ou link de uma versão.
type bkEntry struct {
	Path  rawName           `json:"p"`           // a partir da raiz; "." é a própria raiz
	Store string            `json:"s,omitempty"` // nome na cópia, se for diferente de Path
	Type  string            `json:"t"`           // f, d ou l
	Mode  uint32            `json:"m"`
	UID   uint32            `json:"u"`
	GID   uint32            `json:"g"`
	Size  int64             `json:"z,omitempty"`
	MTime int64             `json:"mt"`
	CTime int64             `json:"ct"`
	Hash  []byte            `json:"h,omitempty"`
	Link  rawName           `json:"l,omitempty"`
	Xattr map[string][]byte `json:"x,omitempty"`
}

func (e *bkEntry) stored() string {
	if e.Store != "" {
		return e.Store
	}
	return string(e.Path)
}

// bkRoot é uma pasta escolhida, ou uma das partes de um aplicativo.
type bkRoot struct {
	Path   string            `json:"path"`
	Store  string            `json:"store"` // onde fica dentro de "atual"
	App    string            `json:"app,omitempty"`
	Volume string            `json:"volume,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	File   bool              `json:"file,omitempty"` // a raiz é um arquivo só
	Files  int64             `json:"files"`
	Bytes  int64             `json:"bytes"`
	Error  string            `json:"error,omitempty"` // não copiada; vale a lista da versão anterior
}

type bkVersion struct {
	Format   int               `json:"format"`
	ID       string            `json:"id"`
	Host     string            `json:"host"`
	Started  time.Time         `json:"started"`
	Finished time.Time         `json:"finished"`
	Roots    []bkRoot          `json:"roots"`
	Titles   map[string]string `json:"titles,omitempty"` // nomes dos aplicativos
	Users    map[string]string `json:"users,omitempty"`  // número da conta: nome
	Groups   map[string]string `json:"groups,omitempty"`
	Files    int64             `json:"files"`
	Bytes    int64             `json:"bytes"`
	Copied   int64             `json:"copied"`
	Warnings []string          `json:"warnings,omitempty"`
	WarnMore int               `json:"warnMore,omitempty"`
}

type bkProgress struct{ files, bytes, total atomic.Int64 }

// bkSet é a pasta de um servidor dentro do disco de backup. Tudo passa por
// os.Root: um link plantado no disco não leva o painel, que é root, para fora.
type bkSet struct {
	root   *os.Root
	fold   bool // o disco não diferencia maiúsculas de minúsculas
	fat    bool // FAT32: arquivos de até 4 GB
	direct int  // opção extra ao abrir para gravar; veja netWrite
}

// netWrite devolve a opção para gravar em uma unidade de rede sem passar pela
// memória (O_DIRECT). Ao iniciar qualquer programa, o Linux espera ir para a rede o
// que está na memória dos arquivos abertos: se o outro computador sumisse no meio da
// cópia, o painel inteiro ficaria parado, e não só o backup.
func netWrite(r *os.Root) int {
	f, err := r.Open(".")
	if err != nil {
		return 0
	}
	defer f.Close()
	var st syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &st) == nil && isCifs(uint32(st.Type)) {
		return syscall.O_DIRECT
	}
	return 0
}

func (s *bkSet) create(name string) (*os.File, error) {
	return s.root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC|s.direct, 0o600)
}

func openSet(disk *os.Root, name string, create bool) (*bkSet, error) {
	if !filepath.IsLocal(name) || strings.Contains(name, "/") {
		return nil, bad("backup inválido")
	}
	p := path.Join(bkTop, name)
	if create {
		if err := disk.MkdirAll(p, 0o700); err != nil {
			return nil, err
		}
	}
	r, err := disk.OpenRoot(p)
	if err != nil {
		return nil, err
	}
	return &bkSet{root: r, direct: netWrite(r)}, nil
}

// probe descobre as limitações do disco, antes de gravar.
func (s *bkSet) probe() error {
	const upper, lower = "Teste-ABC.tmp", "teste-abc.tmp"
	f, err := s.create(upper)
	if err != nil {
		return err
	}
	var st syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &st) == nil {
		s.fat = st.Type == 0x4d44
	}
	f.Close()
	_, err = s.root.Lstat(lower)
	s.fold = err == nil
	return s.root.Remove(upper)
}

// isDir diz se store é uma pasta em "atual".
func (s *bkSet) isDir(store string) bool {
	st, err := s.root.Lstat(path.Join(bkNow, store))
	return err == nil && st.IsDir()
}

func (s *bkSet) key(store string) string {
	if s.fold {
		return strings.ToLower(store)
	}
	return store
}

func dirNames(r *os.Root, dir string) ([]string, error) {
	f, err := r.Open(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	l, err := f.Readdirnames(-1)
	sort.Strings(l)
	return l, err
}

func readJSON(r *os.Root, name string, v any) error {
	f, err := r.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewDecoder(io.LimitReader(f, 64<<20)).Decode(v)
}

// versions lista as versões completas, da mais antiga para a mais nova.
func (s *bkSet) versions() ([]*bkVersion, error) {
	ids, err := dirNames(s.root, bkVers)
	if err != nil {
		return nil, err
	}
	var out []*bkVersion
	for _, id := range ids {
		v := &bkVersion{}
		err := readJSON(s.root, path.Join(bkVers, id, bkDone), v)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || v.ID != id {
			return nil, fmt.Errorf("não consegui ler a versão %s do backup; o disco pode estar com defeito", id)
		}
		if v.Format > bkFormat {
			return nil, bad("este backup foi feito por uma versão mais nova do painel; atualize o painel")
		}
		out = append(out, v)
	}
	return out, nil
}

func listName(id string, root int) string {
	return path.Join(bkVers, id, strconv.Itoa(root)+".jsonl.gz")
}

// entries percorre a lista de arquivos de uma raiz.
func (s *bkSet) entries(id string, root int, fn func(*bkEntry) error) error {
	f, err := s.root.Open(listName(id, root))
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return fmt.Errorf("a lista do backup está danificada: %w", err)
	}
	d := json.NewDecoder(z)
	for {
		e := &bkEntry{}
		if err := d.Decode(e); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("a lista do backup está danificada: %w", err)
		}
		if !filepath.IsLocal(string(e.Path)) || !filepath.IsLocal(e.stored()) {
			return errors.New("a lista do backup tem um caminho inválido")
		}
		if err := fn(e); err != nil {
			return err
		}
	}
}

// ---- nomes no disco ----

// reDevice são os nomes que o Windows reserva para aparelhos, com qualquer extensão.
var reDevice = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\..*)?$`)

// safeName troca o que o Windows, o NTFS e o exFAT não aceitam em nomes.
func safeName(n string) string {
	var b strings.Builder
	for i := 0; i < len(n); {
		r, w := utf8.DecodeRuneInString(n[i:])
		last := i+w == len(n)
		switch {
		case r == utf8.RuneError && w == 1, r < ' ', r == 0x7f, strings.ContainsRune(`"*:<>?\|`, r), last && (r == '.' || r == ' '):
			fmt.Fprintf(&b, "%%%02X", n[i])
		default:
			b.WriteString(n[i : i+w])
		}
		i += w
	}
	if b.Len() > 240 && b.String() != n || len(n) > 255 {
		return shortName(n)
	}
	if reDevice.MatchString(b.String()) {
		return fmt.Sprintf("%%%02X%s", n[0], b.String()[1:])
	}
	return b.String()
}

func shortName(n string) string {
	h := sha256.Sum256([]byte(n))
	return fmt.Sprintf("nome-%x%s", h[:8], safeExt(n))
}

func safeExt(n string) string {
	e := path.Ext(n)
	for _, r := range strings.TrimPrefix(e, ".") {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return ""
		}
	}
	if len(e) > 10 || e == "." {
		return ""
	}
	return e
}

// storeNames dá o nome na cópia aos arquivos de uma pasta. "Foto" e "foto" podem
// existir juntos no Linux, mas não em um disco do Windows.
func storeNames(sorted []string) map[string]string {
	out, used := map[string]string{}, map[string]bool{}
	for _, n := range sorted {
		s := safeName(n)
		if used[strings.ToLower(s)] {
			s = shortName(n)
		}
		used[strings.ToLower(s)] = true
		out[n] = s
	}
	return out
}

func safePath(p string) string {
	var out []string
	for _, c := range strings.Split(strings.Trim(p, "/"), "/") {
		out = append(out, safeName(c))
	}
	return path.Join(out...)
}

// ---- cópia ----

// diskErr é uma falha ao gravar no disco de backup, que interrompe tudo.
// As falhas ao ler um arquivo do servidor só viram avisos.
type diskErr struct{ err error }

func (e *diskErr) Unwrap() error { return e.err }
func (e *diskErr) Error() string {
	switch {
	case errors.Is(e.err, syscall.ENOSPC), errors.Is(e.err, syscall.EDQUOT):
		return "acabou o espaço no disco de backup"
	case errors.Is(e.err, syscall.EROFS):
		return "o disco de backup está bloqueado para gravação; se ele foi usado no Windows, conecte-o lá e use \"Remover hardware com segurança\""
	case errors.Is(e.err, syscall.EIO), errors.Is(e.err, syscall.ENODEV), errors.Is(e.err, syscall.ENXIO), errors.Is(e.err, syscall.ENOTCONN):
		return "o disco de backup parou de responder; ele foi desconectado ou está com defeito"
	case netDown(e.err):
		return "a unidade de rede do backup parou de responder; confira se o outro computador está ligado"
	case errors.Is(e.err, fs.ErrPermission):
		return "não há permissão para gravar no destino do backup; numa unidade de rede, a conta usada precisa poder alterar os arquivos"
	}
	return "não consegui gravar no disco de backup: " + e.err.Error()
}

func onDisk(err error) error {
	if err == nil {
		return nil
	}
	return &diskErr{err}
}

type bkRun struct {
	ctx     context.Context
	set     *bkSet
	id      string
	v       *bkVersion
	prev    *bkVersion
	destDev uint64
	avoid   []string // pastas que nunca entram, como a dos dados do Docker
	logf    func(string, ...any)
	prog    *bkProgress
	buf     []byte
	dirs    map[string]bool // pastas de "atual" que já existem
	count   bool            // só mede quanto falta copiar
	need    int64
}

func (r *bkRun) warn(format string, a ...any) {
	if r.count {
		return
	}
	m := fmt.Sprintf(format, a...)
	r.logf("Aviso: %s", m)
	if len(r.v.Warnings) < 40 {
		r.v.Warnings = append(r.v.Warnings, m)
	} else {
		r.v.WarnMore++
	}
}

// newRun desfaz uma cópia interrompida e prepara uma versão nova.
func newRun(ctx context.Context, s *bkSet, host string, logf func(string, ...any), prog *bkProgress) (*bkRun, error) {
	if err := s.probe(); err != nil {
		return nil, onDisk(err)
	}
	if err := s.recover(); err != nil {
		return nil, err
	}
	vs, err := s.versions()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	r := &bkRun{ctx: ctx, set: s, id: now.UTC().Format(bkIDTime), logf: logf, prog: prog, buf: make([]byte, 1<<20), dirs: map[string]bool{}}
	if len(vs) > 0 {
		r.prev = vs[len(vs)-1]
		// O relógio pode ter voltado; a ordem das versões depende do nome.
		if r.id <= r.prev.ID {
			t, err := time.Parse(bkIDTime, r.prev.ID)
			if err != nil {
				return nil, err
			}
			r.id = t.Add(time.Second).Format(bkIDTime)
		}
	}
	r.v = &bkVersion{Format: bkFormat, ID: r.id, Host: host, Started: now, Titles: map[string]string{}, Users: map[string]string{}, Groups: map[string]string{}}
	st, err := s.root.Stat(".")
	if err != nil {
		return nil, onDisk(err)
	}
	r.destDev = uint64(st.Sys().(*syscall.Stat_t).Dev)
	if err := s.root.MkdirAll(path.Join(bkVers, r.id), 0o700); err != nil {
		return nil, onDisk(err)
	}
	return r, nil
}

// before devolve a lista desta raiz na versão anterior (nil se ela não estava lá).
func (r *bkRun) before(store string) (map[string]*bkEntry, error) {
	if r.prev == nil {
		return nil, nil
	}
	for i, x := range r.prev.Roots {
		if x.Store == store {
			m := map[string]*bkEntry{}
			err := r.set.entries(r.prev.ID, i, func(e *bkEntry) error { m[string(e.Path)] = e; return nil })
			return m, err
		}
	}
	return nil, nil
}

// keep repete a lista da versão anterior quando a raiz não pôde ser lida: uma
// pasta sumida não pode fazer a cópia boa ser descartada.
func (r *bkRun) keep(root bkRoot, why error) error {
	root.Error, root.Files, root.Bytes = why.Error(), 0, 0
	r.warn("%s: %s", rootTitle(root), root.Error)
	i := len(r.v.Roots)
	w, err := r.newList(i)
	if err != nil {
		return err
	}
	if r.prev != nil {
		for k, x := range r.prev.Roots {
			if x.Store != root.Store {
				continue
			}
			root.Files, root.Bytes, root.File = x.Files, x.Bytes, x.File
			if root.Path == "" {
				root.Path = x.Path
			}
			if root.Labels == nil {
				root.Labels = x.Labels
			}
			if err := r.set.entries(r.prev.ID, k, w.add); err != nil {
				w.close()
				return err
			}
			for id, n := range r.prev.Users {
				r.v.Users[id] = n
			}
			for id, n := range r.prev.Groups {
				r.v.Groups[id] = n
			}
		}
	}
	r.v.Roots = append(r.v.Roots, root)
	r.v.Files += root.Files
	r.v.Bytes += root.Bytes
	return w.close()
}

func rootTitle(r bkRoot) string {
	if r.App != "" {
		return "aplicativo " + r.App
	}
	return r.Path
}

type listWriter struct {
	f *os.File
	b *bufio.Writer
	z *gzip.Writer
	e *json.Encoder
}

func (r *bkRun) newList(i int) (*listWriter, error) {
	f, err := r.set.create(listName(r.id, i))
	if err != nil {
		return nil, onDisk(err)
	}
	w := &listWriter{f: f, b: bufio.NewWriterSize(f, 1<<18)}
	w.z = gzip.NewWriter(w.b)
	w.e = json.NewEncoder(w.z)
	return w, nil
}

func (w *listWriter) add(e *bkEntry) error { return onDisk(w.e.Encode(e)) }
func (w *listWriter) close() error {
	return onDisk(errors.Join(w.z.Close(), w.b.Flush(), w.f.Sync(), w.f.Close()))
}

// realPath confere que nenhum trecho do caminho virou um link desde que ele foi escolhido.
func realPath(p string) error {
	real, err := filepath.EvalSymlinks(p)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("a pasta não existe mais ou o disco dela não está montado")
	}
	if err != nil {
		return err
	}
	if real != p {
		return errors.New("a pasta agora é um atalho para " + real + "; escolha-a de novo")
	}
	return nil
}

// add copia uma raiz. Com r.count ligado, só soma o que falta copiar.
func (r *bkRun) add(root bkRoot) error {
	old, err := r.before(root.Store)
	if err != nil {
		return err
	}
	var w *listWriter
	if !r.count {
		if w, err = r.newList(len(r.v.Roots)); err != nil {
			return err
		}
	}
	t := &bkTree{bkRun: r, root: &root, old: old, w: w, fresh: map[string]bool{}}
	err = t.start()
	if r.count {
		if err != nil && r.ctx.Err() != nil {
			return err
		}
		return nil // o motivo aparece na cópia de verdade
	}
	if cerr := w.close(); cerr != nil && err == nil {
		err = cerr
	}
	if err != nil {
		var de *diskErr
		if errors.As(err, &de) || r.ctx.Err() != nil || t.touched {
			return err
		}
		return r.keep(root, err)
	}
	// O que sobrou da lista antiga foi apagado do servidor.
	for _, e := range t.old {
		if e.Type != "f" || t.fresh[r.set.key(e.stored())] {
			continue
		}
		store := path.Join(root.Store, e.stored())
		// Se agora há uma pasta ali, o arquivo já saiu para dar lugar a ela.
		if r.set.isDir(store) {
			continue
		}
		if err := r.displace(store); err != nil {
			return err
		}
		// Tira as pastas que ficaram vazias; o Remove falha nas outras.
		for d := path.Dir(store); under(d, root.Store) && r.set.isDir(d) && r.set.root.Remove(path.Join(bkNow, d)) == nil; d = path.Dir(d) {
		}
	}
	r.v.Roots = append(r.v.Roots, root)
	r.v.Files += root.Files
	r.v.Bytes += root.Bytes
	return nil
}

// bkTree percorre uma raiz no servidor.
type bkTree struct {
	*bkRun
	root    *bkRoot
	old     map[string]*bkEntry
	fresh   map[string]bool // nomes na cópia usados por esta versão
	w       *listWriter
	touched bool
}

func (t *bkTree) start() error {
	if err := realPath(t.root.Path); err != nil {
		return err
	}
	st, err := os.Lstat(t.root.Path)
	if err != nil {
		return err
	}
	if st.Mode().IsRegular() {
		t.root.File = true
		dir, err := os.OpenRoot(filepath.Dir(t.root.Path))
		if err != nil {
			return err
		}
		defer dir.Close()
		return t.visit(dir, filepath.Base(t.root.Path), ".", safeName(filepath.Base(t.root.Path)), st)
	}
	if !st.IsDir() {
		return errors.New("não é uma pasta")
	}
	dir, err := os.OpenRoot(t.root.Path)
	if err != nil {
		return err
	}
	defer dir.Close()
	l, err := dirNames(dir, ".")
	if err != nil {
		return err
	}
	if len(l) == 0 {
		n := 0
		for _, e := range t.old {
			if e.Type == "f" {
				n++
			}
		}
		if n > 0 && t.root.App == "" {
			return fmt.Errorf("a pasta está vazia, mas a última cópia tinha %d arquivos; confira se o disco dela está montado. A cópia anterior foi mantida", n)
		}
	}
	return t.dir(dir, ".", ".", st, l)
}

func (t *bkTree) emit(e *bkEntry) error {
	if t.count {
		return nil
	}
	if e.Store == string(e.Path) {
		e.Store = ""
	}
	name := func(m map[string]string, id uint32, look func(string) string) {
		k := strconv.FormatUint(uint64(id), 10)
		if _, ok := m[k]; !ok {
			m[k] = look(k)
		}
	}
	name(t.v.Users, e.UID, func(k string) string {
		if u, err := user.LookupId(k); err == nil {
			return u.Username
		}
		return ""
	})
	name(t.v.Groups, e.GID, func(k string) string {
		if g, err := user.LookupGroupId(k); err == nil {
			return g.Name
		}
		return ""
	})
	return t.w.add(e)
}

func newEntry(rel, store, typ string, st fs.FileInfo) *bkEntry {
	s := st.Sys().(*syscall.Stat_t)
	return &bkEntry{Path: rawName(rel), Store: store, Type: typ, Mode: uint32(s.Mode & 0o7777), UID: s.Uid, GID: s.Gid,
		MTime: syscall.TimespecToNsec(s.Mtim), CTime: syscall.TimespecToNsec(s.Ctim)}
}

func (t *bkTree) dir(d *os.Root, rel, store string, st fs.FileInfo, list []string) error {
	e := newEntry(rel, store, "d", st)
	if o := t.old[rel]; o != nil && o.Type == "d" && o.CTime == e.CTime {
		e.Xattr = o.Xattr
	} else if !t.count {
		if f, err := d.Open("."); err == nil {
			e.Xattr = readXattr(f)
			f.Close()
		}
	}
	if err := t.emit(e); err != nil {
		return err
	}
	stores := storeNames(list)
	for _, n := range list {
		if err := t.ctx.Err(); err != nil {
			return err
		}
		c, err := d.Lstat(n)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				if err := t.lost(path.Join(rel, n), err); err != nil {
					return err
				}
			}
			continue
		}
		if err := t.visit(d, n, path.Join(rel, n), path.Join(store, stores[n]), c); err != nil {
			return err
		}
	}
	return nil
}

// reason tira do erro o caminho, que já aparece no aviso.
func reason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "sem permissão"
	case errors.Is(err, syscall.EIO):
		return "erro de leitura, o disco pode estar com defeito"
	case errors.Is(err, syscall.ENOSPC):
		return "acabou o espaço no disco"
	}
	return err.Error()
}

func (t *bkTree) abs(rel string) string { return filepath.Join(t.root.Path, rel) }

// lost trata o que existe mas não pôde ser lido: avisa e mantém a cópia anterior.
func (t *bkTree) lost(rel string, why error) error {
	if netDown(why) { // cada arquivo esperaria a rede, e nada seria copiado
		return fmt.Errorf("o computador da pasta %s parou de responder durante a cópia", t.root.Path)
	}
	t.warn("%s não foi copiado: %s", t.abs(rel), reason(why))
	for _, p := range slices.Sorted(maps.Keys(t.old)) {
		e := t.old[p]
		if p != rel && !strings.HasPrefix(p, rel+"/") {
			continue
		}
		if err := t.emit(e); err != nil {
			return err
		}
		if e.Type == "f" {
			t.fresh[t.set.key(e.stored())] = true
			t.root.Files++
			t.root.Bytes += e.Size
		}
		delete(t.old, p)
	}
	return nil
}

func (t *bkTree) visit(d *os.Root, name, rel, store string, st fs.FileInfo) error {
	switch m := st.Mode(); {
	case m.IsDir():
		if dev := uint64(st.Sys().(*syscall.Stat_t).Dev); dev == t.destDev && t.destDev != 0 && !t.sameDev() {
			t.note("%s fica no próprio disco de backup e não foi copiada.", t.abs(rel))
			return nil
		}
		if p := t.abs(rel); slices.Contains(t.avoid, p) || slices.Contains([]string{"/proc", "/sys", "/dev", "/run"}, p) {
			t.note("%s não entra no backup.", p)
			return nil
		}
		// O que foi excluído fica de fora: ocuparia espaço e voltaria ao restaurar.
		if t.root.App == "" && isTrash(t.abs(rel)) {
			return nil
		}
		sub, err := d.OpenRoot(name)
		if err != nil {
			return t.lost(rel, err)
		}
		defer sub.Close()
		now, err := sub.Stat(".")
		if err != nil || !os.SameFile(st, now) {
			return nil // trocada durante a leitura; entra na próxima
		}
		l, err := dirNames(sub, ".")
		if err != nil {
			return t.lost(rel, err)
		}
		return t.dir(sub, rel, store, st, l)
	case m&fs.ModeSymlink != 0:
		l, err := d.Readlink(name)
		if err != nil {
			return nil
		}
		e := newEntry(rel, store, "l", st)
		e.Link = rawName(l)
		return t.emit(e)
	case m.IsRegular():
		return t.file(d, name, rel, store, st)
	}
	return nil // sockets, filas e dispositivos são criados de novo pelos programas
}

func (t *bkTree) note(format string, a ...any) {
	if !t.count {
		t.logf(format, a...)
	}
}

// sameDev diz se a própria raiz está no disco de backup (só acontece em testes:
// ao escolher as pastas, o painel recusa as que estão nesse disco).
func (t *bkTree) sameDev() bool {
	var st syscall.Stat_t
	return syscall.Stat(t.root.Path, &st) == nil && uint64(st.Dev) == t.destDev
}

func (t *bkTree) file(d *os.Root, name, rel, store string, st fs.FileInfo) error {
	e := newEntry(rel, store, "f", st)
	e.Size = st.Size()
	o := t.old[rel]
	if o != nil && (o.Type != "f" || o.stored() != store) {
		o = nil
	}
	full := path.Join(t.root.Store, store)
	if o != nil && o.Size == e.Size && o.MTime == e.MTime {
		if c, err := t.set.root.Lstat(path.Join(bkNow, full)); err == nil && c.Mode().IsRegular() && c.Size() == e.Size {
			if t.count {
				return nil
			}
			e.Hash, e.Xattr = o.Hash, o.Xattr
			if o.CTime != e.CTime {
				if f, err := openSame(d, name, st); err == nil {
					e.Xattr = readXattr(f)
					f.Close()
				}
			}
			return t.done(e)
		}
	}
	if t.count {
		t.need += e.Size
		return nil
	}
	if t.set.fat && e.Size >= 4<<30-1 {
		return t.lost(rel, errors.New("o disco de backup está em FAT32, que não aceita arquivos de 4 GB ou mais"))
	}
	for try := 0; ; try++ {
		f, err := openSame(d, name, st)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errSwapped) {
			return nil
		}
		if err != nil {
			return t.lost(rel, err)
		}
		n, sum, err := t.pull(f)
		var after fs.FileInfo
		if err == nil {
			after, err = f.Stat()
		}
		if err == nil {
			e.Xattr = readXattr(f)
		}
		f.Close()
		if err != nil {
			var de *diskErr
			if errors.As(err, &de) || t.ctx.Err() != nil {
				return err
			}
			return t.lost(rel, err)
		}
		changed := after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime())
		if changed && try == 0 && n < 256<<20 {
			st = after
			t.prog.bytes.Add(-n)
			e = newEntry(rel, store, "f", st)
			continue
		}
		if changed {
			t.note("%s estava sendo alterado durante a cópia.", t.abs(rel))
		}
		// A data é a de antes da leitura: se mudou no meio, a próxima copia de novo.
		e.Size, e.Hash = n, sum
		break
	}
	if err := t.place(full); err != nil {
		return err
	}
	t.v.Copied += e.Size
	return t.done(e)
}

func (t *bkTree) done(e *bkEntry) error {
	t.touched = true
	t.root.Files++
	t.root.Bytes += e.Size
	t.prog.files.Add(1)
	t.fresh[t.set.key(e.Store)] = true
	if o := t.old[string(e.Path)]; o != nil && o.stored() == e.Store {
		delete(t.old, string(e.Path))
	}
	return t.emit(e)
}

var errSwapped = errors.New("o arquivo foi trocado")

// openSame abre um arquivo sem seguir links e confere que é o mesmo da listagem.
func openSame(d *os.Root, name string, st fs.FileInfo) (*os.File, error) {
	f, err := d.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	now, err := f.Stat()
	if err == nil && (!now.Mode().IsRegular() || !os.SameFile(st, now)) {
		err = errSwapped
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// pull copia para um arquivo temporário no disco de backup.
func (r *bkRun) pull(src io.Reader) (n int64, sum []byte, err error) {
	dst, err := r.set.create(bkTmp)
	if err != nil {
		return 0, nil, onDisk(err)
	}
	defer dst.Close()
	h := sha256.New()
	for {
		if err := r.ctx.Err(); err != nil {
			return n, nil, err
		}
		k, rerr := src.Read(r.buf)
		if k > 0 {
			h.Write(r.buf[:k])
			if _, err := dst.Write(r.buf[:k]); err != nil {
				return n, nil, onDisk(err)
			}
			n += int64(k)
			r.prog.bytes.Add(int64(k))
		}
		if errors.Is(rerr, io.EOF) {
			return n, h.Sum(nil), onDisk(dst.Close())
		}
		if rerr != nil {
			return n, nil, rerr
		}
	}
}

// place põe o arquivo temporário no lugar, guardando antes o que estiver lá.
func (r *bkRun) place(store string) error {
	dir := path.Dir(store)
	if !r.dirs[dir] {
		// Um arquivo antigo pode estar onde agora existe uma pasta.
		p := ""
		for _, c := range strings.Split(dir, "/") {
			p = path.Join(p, c)
			if r.dirs[p] {
				continue
			}
			if st, err := r.set.root.Lstat(path.Join(bkNow, p)); err == nil && !st.IsDir() {
				if err := r.displace(p); err != nil {
					return err
				}
			}
			r.dirs[p] = true
		}
		if err := r.set.root.MkdirAll(path.Join(bkNow, dir), 0o700); err != nil {
			return onDisk(err)
		}
	}
	if err := r.displace(store); err != nil {
		return err
	}
	return onDisk(r.set.root.Rename(bkTmp, path.Join(bkNow, store)))
}

// displace tira algo de "atual" e guarda na pasta desta versão.
func (r *bkRun) displace(store string) error {
	from, to := path.Join(bkNow, store), path.Join(bkOld, r.id, store)
	if _, err := r.set.root.Lstat(from); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return onDisk(err)
	}
	if _, err := r.set.root.Lstat(to); err == nil {
		return onDisk(r.set.root.RemoveAll(from))
	}
	if err := r.set.root.MkdirAll(path.Dir(to), 0o700); err != nil {
		return onDisk(err)
	}
	return onDisk(r.set.root.Rename(from, to))
}

// finish guarda o que saiu da seleção e grava a versão.
func (r *bkRun) finish() error {
	dropped := false
	if r.prev != nil {
		for _, o := range r.prev.Roots {
			dropped = dropped || !slices.ContainsFunc(r.v.Roots, func(n bkRoot) bool { return n.Store == o.Store })
		}
	}
	if dropped {
		if err := r.set.sweep(r.id, len(r.v.Roots), r.v.Roots, r.displace); err != nil {
			return err
		}
	}
	r.v.Finished = time.Now()
	b, err := json.MarshalIndent(r.v, "", " ")
	if err != nil {
		return err
	}
	if err := r.set.sync(); err != nil {
		return onDisk(err)
	}
	tmp := path.Join(bkVers, r.id, "versao.tmp")
	f, err := r.set.create(tmp)
	if err != nil {
		return onDisk(err)
	}
	_, err = f.Write(b)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return onDisk(err)
	}
	if err := r.set.root.Rename(tmp, path.Join(bkVers, r.id, bkDone)); err != nil {
		return onDisk(err)
	}
	return onDisk(r.set.sync())
}

func (s *bkSet) sync() error {
	f, err := s.root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	// O pacote syscall não tem o syncfs em todos os processadores.
	nr, ok := map[string]uintptr{"amd64": 306, "arm64": 267, "arm": 373}[runtime.GOARCH]
	if !ok {
		syscall.Sync()
		return nil
	}
	if _, _, e := syscall.Syscall(nr, f.Fd(), 0, 0); e != 0 {
		return e
	}
	return nil
}

// sweep chama fn para cada arquivo de "atual" que não está na versão id.
func (s *bkSet) sweep(id string, n int, roots []bkRoot, fn func(store string) error) error {
	have := map[string]bool{}
	for i := range n {
		if err := s.entries(id, i, func(e *bkEntry) error {
			if e.Type == "f" {
				have[s.key(path.Join(roots[i].Store, e.stored()))] = true
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return s.files(bkNow, func(store string) error {
		if have[s.key(store)] {
			return nil
		}
		return fn(store)
	})
}

// files percorre os arquivos de uma pasta da cópia, apagando as pastas vazias.
func (s *bkSet) files(top string, fn func(rel string) error) error {
	var walk func(rel string) error
	walk = func(rel string) error {
		l, err := dirNames(s.root, path.Join(top, rel))
		if err != nil {
			return onDisk(err)
		}
		for _, n := range l {
			p := path.Join(rel, n)
			st, err := s.root.Lstat(path.Join(top, p))
			if err != nil {
				return onDisk(err)
			}
			if st.IsDir() {
				if err := walk(p); err != nil {
					return err
				}
				_ = s.root.Remove(path.Join(top, p)) // só sai se estiver vazia
			} else if err := fn(p); err != nil {
				return err
			}
		}
		return nil
	}
	return walk("")
}

// recover desfaz uma cópia que parou no meio, voltando à última versão completa.
func (s *bkSet) recover() error {
	vs, err := s.versions()
	if err != nil {
		return err
	}
	newest := ""
	if len(vs) > 0 {
		newest = vs[len(vs)-1].ID
	}
	made, err := dirNames(s.root, bkVers)
	if err != nil {
		return onDisk(err)
	}
	moved, err := dirNames(s.root, bkOld)
	if err != nil {
		return onDisk(err)
	}
	var broken []string
	for _, id := range append(made, moved...) {
		if id > newest && !slices.Contains(broken, id) {
			broken = append(broken, id)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(broken)))
	for _, id := range broken {
		top := path.Join(bkOld, id)
		if err := s.files(top, func(rel string) error {
			dir, p := path.Dir(rel), ""
			for _, c := range strings.Split(dir, "/") {
				p = path.Join(p, c)
				if st, err := s.root.Lstat(path.Join(bkNow, p)); err == nil && !st.IsDir() {
					if err := s.root.Remove(path.Join(bkNow, p)); err != nil {
						return onDisk(err)
					}
				}
			}
			to := path.Join(bkNow, rel)
			if err := s.root.MkdirAll(path.Dir(to), 0o700); err != nil {
				return onDisk(err)
			}
			if st, err := s.root.Lstat(to); err == nil && st.IsDir() {
				if err := s.root.RemoveAll(to); err != nil {
					return onDisk(err)
				}
			}
			return onDisk(s.root.Rename(path.Join(top, rel), to))
		}); err != nil {
			return err
		}
	}
	if len(broken) > 0 {
		if newest == "" {
			err = onDisk(s.root.RemoveAll(bkNow))
		} else {
			v := vs[len(vs)-1]
			err = s.sweep(v.ID, len(v.Roots), v.Roots, func(p string) error { return onDisk(s.root.Remove(path.Join(bkNow, p))) })
		}
		if err != nil {
			return err
		}
	}
	for _, id := range broken {
		if err := errors.Join(s.root.RemoveAll(path.Join(bkOld, id)), s.root.RemoveAll(path.Join(bkVers, id))); err != nil {
			return onDisk(err)
		}
	}
	if err := s.root.Remove(bkTmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return onDisk(err)
	}
	return nil
}

// prune apaga as versões mais antigas, deixando no máximo keep.
func (s *bkSet) prune(keep int) (removed int, err error) {
	vs, err := s.versions()
	if err != nil {
		return 0, err
	}
	for len(vs) > max(keep, 1) {
		dir := path.Join(bkVers, vs[0].ID)
		// Sem o versao.json ela deixa de existir, mesmo se a limpeza parar aqui.
		if err := s.root.Remove(path.Join(dir, bkDone)); err != nil {
			return removed, onDisk(err)
		}
		vs = vs[1:]
		removed++
	}
	if len(vs) == 0 {
		return removed, nil
	}
	valid := map[string]bool{}
	for _, v := range vs {
		valid[v.ID] = true
	}
	made, err := dirNames(s.root, bkVers)
	if err != nil {
		return removed, onDisk(err)
	}
	for _, id := range made {
		if !valid[id] && id < vs[0].ID {
			if err := s.root.RemoveAll(path.Join(bkVers, id)); err != nil {
				return removed, onDisk(err)
			}
		}
	}
	// O que a versão mais antiga tirou de lá só servia às que já foram apagadas.
	moved, err := dirNames(s.root, bkOld)
	if err != nil {
		return removed, onDisk(err)
	}
	for _, id := range moved {
		if id <= vs[0].ID {
			if err := s.root.RemoveAll(path.Join(bkOld, id)); err != nil {
				return removed, onDisk(err)
			}
		}
	}
	return removed, nil
}

// ---- leitura de uma versão ----

var errDamaged = errors.New("a cópia deste arquivo está danificada ou foi alterada no disco de backup")

// extract grava em w o arquivo de uma versão e confere o sha256.
// reset é chamado antes de cada tentativa.
func (s *bkSet) extract(ctx context.Context, id string, root bkRoot, e *bkEntry, reset func() (io.Writer, error)) error {
	moved, err := dirNames(s.root, bkOld)
	if err != nil {
		return err
	}
	store := path.Join(root.Store, e.stored())
	var places []string
	for _, m := range moved {
		if m > id {
			places = append(places, path.Join(bkOld, m, store))
		}
	}
	found := false
	for _, p := range append(places, path.Join(bkNow, store)) {
		f, err := s.root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() != e.Size {
			f.Close()
			continue
		}
		found = true
		w, err := reset()
		if err != nil {
			f.Close()
			return err
		}
		h := sha256.New()
		_, err = io.CopyBuffer(io.MultiWriter(w, h), ctxReader{ctx, f}, make([]byte, min(1<<20, max(e.Size, 512))))
		f.Close()
		if err != nil {
			return err
		}
		if bytes.Equal(h.Sum(nil), e.Hash) {
			return nil
		}
	}
	if !found {
		return errors.New("a cópia deste arquivo não está mais no disco de backup")
	}
	return errDamaged
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

// ---- atributos extras (ACL e capacidades) ----

func keepXattr(n string) bool {
	return strings.HasPrefix(n, "user.") || strings.HasPrefix(n, "system.posix_acl_") || n == "security.capability"
}

func readXattr(f *os.File) map[string][]byte {
	p := fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	n, err := syscall.Listxattr(p, nil)
	if err != nil || n <= 0 {
		return nil
	}
	b := make([]byte, n)
	if n, err = syscall.Listxattr(p, b); err != nil {
		return nil
	}
	var out map[string][]byte
	for _, k := range strings.Split(strings.TrimRight(string(b[:n]), "\x00"), "\x00") {
		if !keepXattr(k) {
			continue
		}
		n, err := syscall.Getxattr(p, k, nil)
		if err != nil || n <= 0 || n > 64<<10 {
			continue
		}
		v := make([]byte, n)
		if n, err = syscall.Getxattr(p, k, v); err == nil {
			if out == nil {
				out = map[string][]byte{}
			}
			out[k] = v[:n]
		}
	}
	return out
}
