package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const ticketLife = 30 * time.Minute

// files é o lado do servidor do gerenciador de arquivos. Ele nunca abre um
// caminho por conta própria: tudo passa pelo processo auxiliar (files_helper.go).
type files struct {
	user func(*http.Request) *linuxUser
	jobs *jobs
	down func() []string // unidades de rede que não respondem; pode ser nil

	rootHome string // onde fica a lixeira do modo administrador

	mu      sync.Mutex
	tickets map[string]*ticket
}

// ticket libera um download por endereço comum, já que o navegador não envia o
// token da sessão em links, imagens e vídeos.
type ticket struct {
	header  string
	admin   bool
	paths   []string
	zip     bool
	expires time.Time
}

func newFiles(user func(*http.Request) *linuxUser, js *jobs) *files {
	return &files{user: user, jobs: js, rootHome: "/root", tickets: map[string]*ticket{}}
}

// actor diz com qual conta agir. Quem está no grupo sudo pode pedir o modo
// administrador; os outros usuários nunca saem da própria conta.
func (f *files) actor(r *http.Request) (*linuxUser, error) {
	return f.as(r, r.URL.Query().Get("admin") == "1")
}

func (f *files) as(r *http.Request, admin bool) (*linuxUser, error) {
	u := f.user(r)
	if u == nil {
		return nil, &httpError{401, "sessão expirada, entre novamente"}
	}
	if !admin {
		return u, nil
	}
	if !u.Admin {
		return nil, &httpError{403, "só usuários do grupo sudo podem usar o modo administrador"}
	}
	return &linuxUser{Name: "root", Groups: []uint32{0}, Home: u.Home, Admin: true}, nil
}

// call executa uma operação com as credenciais do usuário. body vai para a
// entrada e out recebe a saída. O arquivo só vem preenchido em "open".
func (f *files) call(ctx context.Context, u *linuxUser, q fileReq, body io.Reader, out io.Writer) (json.RawMessage, *os.File, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	ours, theirs := os.NewFile(uintptr(fds[0]), "painel"), os.NewFile(uintptr(fds[1]), "ajudante")
	conn, err := net.FileConn(ours)
	ours.Close()
	if err != nil {
		theirs.Close()
		return nil, nil, err
	}
	defer conn.Close()
	if f.down != nil && slices.Contains([]string{"places", "search", "trash-list", "trash-restore", "trash-purge"}, q.Op) {
		q.Down = f.down()
	}
	line, _ := json.Marshal(q)
	in := io.Reader(bytes.NewReader(append(line, '\n')))
	if body != nil {
		in = io.MultiReader(in, body)
	}
	c := exec.CommandContext(ctx, "/proc/self/exe", helperArg)
	c.Env = []string{"LC_ALL=C.UTF-8", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	c.Dir = "/"
	c.Stdin, c.Stdout = in, out
	c.ExtraFiles = []*os.File{theirs}
	c.WaitDelay = 5 * time.Second
	c.SysProcAttr = &syscall.SysProcAttr{}
	if os.Geteuid() == 0 {
		c.SysProcAttr.Credential = &syscall.Credential{Uid: u.UID, Gid: u.GID, Groups: u.Groups}
	} else if uint32(os.Geteuid()) != u.UID {
		theirs.Close()
		return nil, nil, errors.New("o painel precisa rodar como root para agir como outro usuário")
	}
	err = c.Start()
	theirs.Close()
	if err != nil {
		return nil, nil, err
	}
	type answer struct {
		b    []byte
		file *os.File
	}
	got := make(chan answer, 1)
	go func() {
		sock := conn.(*net.UnixConn)
		buf, oob := make([]byte, 64<<10), make([]byte, syscall.CmsgSpace(4))
		n, on, _, _, err := sock.ReadMsgUnix(buf, oob)
		a := answer{b: buf[:max(n, 0)]}
		if on > 0 {
			if msgs, e := syscall.ParseSocketControlMessage(oob[:on]); e == nil && len(msgs) == 1 {
				if r, e := syscall.ParseUnixRights(&msgs[0]); e == nil && len(r) == 1 {
					syscall.CloseOnExec(r[0])
					a.file = os.NewFile(uintptr(r[0]), "arquivo")
				}
			}
		}
		if err == nil && n > 0 {
			rest, _ := io.ReadAll(sock)
			a.b = append(a.b, rest...)
		}
		got <- a
	}()
	werr := c.Wait()
	a := <-got
	var res fileRes
	if json.Unmarshal(a.b, &res) != nil {
		err = errors.New("a operação foi interrompida")
		if werr != nil && ctx.Err() == nil {
			err = fmt.Errorf("a operação foi interrompida (%w)", werr)
		}
	} else if res.Error != "" {
		err = &httpError{res.Code, res.Error}
	}
	if err != nil {
		if a.file != nil {
			a.file.Close()
		}
		return nil, nil, err
	}
	return res.Data, a.file, nil
}

func (f *files) simple(r *http.Request, q fileReq) (any, error) {
	u, err := f.actor(r)
	if err != nil {
		return nil, err
	}
	if q.Op == "places" {
		q.Home = u.Home
	}
	b, _, err := f.call(r.Context(), u, q, nil, nil)
	if err != nil {
		return nil, err
	}
	if q.Op == "places" {
		return map[string]any{"places": b, "user": f.user(r).Name, "admin": f.user(r).Admin}, nil
	}
	return b, nil
}

func (f *files) places(r *http.Request) (any, error) { return f.simple(r, fileReq{Op: "places"}) }
func (f *files) list(r *http.Request) (any, error) {
	return f.simple(r, fileReq{Op: "list", Path: needPath(r.URL.Query().Get("path"))})
}
func (f *files) entry(r *http.Request) (any, error) {
	return f.simple(r, fileReq{Op: "entry", Path: needPath(r.URL.Query().Get("path"))})
}
func (f *files) usage(r *http.Request) (any, error) {
	return f.simple(r, fileReq{Op: "usage", Path: needPath(r.URL.Query().Get("path"))})
}
func (f *files) text(r *http.Request) (any, error) {
	return f.simple(r, fileReq{Op: "text", Path: needPath(r.URL.Query().Get("path"))})
}

// needPath troca o caminho vazio por um inválido, para o auxiliar recusar.
func needPath(p string) string {
	if p == "" {
		return "."
	}
	return p
}

func (f *files) change(op string) handler {
	return func(r *http.Request) (any, error) {
		var q fileReq
		if err := decode(r, &q); err != nil {
			return nil, err
		}
		f.record(r, op, q.Path)
		return f.simple(r, fileReq{Op: op, Path: needPath(q.Path), Name: q.Name, Mode: q.Mode})
	}
}

func (f *files) record(r *http.Request, op string, paths ...string) {
	if u, err := f.actor(r); err == nil {
		log.Printf("arquivos: %s (como %s) %s %q", f.user(r).Name, u.Name, op, paths)
	}
}

func (f *files) bulk(r *http.Request, op string) (any, error) {
	var in fileReq
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if len(in.Paths) == 0 {
		return nil, bad("nenhum item escolhido")
	}
	u, err := f.actor(r)
	if err != nil {
		return nil, err
	}
	q := fileReq{Op: op, Paths: in.Paths}
	title := "Excluir arquivos"
	if op == "delete" {
		q.Home, q.Forever = f.trashHome(u), in.Forever
		if !q.Forever {
			title = "Mover para a lixeira"
			if err := f.openTrashes(r.Context(), u, q); err != nil {
				return nil, err
			}
		}
	}
	if op == "transfer" {
		q.Path, q.Move, q.Conflict = needPath(in.Path), in.Move, in.Conflict
		title = "Copiar arquivos"
		if q.Move {
			title = "Mover arquivos"
		}
		if q.Conflict == "" {
			b, _, err := f.call(r.Context(), u, fileReq{Op: "conflicts", Path: q.Path, Paths: q.Paths}, nil, nil)
			if err != nil {
				return nil, err
			}
			var names []string
			if err := json.Unmarshal(b, &names); err != nil {
				return nil, err
			}
			if len(names) > 0 {
				return map[string]any{"conflicts": names}, nil
			}
		}
	}
	f.record(r, op, append([]string{q.Path}, q.Paths...)...)
	return f.jobs.start(title, func(j *job) error {
		_, _, err := f.call(context.Background(), u, q, nil, j)
		return err
	}), nil
}

func (f *files) transfer(r *http.Request) (any, error) { return f.bulk(r, "transfer") }
func (f *files) remove(r *http.Request) (any, error)   { return f.bulk(r, "delete") }

// upload recebe o conteúdo direto no corpo, sem limite de tamanho.
func (f *files) upload(w http.ResponseWriter, r *http.Request) {
	v, err := func() (any, error) {
		u, err := f.actor(r)
		if err != nil {
			return nil, err
		}
		if r.ContentLength < 0 {
			return nil, &httpError{411, "tamanho do envio não informado"}
		}
		p := r.URL.Query()
		q := fileReq{Op: "write", Path: needPath(p.Get("path")), Conflict: p.Get("conflict"), Parents: p.Get("parents") == "1", MTime: p.Get("mtime"), Size: r.ContentLength}
		if q.MTime != "" && q.Size > maxText {
			return nil, bad("texto grande demais (limite de 2 MB)")
		}
		f.record(r, "gravar", q.Path)
		b, _, err := f.call(r.Context(), u, q, r.Body, nil)
		return b, err
	}()
	if err != nil {
		he := fileError(err)
		writeJSON(w, he.code, map[string]string{"error": he.msg})
		return
	}
	writeJSON(w, 200, v)
}

func (f *files) ticket(r *http.Request) (any, error) {
	var in fileReq
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	u, err := f.actor(r)
	if err != nil {
		return nil, err
	}
	if len(in.Paths) == 0 {
		return nil, bad("nenhum item escolhido")
	}
	t := &ticket{header: r.Header.Get("Authorization"), admin: r.URL.Query().Get("admin") == "1", paths: in.Paths, zip: len(in.Paths) > 1, expires: time.Now().Add(ticketLife)}
	name := path.Base(in.Paths[0])
	if !t.zip {
		b, _, err := f.call(r.Context(), u, fileReq{Op: "stat", Path: needPath(in.Paths[0])}, nil, nil)
		if err != nil {
			return nil, err
		}
		var st struct{ Dir bool }
		if err := json.Unmarshal(b, &st); err != nil {
			return nil, err
		}
		t.zip = st.Dir
	} else {
		name = "arquivos"
	}
	if t.zip {
		if name == "/" {
			name = "sistema"
		}
		name += ".zip"
	}
	id := rand.Text()
	f.mu.Lock()
	for k, old := range f.tickets {
		if time.Now().After(old.expires) {
			delete(f.tickets, k)
		}
	}
	f.tickets[id] = t
	f.mu.Unlock()
	return map[string]string{"url": "/api/files/raw/" + id + "/" + url.PathEscape(name)}, nil
}

// inlineType diz quais arquivos podem abrir no navegador. HTML e afins ficam de
// fora: rodariam no endereço do painel, com acesso à sessão.
func inlineType(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".bmp", ".ico", ".svg", ".mp3", ".ogg", ".oga", ".opus", ".wav", ".flac", ".m4a", ".aac", ".mp4", ".m4v", ".webm", ".ogv", ".mov", ".mkv", ".pdf":
	default:
		return ""
	}
	known := map[string]string{".mkv": "video/x-matroska", ".mov": "video/quicktime", ".m4v": "video/mp4", ".mp4": "video/mp4", ".webm": "video/webm", ".ogv": "video/ogg", ".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac", ".m4a": "audio/mp4", ".aac": "audio/aac", ".avif": "image/avif", ".webp": "image/webp", ".bmp": "image/bmp", ".ico": "image/x-icon", ".pdf": "application/pdf", ".svg": "image/svg+xml"}
	ext := strings.ToLower(filepath.Ext(name))
	if t := known[ext]; t != "" {
		return t
	}
	return mime.TypeByExtension(ext)
}

func (f *files) raw(w http.ResponseWriter, r *http.Request) {
	fail := func(err error) {
		he := fileError(err)
		http.Error(w, he.msg, he.code)
	}
	f.mu.Lock()
	t := f.tickets[r.PathValue("ticket")]
	if t != nil && time.Now().After(t.expires) {
		t = nil
	}
	if t != nil {
		t.expires = time.Now().Add(ticketLife) // um vídeo pode durar mais que o prazo
	}
	f.mu.Unlock()
	if t == nil {
		fail(&httpError{404, "este link expirou, abra o arquivo de novo pelo painel"})
		return
	}
	// A sessão é conferida a cada uso: sair do painel também derruba os links.
	r2 := r.Clone(r.Context())
	r2.Header.Set("Authorization", t.header)
	u, err := f.as(r2, t.admin)
	if err != nil {
		fail(err)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	name := path.Base(t.paths[0])
	if t.zip {
		zw := &zipWriter{w: w, name: r.PathValue("name")}
		if _, _, err := f.call(r.Context(), u, fileReq{Op: "zip", Paths: t.paths}, nil, zw); err != nil {
			if zw.started {
				panic(http.ErrAbortHandler) // o navegador mostra o download como falho
			}
			fail(err)
		}
		return
	}
	_, file, err := f.call(r.Context(), u, fileReq{Op: "open", Path: needPath(t.paths[0])}, nil, nil)
	if err != nil {
		fail(err)
		return
	}
	if file == nil {
		fail(errors.New("não consegui abrir o arquivo"))
		return
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil || !st.Mode().IsRegular() {
		fail(bad("não é um arquivo comum"))
		return
	}
	typ, disp := inlineType(name), "attachment"
	if typ != "" && r.URL.Query().Get("ver") == "1" {
		disp = "inline"
	} else {
		typ = "application/octet-stream"
	}
	csp := "default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'"
	if typ != "application/pdf" { // o leitor de PDF do navegador não abre em sandbox
		csp += "; sandbox"
	}
	h.Set("Content-Security-Policy", csp)
	h.Set("Content-Type", typ)
	h.Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": name}))
	http.ServeContent(w, r, "", st.ModTime(), file)
}

// zipWriter só envia os cabeçalhos quando chega o primeiro dado, para um erro
// inicial ainda poder virar uma mensagem.
type zipWriter struct {
	w       http.ResponseWriter
	name    string
	started bool
}

func (z *zipWriter) Write(b []byte) (int, error) {
	if !z.started {
		z.started = true
		z.w.Header().Set("Content-Type", "application/zip")
		z.w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": z.name}))
	}
	return z.w.Write(b)
}
