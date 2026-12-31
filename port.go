package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	defaultPort  = 80
	fallbackPort = 8088 // usada quando a porta escolhida está ocupada
)

// bound é uma porta em que o painel está atendendo.
type bound struct {
	net.Listener
	port   int
	closed atomic.Bool
}

func (b *bound) stop() {
	b.closed.Store(true)
	b.Close()
}

// ports cuida da porta de acesso. A troca acontece em dois passos, para nunca
// deixar alguém trancado para fora: o painel passa a atender nas duas portas e só
// fica com a nova (e grava a escolha) depois que alguém a abre no navegador. Sem
// essa confirmação, por exemplo por causa de um firewall, a porta antiga continua.
type ports struct {
	srv  *http.Server
	tls  bool
	auth *auth
	apps *apps
	file string // configuração lida pelo systemd (PAINEL_ADDR)
	now  string // arquivo com a porta em uso, para o instalador mostrar
	wait time.Duration
	keep time.Duration // quanto a porta antiga ainda atende depois da troca

	mu    sync.Mutex
	host  string
	saved int // porta gravada na configuração
	cur   *bound
	old   *bound // porta anterior, prestes a fechar
	next  *bound // porta nova, à espera da confirmação
	code  string
	owner [32]byte // sessão que pediu a troca
}

func newPorts(a *auth, ap *apps, file, dataDir string) *ports {
	return &ports{auth: a, apps: ap, file: file, now: filepath.Join(dataDir, "porta-atual"), wait: 2 * time.Minute, keep: 10 * time.Second}
}

func splitAddr(addr string) (host string, port int, err error) {
	host, p, err := net.SplitHostPort(addr)
	if err == nil {
		port, err = net.LookupPort("tcp", p)
	}
	if err == nil && port == 0 {
		err = errors.New("porta 0")
	}
	if err != nil {
		err = fmt.Errorf("PAINEL_ADDR inválido (%q): %w", addr, err)
	}
	return
}

func listen(host string, port int) (*bound, error) {
	l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	return &bound{Listener: l, port: port}, nil
}

// firstFree devolve a primeira porta livre da lista e, depois, a partir de fallbackPort.
func firstFree(host string, prefer ...int) (*bound, error) {
	for p := fallbackPort; p < fallbackPort+200; p++ {
		prefer = append(prefer, p)
	}
	var err error
	for _, p := range prefer {
		var b *bound
		if b, err = listen(host, p); err == nil {
			return b, nil
		}
	}
	return nil, err
}

// open abre a porta configurada. Se outro programa a ocupou, o painel atende em
// outra porta, em vez de ficar fora do ar.
func (p *ports) open(addr string) error {
	host, port, err := splitAddr(addr)
	if err != nil {
		return err
	}
	os.Remove(p.now) // só volta a existir quando a porta estiver aberta
	b, err := listen(host, port)
	for i := 0; i < 3 && errors.Is(err, syscall.EADDRINUSE); i++ {
		time.Sleep(time.Second)
		b, err = listen(host, port)
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		if b, err = firstFree(host); err == nil {
			log.Printf("AVISO: a porta %d está ocupada por outro programa. O painel abriu na porta %d.", port, b.port)
		}
	}
	if err != nil {
		return err
	}
	p.host, p.saved, p.cur = host, port, b
	p.note()
	return nil
}

func (p *ports) note() {
	if err := writeAtomic(p.now, []byte(strconv.Itoa(p.cur.port)+"\n"), 0o644); err != nil {
		log.Printf("não consegui gravar %s: %v", p.now, err)
	}
}

func (p *ports) serve(b *bound) error {
	var err error
	if p.tls {
		err = p.srv.ServeTLS(b, "", "")
	} else {
		err = p.srv.Serve(b)
	}
	if b.closed.Load() {
		return nil
	}
	return err
}

// run atende até dar um erro. As portas fechadas de propósito não contam.
func (p *ports) run(srv *http.Server, cert, key string) error {
	p.srv = srv
	if cert != "" && key != "" {
		c, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return err
		}
		p.tls = true
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{c}, NextProtos: []string{"h2", "http/1.1"}}
	}
	if err := p.serve(p.cur); err != nil {
		return err
	}
	select {}
}

func (p *ports) state(*http.Request) (any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := 0
	if p.next != nil {
		next = p.next.port
	}
	return map[string]int{"port": p.cur.port, "saved": p.saved, "next": next, "default": defaultPort}, nil
}

func (p *ports) save(port int) error {
	if err := saveAddr(p.file, net.JoinHostPort(p.host, strconv.Itoa(port))); err != nil {
		return fmt.Errorf("não consegui gravar a porta em %s: %w", p.file, err)
	}
	p.saved = port
	return nil
}

// busy explica quem ocupa a porta, quando é um container.
func (p *ports) busy(port int) error {
	who := "outro programa deste servidor"
	cs, _ := p.apps.docker.ps(false)
	for _, c := range cs {
		for _, cp := range c.Ports {
			if cp.PublicPort == port && cp.Type == "tcp" {
				who = "o container " + c.name()
			}
		}
	}
	return &httpError{409, fmt.Sprintf("a porta %d já está em uso: %s. Escolha outra ou libere essa antes", port, who)}
}

// change começa a troca: passa a atender também na porta nova.
func (p *ports) change(r *http.Request) (any, error) {
	var in struct{ Port int }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Port < 1 || in.Port > 65535 {
		return nil, bad("use uma porta entre 1 e 65535")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if in.Port == p.cur.port {
		if in.Port == p.saved {
			return nil, bad("o painel já usa a porta %d", in.Port)
		}
		// Está nela só porque a configurada estava ocupada: basta gravar.
		if err := p.save(in.Port); err != nil {
			return nil, err
		}
		return map[string]any{"done": true}, nil
	}
	p.cancelNext()
	if p.old != nil {
		p.old.stop()
		p.old = nil
	}
	b, err := listen(p.host, in.Port)
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, p.busy(in.Port)
	}
	if err != nil {
		return nil, bad("não consegui abrir a porta %d: %v", in.Port, err)
	}
	// Um aplicativo parado não ocupa a porta agora, mas não ligaria mais.
	if name := p.apps.using(in.Port); name != "" {
		b.stop()
		return nil, &httpError{409, fmt.Sprintf("a porta %d é do aplicativo %s, que está parado; escolha outra porta para o painel", in.Port, name)}
	}
	p.next, p.code, p.owner = b, rand.Text(), sessionKey(r)
	go func() {
		if err := p.serve(b); err != nil {
			log.Printf("porta %d: %v", b.port, err)
		}
	}()
	time.AfterFunc(p.wait, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.next == b {
			log.Printf("a porta %d não foi confirmada; o painel continua na %d", b.port, p.cur.port)
			p.cancelNext()
		}
	})
	return map[string]any{"port": b.port, "code": p.code, "seconds": int(p.wait.Seconds())}, nil
}

func (p *ports) cancelNext() {
	if p.next != nil {
		p.next.stop()
	}
	p.next, p.code = nil, ""
}

func (p *ports) cancel(*http.Request) (any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cancelNext()
	return nil, nil
}

// confirm conclui a troca. Só vale chegando pela porta nova, o que prova que ela
// abre no aparelho da pessoa, e com o código entregue a quem pediu. Cada porta é um
// site diferente para o navegador, por isso devolve uma sessão nova.
func (p *ports) confirm(r *http.Request) (any, error) {
	var in struct{ Code string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next == nil || subtle.ConstantTimeCompare([]byte(in.Code), []byte(p.code)) != 1 {
		return nil, &httpError{410, "o prazo para confirmar a porta nova passou; o painel continua na porta anterior"}
	}
	a, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if a == nil || a.Port != p.next.port {
		return nil, bad("a confirmação precisa ser feita pela porta nova")
	}
	u := p.auth.sessionUser(p.owner)
	if u == nil || !u.Admin {
		p.cancelNext()
		return nil, &httpError{403, "a sessão que pediu a troca terminou; o painel continua na porta anterior"}
	}
	if err := p.save(p.next.port); err != nil {
		p.cancelNext()
		return nil, err
	}
	log.Printf("o painel mudou da porta %d para a %d, a pedido de %s", p.cur.port, p.next.port, u.Name)
	old := p.cur
	p.old, p.cur, p.next, p.code = old, p.next, nil, ""
	p.note()
	// A janela antiga ainda precisa saber que deu certo.
	time.AfterFunc(p.keep, old.stop)
	return map[string]any{"token": p.auth.newSession(u), "port": p.cur.port}, nil
}

// current é a porta em uso agora.
func (p *ports) current() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cur.port
}

var reAddr = regexp.MustCompile(`(?m)^[ \t]*PAINEL_ADDR=(.*)$`)

// saveAddr troca só a linha PAINEL_ADDR e preserva o resto do arquivo.
func saveAddr(file, addr string) error {
	mode := os.FileMode(0o644)
	b, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if fi, err := os.Stat(file); err == nil {
		mode = fi.Mode().Perm()
	}
	s, line := string(b), "PAINEL_ADDR="+addr
	if reAddr.MatchString(s) {
		s = reAddr.ReplaceAllLiteralString(s, line)
	} else {
		if s != "" && !strings.HasSuffix(s, "\n") {
			s += "\n"
		}
		s += line + "\n"
	}
	return writeAtomic(file, []byte(s), mode)
}

// fileAddr lê o endereço gravado na configuração; vale a última linha, como no systemd.
func fileAddr(file string) string {
	b, _ := os.ReadFile(file)
	addr := ""
	for _, m := range reAddr.FindAllStringSubmatch(string(b), -1) {
		addr = strings.Trim(strings.TrimSpace(m[1]), `"'`)
	}
	if addr == "" {
		addr = ":" + strconv.Itoa(defaultPort)
	}
	return addr
}

// waitPort lê a porta em uso. Logo depois de um reinício, espera o painel abri-la.
func waitPort(file string) int {
	for i := 0; ; i++ {
		n, _ := strconv.Atoi(readLine(file))
		if n != 0 || i == 25 || os.Geteuid() != 0 {
			return n
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// portCommand é o "painel-linux porta [N]", para usar pelo SSH se o painel não abrir.
func portCommand(file, dataDir string, args []string) error {
	host, port, err := splitAddr(fileAddr(file))
	if err != nil && len(args) == 0 {
		return err
	}
	now := filepath.Join(dataDir, "porta-atual")
	if len(args) == 0 {
		cur := waitPort(now)
		if cur == 0 {
			cur = port
		}
		fmt.Println(cur)
		return nil
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < 1 || n > 65535 || len(args) > 1 {
		return errors.New("use: sudo painel-linux porta NÚMERO (de 1 a 65535)")
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("execute com sudo: sudo painel-linux porta %d", n)
	}
	if n != waitPort(now) {
		b, err := listen(host, n)
		if err != nil {
			return fmt.Errorf("a porta %d não está livre: %w", n, err)
		}
		b.Close()
	}
	if err := saveAddr(file, net.JoinHostPort(host, strconv.Itoa(n))); err != nil {
		return err
	}
	os.Remove(now)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "systemctl", "restart", "painel-linux").CombinedOutput(); err != nil {
		return fmt.Errorf("a porta %d foi gravada, mas não consegui reiniciar o painel: %s", n, strings.TrimSpace(string(out)))
	}
	if got := waitPort(now); got != n {
		return fmt.Errorf("a porta %d foi gravada, mas o painel não abriu nela. Veja: sudo journalctl -u painel-linux", n)
	}
	fmt.Printf("O painel agora usa a porta %d.\n", n)
	return nil
}
