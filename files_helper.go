package main

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Este arquivo é o lado sem privilégios do gerenciador de arquivos. O painel
// roda como root, então cada operação acontece em um processo separado que já
// nasce com o usuário e os grupos de quem está logado. Quem decide o que pode
// ser lido ou alterado é o próprio Linux.
//
// Protocolo: a primeira linha da entrada é o pedido em JSON e o resto é o
// conteúdo enviado. A resposta em JSON sai pelo descritor 3 e os dados ou o
// progresso saem pela saída padrão.

const (
	helperArg = "ajudante-arquivos"
	maxText   = 2 << 20
)

type fileReq struct {
	Op       string   `json:"op"`
	Path     string   `json:"path,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	Name     string   `json:"name,omitempty"`
	Home     string   `json:"home,omitempty"`
	Conflict string   `json:"conflict,omitempty"` // "", "replace" ou "rename"
	Move     bool     `json:"move,omitempty"`
	Parents  bool     `json:"parents,omitempty"`
	Size     int64    `json:"size,omitempty"`
	Mode     uint32   `json:"mode,omitempty"`
	MTime    string   `json:"mtime,omitempty"`
	Forever  bool     `json:"forever,omitempty"` // excluir sem passar pela lixeira
	All      bool     `json:"all,omitempty"`     // a lixeira inteira
	Hidden   bool     `json:"hidden,omitempty"`
	Down     []string `json:"down,omitempty"` // unidades de rede que não respondem
}

type fileRes struct {
	Code  int             `json:"code,omitempty"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

type fileEntry struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // dir, file, other
	Link  string `json:"link,omitempty"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"` // milissegundos
	Mode  uint32 `json:"mode"`
	Owner string `json:"owner"`
	Group string `json:"group"`
	Mine  bool   `json:"mine"` // pode mudar as permissões
}

// fileError traduz os erros mais comuns do sistema.
func fileError(err error) *httpError {
	var he *httpError
	if errors.As(err, &he) {
		return he
	}
	name := ""
	var pe *fs.PathError
	var le *os.LinkError
	if errors.As(err, &pe) {
		name = ": " + pe.Path
	} else if errors.As(err, &le) {
		name = ": " + le.Old
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return &httpError{403, "seu usuário não tem permissão" + name}
	case errors.Is(err, fs.ErrNotExist):
		return &httpError{404, "não encontrado" + name}
	case errors.Is(err, fs.ErrExist):
		return &httpError{409, "já existe" + name}
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return &httpError{507, "não há espaço livre no disco"}
	case netDown(err):
		return &httpError{502, "a unidade de rede não está respondendo; confira se o outro computador está ligado"}
	case errors.Is(err, syscall.EROFS):
		return &httpError{403, "este disco está somente para leitura"}
	case errors.Is(err, syscall.ENOTDIR):
		return &httpError{400, "não é uma pasta" + name}
	case errors.Is(err, syscall.ENAMETOOLONG):
		return &httpError{400, "nome longo demais"}
	}
	return &httpError{500, err.Error()}
}

func cleanPath(p string) (string, error) {
	if !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", bad("caminho inválido")
	}
	return filepath.Clean(p), nil
}

func checkName(n string) error {
	if n == "" || n == "." || n == ".." || len(n) > 255 || strings.ContainsAny(n, "/\x00") {
		return bad("nome inválido")
	}
	return nil
}

func helperMain() {
	syscall.Umask(0o022)
	ctl := os.NewFile(3, "controle")
	conn, err := net.FileConn(ctl)
	if err != nil {
		fmt.Fprintln(os.Stderr, "uso interno do painel")
		os.Exit(2)
	}
	ctl.Close()
	sock := conn.(*net.UnixConn)
	in := bufio.NewReaderSize(os.Stdin, 256<<10)
	var req fileReq
	line, err := in.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &req)
	}
	var data any
	var file *os.File
	if err == nil {
		data, file, err = runFileOp(req, in, os.Stdout)
	}
	var res fileRes
	if err != nil {
		he := fileError(err)
		res.Code, res.Error = he.code, he.msg
	} else {
		res.Data, _ = json.Marshal(data)
	}
	b, _ := json.Marshal(res)
	if file != nil {
		_, _, err = sock.WriteMsgUnix(b, syscall.UnixRights(int(file.Fd())), nil)
	} else {
		_, err = sock.Write(b)
	}
	if err != nil {
		os.Exit(1)
	}
}

func runFileOp(q fileReq, in io.Reader, out io.Writer) (any, *os.File, error) {
	var err error
	downMounts = q.Down
	if q.Path != "" {
		if q.Path, err = cleanPath(q.Path); err != nil {
			return nil, nil, err
		}
	}
	for i := range q.Paths {
		if q.Paths[i], err = cleanPath(q.Paths[i]); err != nil {
			return nil, nil, err
		}
	}
	var v any
	switch q.Op {
	case "places":
		v = places(q.Home)
	case "list":
		v, err = listDir(q.Path)
	case "open":
		f, st, err := openRegular(q.Path)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"size": st.Size()}, f, nil
	case "stat":
		var st fs.FileInfo
		if st, err = os.Stat(q.Path); err == nil {
			v = map[string]bool{"dir": st.IsDir()}
		}
	case "entry":
		var st fs.FileInfo
		if st, err = os.Lstat(q.Path); err == nil {
			v = newNames().entry(q.Path, st)
		}
	case "usage":
		v, err = measure(q.Path, 20*time.Second)
	case "access":
		switch {
		case syscall.Access(q.Path, 7) == nil:
			v = "write"
		case syscall.Access(q.Path, 5) == nil:
			v = "read"
		default:
			v = "none"
		}
	case "text":
		v, err = readText(q.Path)
	case "write":
		v, err = writeFile(q, in)
	case "mkdir":
		if err = checkName(filepath.Base(q.Path)); err == nil {
			err = os.Mkdir(q.Path, 0o777)
		}
	case "rename":
		err = renameFile(q.Path, q.Name)
	case "chmod":
		err = chmodFile(q.Path, q.Mode)
	case "conflicts":
		v = conflicts(q.Paths, q.Path)
	case "transfer":
		err = transfer(q, out)
	case "delete":
		if q.Forever {
			err = deleteAll(q.Paths, out)
		} else {
			err = trashAll(q.Paths, q.Home, out)
		}
	case "trash-prepare":
		v, err = trashPrepare(q.Paths, q.Home)
	case "trash-list":
		v, err = trashList(q.Home)
	case "trash-restore":
		err = trashRestore(q, out)
	case "trash-purge":
		err = trashPurge(q, out)
	case "search":
		err = searchFiles(q, out)
	case "unzip":
		err = unzipFile(q.Path, out)
	case "zip":
		err = zipAll(q.Paths, out)
	default:
		err = bad("operação desconhecida")
	}
	return v, nil, err
}

// ---- leitura ----

// mountPoints devolve os pontos de montagem e o dispositivo de cada um.
func mountPoints() [][2]string {
	b, _ := os.ReadFile("/proc/self/mounts")
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var out [][2]string
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) > 1 {
			out = append(out, [2]string{unescape.Replace(f[1]), unescape.Replace(f[0])})
		}
	}
	return out
}

// downMounts são as unidades de rede sem resposta. Olhar dentro delas prenderia a
// lista de lugares, a lixeira e a busca por vários segundos.
var downMounts []string

func liveMounts() [][2]string {
	return slices.DeleteFunc(mountPoints(), func(m [2]string) bool { return slices.Contains(downMounts, m[0]) })
}

func places(home string) []map[string]string {
	can := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.IsDir() && syscall.Access(p, 5) == nil
	}
	out := []map[string]string{}
	add := func(name, path, icon string) {
		if can(path) && !slices.ContainsFunc(out, func(m map[string]string) bool { return m["path"] == path }) {
			out = append(out, map[string]string{"name": name, "path": path, "icon": icon})
		}
	}
	if home != "" && home != "/" {
		add("Minha pasta", home, "home")
	}
	add("Sistema", "/", "disk")
	add("Aplicativos", "/srv/painel", "box")
	for _, m := range liveMounts() {
		icon := "disk"
		if strings.HasPrefix(m[1], "//") {
			icon = "net"
		}
		for _, base := range []string{"/mnt/", "/media/", "/srv/"} {
			if strings.HasPrefix(m[0], base) {
				add(filepath.Base(m[0]), m[0], icon)
			}
		}
	}
	return out
}

type nameCache map[uint32]string

func (c nameCache) get(id uint32, look func(string) (string, error)) string {
	if n, ok := c[id]; ok {
		return n
	}
	s := strconv.FormatUint(uint64(id), 10)
	if n, err := look(s); err == nil {
		c[id] = n
	} else {
		c[id] = s
	}
	return c[id]
}

// names guarda os nomes de usuários e grupos já consultados.
type names struct{ users, groups nameCache }

func newNames() names { return names{nameCache{}, nameCache{}} }

func (n names) entry(p string, st fs.FileInfo) fileEntry {
	me := uint32(os.Geteuid())
	e := fileEntry{Name: filepath.Base(p), Type: "other", Size: st.Size(), MTime: st.ModTime().UnixMilli(), Mode: uint32(st.Mode().Perm())}
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		e.Owner = n.users.get(s.Uid, func(id string) (string, error) {
			u, err := user.LookupId(id)
			if err != nil {
				return "", err
			}
			return u.Username, nil
		})
		e.Group = n.groups.get(s.Gid, func(id string) (string, error) {
			g, err := user.LookupGroupId(id)
			if err != nil {
				return "", err
			}
			return g.Name, nil
		})
		e.Mine = me == 0 || me == s.Uid
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		e.Link, _ = os.Readlink(p)
		e.Mine = false
		if t, err := os.Stat(p); err == nil {
			st = t
			e.Size = t.Size()
		}
	}
	if st.IsDir() {
		e.Type, e.Size = "dir", 0
	} else if st.Mode().IsRegular() {
		e.Type = "file"
	}
	return e
}

func listDir(dir string) (any, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	n := newNames()
	out := make([]fileEntry, 0, len(des))
	for _, de := range des {
		st, err := de.Info()
		if err != nil {
			continue // apagado enquanto a pasta era lida
		}
		out = append(out, n.entry(filepath.Join(dir, de.Name()), st))
	}
	return map[string]any{"path": dir, "writable": syscall.Access(dir, 3) == nil, "entries": out}, nil
}

type fileUsage struct {
	Bytes   int64  `json:"bytes"`
	Files   int    `json:"files"`
	Dirs    int    `json:"dirs"`
	Denied  int    `json:"denied"`  // pastas que o usuário não pode ler
	Partial bool   `json:"partial"` // passou do tempo: há mais do que foi contado
	Total   uint64 `json:"total"`   // disco onde o item está
	Free    uint64 `json:"free"`
}

// measure soma o conteúdo de uma pasta, sem entrar em outros discos montados
// dentro dela. O limite evita ocupar um disco grande por muito tempo.
func measure(root string, limit time.Duration) (any, error) {
	st, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	dev := func(i fs.FileInfo) uint64 { return uint64(i.Sys().(*syscall.Stat_t).Dev) }
	var u fileUsage
	u.Total, _, u.Free = usage(root)
	end := time.Now().Add(limit)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if time.Now().After(end) {
			u.Partial = true
			return fs.SkipAll
		}
		if err != nil {
			u.Denied++
			return nil
		}
		i, err := d.Info()
		if err != nil {
			return nil
		}
		switch {
		case d.IsDir() && dev(i) != dev(st):
			return fs.SkipDir
		case d.IsDir() && p != root:
			u.Dirs++
		case !d.IsDir():
			u.Files++
			if i.Mode().IsRegular() {
				u.Bytes += i.Size()
			}
		}
		return nil
	})
	return u, err
}

// openRegular só abre arquivos comuns: um FIFO ou dispositivo travaria a leitura.
func openRegular(p string) (*os.File, fs.FileInfo, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil, bad("não é um arquivo comum")
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	if st, err = f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, nil, bad("não é um arquivo comum")
	}
	return f, st, nil
}

func readText(p string) (any, error) {
	f, st, err := openRegular(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st.Size() > maxText {
		return nil, bad("arquivo grande demais para editar aqui (limite de 2 MB)")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxText+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxText || !utf8.Valid(b) || slices.Contains(b, 0) {
		return nil, bad("este arquivo não é texto")
	}
	return map[string]any{"text": string(b), "mtime": strconv.FormatInt(st.ModTime().UnixNano(), 10), "writable": syscall.Access(p, 2) == nil}, nil
}

// ---- gravação ----

// freeName acrescenta um número ao nome até achar um que não exista.
func freeName(p string) string {
	dir, base := filepath.Split(p)
	ext := filepath.Ext(base)
	if ext == base {
		ext = ""
	}
	stem := strings.TrimSuffix(base, ext)
	for i := 2; ; i++ {
		n := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Lstat(n); errors.Is(err, fs.ErrNotExist) || i > 9999 {
			return n
		}
	}
}

// replaceWith grava num arquivo temporário da mesma pasta e só então troca, para
// uma falha no meio nunca estragar o arquivo que já existia.
func replaceWith(dst string, mode fs.FileMode, fill func(*os.File) error) error {
	f, err := os.CreateTemp(filepath.Dir(dst), ".painel-envio-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = fill(f)
	if err == nil {
		// Discos exFAT e NTFS não guardam permissões e podem recusar o chmod.
		if e := f.Chmod(mode); e != nil && !errors.Is(e, syscall.EPERM) && !errors.Is(e, syscall.ENOTSUP) {
			err = e
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), dst)
}

func writeFile(q fileReq, in io.Reader) (any, error) {
	dst := q.Path
	if err := checkName(filepath.Base(dst)); err != nil {
		return nil, err
	}
	if q.Parents {
		if err := os.MkdirAll(filepath.Dir(dst), 0o777); err != nil {
			return nil, err
		}
	}
	if q.MTime != "" { // edição: segue o link e confere se ninguém mudou antes
		real, err := filepath.EvalSymlinks(dst)
		if err != nil {
			return nil, err
		}
		dst = real
	}
	fill := func(f *os.File) error {
		n, err := io.Copy(f, in)
		if err == nil && n != q.Size {
			err = bad("envio interrompido")
		}
		return err
	}
	mode := fs.FileMode(0o644)
	st, err := os.Lstat(dst)
	if errors.Is(err, fs.ErrNotExist) && q.MTime == "" {
		return map[string]string{"name": filepath.Base(dst)}, replaceWith(dst, mode, fill)
	}
	if err != nil {
		return nil, err
	}
	switch {
	case q.MTime != "":
		if strconv.FormatInt(st.ModTime().UnixNano(), 10) != q.MTime {
			return nil, &httpError{409, "o arquivo foi alterado por outro programa depois que você abriu; copie seu texto e abra de novo"}
		}
		return nil, saveText(dst, st, in, q.Size)
	case q.Conflict == "rename":
		dst = freeName(dst)
	case q.Conflict != "replace":
		return nil, &httpError{409, "já existe: " + filepath.Base(dst)}
	case st.IsDir():
		return nil, bad("já existe uma pasta com o nome %s", filepath.Base(dst))
	default:
		// Trocar o arquivo exige poder escrever nele, e não só na pasta.
		if st.Mode().IsRegular() {
			if err := syscall.Access(dst, 2); err != nil {
				return nil, &fs.PathError{Op: "write", Path: dst, Err: err}
			}
			mode = st.Mode().Perm()
		}
	}
	return map[string]string{"name": filepath.Base(dst)}, replaceWith(dst, mode, fill)
}

// saveText grava por cima mantendo dono, permissões e links físicos. O texto
// chega inteiro antes de o arquivo ser tocado e volta ao original se falhar.
func saveText(dst string, st fs.FileInfo, in io.Reader, size int64) error {
	if !st.Mode().IsRegular() || st.Size() > maxText {
		return bad("este arquivo não pode ser editado aqui")
	}
	text, err := io.ReadAll(io.LimitReader(in, maxText+1))
	if err != nil {
		return err
	}
	if int64(len(text)) != size {
		return bad("envio interrompido")
	}
	f, err := os.OpenFile(dst, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	old, err := io.ReadAll(io.LimitReader(f, maxText+1))
	if err != nil {
		return err
	}
	put := func(b []byte) error {
		if _, err := f.WriteAt(b, 0); err != nil {
			return err
		}
		if err := f.Truncate(int64(len(b))); err != nil {
			return err
		}
		return f.Sync()
	}
	if err := put(text); err != nil {
		if e := put(old); e != nil {
			return fmt.Errorf("falha ao gravar e ao restaurar %s: %w", dst, e)
		}
		return err
	}
	return nil
}

func renameFile(p, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if err := guardPath(p, "renomear"); err != nil {
		return err
	}
	dst := filepath.Join(filepath.Dir(p), name)
	src, err := os.Lstat(p)
	if err != nil {
		return err
	}
	// Em discos que ignoram maiúsculas, "Foto" e "foto" são o mesmo arquivo.
	if st, err := os.Lstat(dst); err == nil && !os.SameFile(src, st) {
		return &httpError{409, "já existe: " + name}
	}
	return os.Rename(p, dst)
}

func chmodFile(p string, mode uint32) error {
	if mode > 0o777 {
		return bad("permissão inválida")
	}
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !st.IsDir() && !st.Mode().IsRegular() {
		return bad("as permissões deste item não podem ser mudadas")
	}
	// Mantém setuid, setgid e sticky, que a tela não mostra.
	return os.Chmod(p, st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)|fs.FileMode(mode))
}

var systemDirs = []string{"/", "/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib32", "/lib64", "/media", "/mnt", "/opt", "/proc", "/root", "/run", "/sbin", "/srv", "/sys", "/tmp", "/usr", "/var", "/var/lib"}

// guardPath impede apagar ou mover pastas essenciais e pastas com discos montados,
// o que apagaria o conteúdo do disco inteiro.
func guardPath(p, verb string) error {
	parent, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return err
	}
	real := filepath.Join(parent, filepath.Base(p))
	if slices.Contains(systemDirs, real) {
		return &httpError{403, "não é possível " + verb + " " + real + ": o sistema depende dessa pasta"}
	}
	for _, m := range mountPoints() {
		if m[0] == real || strings.HasPrefix(m[0], real+"/") {
			return &httpError{409, "não é possível " + verb + " " + filepath.Base(p) + ": há um disco montado em " + m[0]}
		}
	}
	return nil
}

func deleteAll(paths []string, out io.Writer) error {
	for _, p := range paths {
		if err := guardPath(p, "excluir"); err != nil {
			return err
		}
	}
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			return err
		}
		if err := os.RemoveAll(p); err != nil {
			return err
		}
		fmt.Fprintf(out, "Excluído: %s\n", p)
	}
	return nil
}

func conflicts(paths []string, dest string) []string {
	out := []string{}
	for _, p := range paths {
		if filepath.Dir(p) == dest {
			continue // copiar na mesma pasta sempre gera outro nome
		}
		if _, err := os.Lstat(filepath.Join(dest, filepath.Base(p))); err == nil {
			out = append(out, filepath.Base(p))
		}
	}
	return out
}

// ---- copiar e mover ----

type copier struct {
	replace     bool
	keepOwner   bool
	done, total int64
	last        time.Time
	out         io.Writer
}

func (c *copier) Write(b []byte) (int, error) {
	c.done += int64(len(b))
	if time.Since(c.last) > 2*time.Second {
		c.last = time.Now()
		fmt.Fprintf(c.out, "%d de %d MB\n", c.done/1e6, c.total/1e6)
	}
	return len(b), nil
}

func transfer(q fileReq, out io.Writer) error {
	dest, err := filepath.EvalSymlinks(q.Path)
	if err != nil {
		return err
	}
	if st, err := os.Stat(dest); err != nil || !st.IsDir() {
		return bad("o destino não é uma pasta")
	}
	c := &copier{replace: q.Conflict == "replace", keepOwner: q.Move, out: out, last: time.Now()}
	for i, p := range q.Paths {
		parent, err := filepath.EvalSymlinks(filepath.Dir(p))
		if err != nil {
			return err
		}
		real := filepath.Join(parent, filepath.Base(p))
		q.Paths[i] = real
		if dest == real || strings.HasPrefix(dest, real+"/") {
			return bad("não é possível colocar %s dentro dela mesma", filepath.Base(p))
		}
		if q.Move {
			if parent == dest {
				return bad("%s já está nessa pasta", filepath.Base(p))
			}
			if err := guardPath(real, "mover"); err != nil {
				return err
			}
		}
		filepath.WalkDir(real, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if st, err := d.Info(); err == nil {
					c.total += st.Size()
				}
			}
			return nil
		})
	}
	for _, p := range q.Paths {
		dst := filepath.Join(dest, filepath.Base(p))
		if _, err := os.Lstat(dst); err == nil {
			if q.Conflict == "rename" || filepath.Dir(p) == dest {
				dst = freeName(dst)
			} else if !c.replace {
				return &httpError{409, "já existe: " + filepath.Base(p)}
			}
		}
		if q.Move {
			err = c.move(p, dst)
		} else {
			err = c.copy(p, dst)
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Pronto: %s\n", dst)
	}
	return nil
}

// target confere o que já existe no destino. Pastas se juntam e arquivos são
// trocados, mas um nunca substitui o outro.
func (c *copier) target(src fs.FileInfo, dst string) (exists bool, err error) {
	st, err := os.Lstat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if os.SameFile(src, st) {
		return true, bad("origem e destino são o mesmo arquivo: %s", dst)
	}
	if st.IsDir() != src.IsDir() {
		return true, &httpError{409, "já existe um item de outro tipo em " + dst}
	}
	if !st.IsDir() && !c.replace {
		return true, &httpError{409, "já existe: " + dst}
	}
	return true, nil
}

func (c *copier) move(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	exists, err := c.target(st, dst)
	if err != nil {
		return err
	}
	if !exists || !st.IsDir() {
		err := os.Rename(src, dst)
		if !errors.Is(err, syscall.EXDEV) {
			return err
		}
		// Outro disco: só apaga a origem depois de copiar tudo.
		if err := c.copy(src, dst); err != nil {
			return err
		}
		return os.RemoveAll(src)
	}
	des, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, d := range des {
		if err := c.move(filepath.Join(src, d.Name()), filepath.Join(dst, d.Name())); err != nil {
			return err
		}
	}
	return os.Remove(src)
}

func (c *copier) copy(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	exists, err := c.target(st, dst)
	if err != nil {
		return err
	}
	own := func(p string) {
		if s, ok := st.Sys().(*syscall.Stat_t); ok && c.keepOwner {
			_ = os.Lchown(p, int(s.Uid), int(s.Gid)) // só o root consegue
		}
	}
	switch {
	case st.IsDir():
		if !exists {
			if err := os.Mkdir(dst, 0o700); err != nil {
				return err
			}
		}
		des, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, d := range des {
			if err := c.copy(filepath.Join(src, d.Name()), filepath.Join(dst, d.Name())); err != nil {
				return err
			}
		}
		if !exists {
			own(dst)
			_ = os.Chmod(dst, st.Mode().Perm())
			_ = os.Chtimes(dst, time.Time{}, st.ModTime())
		}
		return nil
	case st.Mode()&fs.ModeSymlink != 0:
		to, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if exists {
			if err := os.Remove(dst); err != nil {
				return err
			}
		}
		if err := os.Symlink(to, dst); err != nil {
			return err
		}
		own(dst)
		return nil
	case st.Mode().IsRegular():
		f, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		err = replaceWith(dst, st.Mode().Perm(), func(t *os.File) error {
			_, err := io.Copy(t, io.TeeReader(f, c))
			return err
		})
		if err != nil {
			return err
		}
		own(dst)
		_ = os.Chtimes(dst, time.Time{}, st.ModTime())
		return nil
	}
	return bad("%s é um arquivo especial e não pode ser copiado", src)
}

// ---- baixar pasta ----

func zipAll(paths []string, out io.Writer) error {
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			return err
		}
	}
	z := zip.NewWriter(out)
	var skipped []string
	for _, root := range paths {
		base := filepath.Dir(root)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			rel, _ := filepath.Rel(base, p)
			if err != nil {
				skipped = append(skipped, rel)
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			st, err := d.Info()
			if err != nil {
				return nil
			}
			h, err := zip.FileInfoHeader(st)
			if err != nil {
				return err
			}
			h.Name = filepath.ToSlash(rel)
			if d.IsDir() {
				h.Name += "/"
				_, err := z.CreateHeader(h)
				return err
			}
			f, _, err := openRegular(p)
			if err != nil || d.Type()&fs.ModeSymlink != 0 {
				if f != nil {
					f.Close()
				}
				skipped = append(skipped, rel)
				return nil
			}
			defer f.Close()
			h.Method = zip.Deflate
			w, err := z.CreateHeader(h)
			if err != nil {
				return err
			}
			_, err = io.Copy(w, f)
			return err
		})
		if err != nil {
			return err
		}
	}
	if len(skipped) > 0 {
		w, err := z.Create("NAO-INCLUIDOS.txt")
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "Estes itens ficaram de fora por serem atalhos, arquivos especiais ou por falta de permissão:\n\n%s\n", strings.Join(skipped, "\n"))
	}
	return z.Close()
}
