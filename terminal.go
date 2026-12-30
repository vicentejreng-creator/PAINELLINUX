package main

import (
	"crypto/rand"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	maxUserTerminals = 8
	maxTerminals     = 32
)

// terminal é um shell de login do usuário da sessão, aberto num pseudoterminal.
type terminal struct {
	key [32]byte // sessão do painel que o abriu
	uid uint32
	pty *os.File
	cmd *exec.Cmd
}

// hangup avisa os programas do terminal que ele fechou, como faz a queda de um
// SSH. O kernel só avisa o su, que segura o SIGHUP, então avisamos o shell e o
// programa em primeiro plano. O shell repassa o aviso aos outros.
func (t *terminal) hangup() {
	hup := func(pid int) {
		_ = syscall.Kill(pid, syscall.SIGHUP)
		_ = syscall.Kill(pid, syscall.SIGCONT)
	}
	var fg int32
	if ioctl(t.pty, syscall.TIOCGPGRP, unsafe.Pointer(&fg)) == nil && fg > 1 {
		hup(-int(fg))
	}
	su := strconv.Itoa(t.cmd.Process.Pid)
	kids, _ := os.ReadFile("/proc/" + su + "/task/" + su + "/children")
	for _, k := range strings.Fields(string(kids)) {
		if pid, err := strconv.Atoi(k); err == nil && pid > 1 {
			hup(pid)
		}
	}
}

type terminals struct {
	mu sync.Mutex
	m  map[string]*terminal
}

func newTerminals() *terminals { return &terminals{m: map[string]*terminal{}} }

func (ts *terminals) add(t *terminal) (string, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	n := 0
	for _, o := range ts.m {
		if o.uid == t.uid {
			n++
		}
	}
	if n >= maxUserTerminals || len(ts.m) >= maxTerminals {
		return "", &httpError{429, "há terminais demais abertos; feche algum e tente de novo"}
	}
	id := rand.Text()
	ts.m[id] = t
	return id, nil
}

// closeAll encerra os terminais quando o painel vai parar.
func (ts *terminals) closeAll() {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for _, t := range ts.m {
		if t.cmd != nil {
			t.hangup()
		}
	}
}

func (ts *terminals) drop(id string) {
	ts.mu.Lock()
	delete(ts.m, id)
	ts.mu.Unlock()
}

// find só devolve terminais abertos pela mesma sessão do painel.
func (ts *terminals) find(r *http.Request) (*terminal, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.m[r.PathValue("id")]
	if t == nil || t.key != sessionKey(r) {
		return nil, &httpError{404, "este terminal já foi encerrado"}
	}
	return t, nil
}

func ioctl(f *os.File, req uintptr, arg unsafe.Pointer) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := c.Control(func(fd uintptr) { _, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg)) }); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

func openPty() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock, n int32
	if err = ioctl(master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err == nil {
		err = ioctl(master, syscall.TIOCGPTN, unsafe.Pointer(&n))
	}
	if err == nil {
		slave, err = os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
	}
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

type winsize struct{ Rows, Cols, X, Y uint16 }

func setSize(f *os.File, cols, rows int) error {
	if cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
		return bad("tamanho de terminal inválido")
	}
	ws := winsize{Rows: uint16(rows), Cols: uint16(cols)}
	return ioctl(f, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
}

// startShell abre o shell com "su -l", que troca para o usuário e passa pelo PAM:
// valem os grupos, limites, idioma e sessão do systemd, como num login comum.
func startShell(u *linuxUser, cols, rows int) (*exec.Cmd, *os.File, error) {
	master, slave, err := openPty()
	if err != nil {
		return nil, nil, fmt.Errorf("não consegui criar o terminal: %w", err)
	}
	defer slave.Close()
	c := exec.Command("su", "-l", "--", u.Name)
	c.Dir = "/"
	c.Env = []string{"TERM=xterm-256color", "PATH=" + os.Getenv("PATH")}
	c.Stdin, c.Stdout, c.Stderr = slave, slave, slave
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	err = setSize(master, cols, rows)
	if err == nil {
		// O dono do terminal é o usuário, como no login pelo SSH.
		err = slave.Chown(int(u.UID), -1)
	}
	if err == nil {
		err = slave.Chmod(0o600)
	}
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return c, master, nil
}

func fail(w http.ResponseWriter, err error) {
	wrap(func(*http.Request) (any, error) { return nil, err })(w, &http.Request{Body: http.NoBody})
}

// openTerminal responde com a saída do terminal enquanto ele estiver aberto. As
// teclas chegam por outro endereço. Assim o token continua no cabeçalho, o que
// um WebSocket aberto pelo navegador não permite.
func (s *server) openTerminal(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	var in struct{ Cols, Rows int }
	if err := decode(r, &in); err != nil {
		fail(w, err)
		return
	}
	// O servidor só percebe que o navegador saiu depois de ler o pedido inteiro.
	_, _ = io.Copy(io.Discard, r.Body)
	u, key := s.auth.user(r), sessionKey(r)
	if u == nil {
		fail(w, &httpError{401, "sessão expirada, entre novamente"})
		return
	}
	t := &terminal{key: key, uid: u.UID}
	id, err := s.terminals.add(t)
	if err != nil {
		fail(w, err)
		return
	}
	defer s.terminals.drop(id)
	cmd, pty, err := startShell(u, in.Cols, in.Rows)
	if err != nil {
		fail(w, err)
		return
	}
	s.terminals.mu.Lock()
	t.pty, t.cmd = pty, cmd
	s.terminals.mu.Unlock()
	log.Printf("terminal aberto por %s de %s", u.Name, clientIP(r))

	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	defer func() {
		select {
		case <-exited:
		default:
			t.hangup()
		}
		pty.Close()
		go func() {
			// Com SIGTERM o su encerra o shell que não saiu e fecha a sessão.
			for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
				select {
				case <-exited:
					return
				case <-time.After(5 * time.Second):
					_ = cmd.Process.Signal(sig)
				}
			}
		}()
		log.Printf("terminal de %s encerrado", u.Name)
	}()

	out, stop := make(chan []byte), make(chan struct{})
	defer close(stop)
	go func() {
		defer close(out)
		for {
			b := make([]byte, 16<<10)
			n, err := pty.Read(b)
			if n > 0 {
				select {
				case out <- b[:n]:
				case <-stop:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	h.Set("X-Terminal", id)
	rc := http.NewResponseController(w)
	send := func(b []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(time.Minute))
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	w.WriteHeader(200)
	if rc.Flush() != nil {
		return
	}
	defer rc.SetWriteDeadline(time.Time{})
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	var ended <-chan time.Time
	done := exited
	for {
		select {
		case b, ok := <-out:
			if !ok || !send(b) {
				return
			}
		case <-tick.C:
			// O byte nulo é ignorado na tela e revela conexões que caíram.
			if s.auth.sessionUser(key) == nil || !send([]byte{0}) {
				return
			}
		case <-done:
			// Um programa em segundo plano pode segurar o terminal: não esperamos por ele.
			done, ended = nil, time.After(300*time.Millisecond)
		case <-ended:
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (ts *terminals) input(r *http.Request) (any, error) {
	t, err := ts.find(r)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, bad("texto grande demais para colar de uma vez")
	}
	// Se o programa não estiver lendo, a escrita espera; o limite solta o pedido.
	_ = t.pty.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := t.pty.Write(b); err != nil {
		return nil, &httpError{409, "o terminal não está recebendo texto"}
	}
	return nil, nil
}

func (ts *terminals) resize(r *http.Request) (any, error) {
	t, err := ts.find(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Cols, Rows int }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	return nil, setSize(t.pty, in.Cols, in.Rows)
}
