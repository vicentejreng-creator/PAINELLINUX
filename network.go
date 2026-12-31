package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// network liga ao servidor pastas compartilhadas por outros computadores (SMB, o
// compartilhamento do Windows), como o "Mapear unidade de rede" de lá. Cada uma
// aparece em /mnt/NOME, como um disco.
//
// Quem monta é o painel, e não o fstab: assim um computador desligado não atrasa a
// partida do servidor, e a unidade volta sozinha quando ele for ligado.
type network struct {
	store   string // lista, em JSON
	secrets string // pasta com um arquivo de usuário e senha por unidade
	storage *storage
	jobs    *jobs

	mu    sync.Mutex // protege a lista e o estado; nunca fica travado durante uma espera
	units []*netUnit
	setup sync.Mutex // instalação dos programas
}

type netConf struct {
	ID       string `json:"id"`
	Name     string `json:"name"` // pasta em /mnt
	Host     string `json:"host"`
	Share    string `json:"share"`
	Sub      string `json:"sub,omitempty"`  // pasta dentro do compartilhamento
	User     string `json:"user,omitempty"` // vazio: sem senha
	Domain   string `json:"domain,omitempty"`
	Owner    string `json:"owner"` // conta do Linux que vê os arquivos
	All      bool   `json:"all"`   // todas as contas do servidor veem
	ReadOnly bool   `json:"readOnly"`
}

type netUnit struct {
	op   sync.Mutex // uma operação por vez em cada unidade
	conf netConf
	netState
}

type netState struct {
	State string `json:"state"` // "", on ou off
	Error string `json:"error,omitempty"`
	Total uint64 `json:"total"`
	Free  uint64 `json:"free"`
	ip    string
	down  time.Time // desde quando não responde
	halt  bool      // senha recusada: insistir poderia bloquear a conta no outro computador
}

const netKey = "rede:" // no backup, o destino é "rede:ID" em vez do UUID de um disco

func newNetwork(dataDir string, st *storage, js *jobs) *network {
	n := &network{store: filepath.Join(dataDir, "rede.json"), secrets: filepath.Join(dataDir, "rede"), storage: st, jobs: js}
	var l []netConf
	if err := decodeJSONFile(n.store, &l); err != nil {
		log.Printf("rede: não consegui ler %s: %v", n.store, err)
	}
	for _, c := range l {
		n.units = append(n.units, &netUnit{conf: c})
	}
	return n
}

func (c netConf) dir() string { return "/mnt/" + c.Name }
func (c netConf) source() string {
	return strings.TrimSuffix("//"+c.Host+"/"+c.Share+"/"+c.Sub, "/")
}
func (c netConf) address() string { return strings.ReplaceAll(c.source(), "/", `\`) }

func (n *network) secret(id string) string { return filepath.Join(n.secrets, id) }

func (n *network) list() []*netUnit {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.units)
}

func (n *network) find(id string) (*netUnit, error) {
	for _, u := range n.list() {
		if n.conf(u).ID == id {
			return u, nil
		}
	}
	return nil, &httpError{404, "esta unidade de rede não existe mais"}
}

func (n *network) conf(u *netUnit) netConf {
	n.mu.Lock()
	defer n.mu.Unlock()
	return u.conf
}

func (n *network) state(u *netUnit) netState {
	n.mu.Lock()
	defer n.mu.Unlock()
	return u.netState
}

func (n *network) set(u *netUnit, fn func(*netState)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	fn(&u.netState)
}

// save grava a lista; chamada com mu travado.
func (n *network) save() error {
	l := []netConf{}
	for _, u := range n.units {
		l = append(l, u.conf)
	}
	b, err := json.MarshalIndent(l, "", " ")
	if err != nil {
		return err
	}
	return writeAtomic(n.store, b, 0o600)
}

// ---- o que a pessoa digita ----

var (
	reNetHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)
	// A vírgula separaria opções do mount; os outros símbolos o Windows não aceita.
	netBad = `,;"*:<>?|%`
)

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// parseAddress aceita \\PC\Pasta, //pc/pasta/dentro, smb://pc/pasta ou pc\pasta.
// O compartilhamento pode faltar: é o que se tem antes de listar as pastas.
func parseAddress(s string) (host, share, sub string, err error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), `\`, "/")
	if len(s) > 6 && strings.EqualFold(s[:6], "smb://") {
		s = s[6:]
	}
	var parts []string
	for _, p := range strings.Split(s, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 || !reNetHost.MatchString(parts[0]) {
		return "", "", "", bad(`endereço inválido: use o nome ou o número do computador, como \\192.168.0.10\Pasta`)
	}
	for _, p := range parts[1:] {
		if p == "." || p == ".." || strings.ContainsAny(p, netBad) || hasControl(p) || strings.TrimSpace(p) != p {
			return "", "", "", bad("o nome da pasta %q tem símbolos que não são aceitos", p)
		}
	}
	host = parts[0]
	if len(parts) > 1 {
		share, sub = parts[1], strings.Join(parts[2:], "/")
	}
	return
}

func parseLogin(user, password string) (domain, name string, err error) {
	name = strings.TrimSpace(user)
	if d, u, ok := strings.Cut(name, `\`); ok {
		domain, name = d, u
	}
	if strings.ContainsAny(domain+name, `/\`) || hasControl(domain+name) || len(name) > 200 || len(domain) > 200 || domain != "" && name == "" {
		return "", "", bad("usuário inválido")
	}
	if len(password) > 256 || hasControl(password) {
		return "", "", bad("senha inválida")
	}
	if name == "" && password != "" {
		return "", "", bad("informe também o usuário")
	}
	return
}

func credentials(domain, user, password string) []byte {
	s := "username=" + user + "\npassword=" + password + "\n"
	if domain != "" {
		s += "domain=" + domain + "\n"
	}
	return []byte(s)
}

// ---- falar com o outro computador ----

// lookup descobre o número do computador na rede.
func lookup(host string) (string, error) {
	if net.ParseIP(host) != nil {
		return host, nil
	}
	names := []string{host}
	if !strings.Contains(host, ".") {
		names = append(names, host+".local")
	}
	for _, h := range names {
		out, _ := quick("", "getent", "ahostsv4", h)
		if f := strings.Fields(out); len(f) > 0 && net.ParseIP(f[0]) != nil {
			return f[0], nil
		}
	}
	// Nome do Windows, quando o roteador não o conhece.
	out, _ := quick("", "nmblookup", host)
	for l := range strings.Lines(out) {
		if f := strings.Fields(l); len(f) == 2 && strings.HasSuffix(f[1], "<00>") && net.ParseIP(f[0]) != nil {
			return f[0], nil
		}
	}
	return "", &httpError{502, "não encontrei " + host + " na rede. Confira se ele está ligado ou use o número dele, como 192.168.0.10"}
}

var errOwnShare = bad("este endereço é do próprio servidor; os arquivos dele já aparecem no painel")

// reach confere se o computador está ligado e aceita compartilhamento.
func reach(host string) (ip string, err error) {
	if ip, err = lookup(host); err != nil {
		return "", err
	}
	if addr := net.ParseIP(ip); addr.IsLoopback() || addr.IsUnspecified() {
		return "", errOwnShare
	} else if l, err := net.InterfaceAddrs(); err == nil {
		for _, a := range l {
			if own, ok := a.(*net.IPNet); ok && own.IP.Equal(addr) {
				return "", errOwnShare
			}
		}
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, "445"), 4*time.Second)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return "", &httpError{502, host + " está ligado, mas não compartilha pastas na rede"}
		}
		return "", &httpError{502, host + " não respondeu. Confira se ele está ligado e se o firewall dele libera o compartilhamento de arquivos"}
	}
	c.Close()
	return ip, nil
}

// netDown reconhece as falhas de um computador que saiu da rede.
func netDown(err error) bool {
	return slices.ContainsFunc([]error{syscall.EHOSTDOWN, syscall.EHOSTUNREACH, syscall.ENETDOWN, syscall.ENETUNREACH, syscall.ETIMEDOUT,
		syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ESTALE}, func(e error) bool { return errors.Is(err, e) })
}

func netRun(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	c.WaitDelay = time.Second
	out, err := c.CombinedOutput()
	if ctx.Err() != nil {
		err = syscall.ETIMEDOUT
	}
	return string(out), err
}

// loginError é uma recusa de usuário ou senha: insistir não adianta.
type loginError struct{ *httpError }

func (e *loginError) Unwrap() error { return e.httpError }

func refused(user string) error {
	if user == "" {
		return &loginError{&httpError{403, "o outro computador não aceita entrar sem senha; informe um usuário e uma senha dele"}}
	}
	return &loginError{&httpError{403, "o outro computador recusou o usuário ou a senha, ou esta conta não pode abrir a pasta. No Windows, use a senha da conta, e não o PIN"}}
}

var reMountError = regexp.MustCompile(`mount error\(([0-9]+)\)`)

// mountError traduz a resposta do mount.cifs.
func mountError(c netConf, out string, err error) error {
	code := 0
	if m := reMountError.FindStringSubmatch(out); m != nil {
		_, _ = fmt.Sscan(m[1], &code)
	}
	switch e := syscall.Errno(code); {
	case e == syscall.EACCES, e == syscall.EPERM:
		return refused(c.User)
	case e == syscall.EKEYEXPIRED, e == syscall.EKEYREVOKED, e == syscall.ENOKEY:
		return &loginError{&httpError{403, "a senha desta conta venceu ou a conta está bloqueada no outro computador"}}
	case e == syscall.ENOENT, e == syscall.ENXIO, e == syscall.ENOTDIR:
		return &httpError{404, "não encontrei a pasta " + c.address() + " em " + c.Host}
	case e == syscall.EOPNOTSUPP:
		return &httpError{502, c.Host + " só oferece o SMB 1, um compartilhamento antigo e inseguro que o painel não usa. Ligue o SMB 2 ou 3 nas configurações dele"}
	case e == syscall.ELIBACC:
		// Sem ele daria para montar, mas os nomes com acento ficariam errados.
		return &httpError{500, "o Linux deste servidor não tem o módulo nls_utf8, que cuida dos acentos nos nomes. Em Ubuntu de máquina virtual, instale o pacote linux-modules-extra-$(uname -r)"}
	case e == syscall.ENODEV:
		return &httpError{500, "o Linux deste servidor não tem suporte a unidades de rede (cifs)"}
	case e != 0 && netDown(e), errors.Is(err, syscall.ETIMEDOUT):
		return &httpError{502, c.Host + " parou de responder"}
	}
	return fmt.Errorf("não consegui abrir %s: %s", c.address(), strings.TrimSpace(cmp.Or(out, err.Error())))
}

func parseShares(out string) []string {
	l := []string{}
	for s := range strings.Lines(out) {
		if f := strings.Split(strings.TrimSpace(s), "|"); len(f) >= 2 && f[0] == "Disk" && !strings.HasSuffix(f[1], "$") {
			l = append(l, f[1])
		}
	}
	return l
}

// browse lista as pastas que um computador compartilha.
func (n *network) browse(r *http.Request) (any, error) {
	var in struct{ ID, Address, User, Password string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	host, _, _, err := parseAddress(in.Address)
	if err != nil {
		return nil, err
	}
	cred, user, err := n.login(in.ID, host, in.User, in.Password)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("smbclient"); err != nil {
		return nil, bad("falta o programa smbclient neste servidor; digite o endereço completo da pasta")
	}
	ip, err := reach(host)
	if err != nil {
		return nil, err
	}
	args := []string{"-g", "-t", "15", "-I", ip, "-L", "//" + host}
	if user == "" {
		args = append(args, "-N", "-U", "%")
	} else {
		file := n.secret("tmp-" + rand.Text())
		if err := n.writeSecret(file, cred); err != nil {
			return nil, err
		}
		defer os.Remove(file)
		args = append(args, "-A", file)
	}
	out, err := netRun("smbclient", args...)
	if err != nil {
		if strings.Contains(out, "NT_STATUS_LOGON_FAILURE") || strings.Contains(out, "NT_STATUS_ACCESS_DENIED") || strings.Contains(out, "NT_STATUS_ACCOUNT_") || strings.Contains(out, "NT_STATUS_PASSWORD_") {
			return nil, refused(user)
		}
		return nil, &httpError{502, "não consegui listar as pastas de " + host + "; digite o endereço completo da pasta"}
	}
	return map[string]any{"host": host, "shares": parseShares(out)}, nil
}

// login monta o arquivo de usuário e senha. Sem senha nova, vale a guardada, mas só
// para o mesmo computador e usuário: ela nunca é enviada a outro lugar.
func (n *network) login(id, host, user, password string) (cred []byte, name string, err error) {
	domain, name, err := parseLogin(user, password)
	if err != nil {
		return nil, "", err
	}
	if id != "" && name != "" && password == "" {
		u, err := n.find(id)
		if err != nil {
			return nil, "", err
		}
		if c := n.conf(u); !strings.EqualFold(c.Host, host) || c.User != name || c.Domain != domain {
			return nil, "", bad("digite a senha: o computador ou o usuário mudou")
		}
		cred, err := os.ReadFile(n.secret(id))
		return cred, name, err
	}
	return credentials(domain, name, password), name, nil
}

func (n *network) writeSecret(file string, b []byte) error {
	if err := os.MkdirAll(n.secrets, 0o700); err != nil {
		return err
	}
	return writeAtomic(file, b, 0o600)
}

// ---- montar ----

func isCifs(fstype uint32) bool { return fstype == 0xff534d42 || fstype == 0xfe534d42 }

// cifsAt diz se há uma unidade de rede montada na pasta.
func cifsAt(mounts, dir string) bool {
	for l := range strings.Lines(mounts) {
		if f := strings.Fields(l); len(f) > 2 && f[1] == dir && (f[2] == "cifs" || f[2] == "smb3") {
			return true
		}
	}
	return false
}

func (c netConf) mounted() bool {
	b, _ := os.ReadFile("/proc/self/mounts")
	return cifsAt(string(b), c.dir())
}

func (c netConf) options(ip, secret string, uid, gid uint32) string {
	// soft e echo_interval: se o computador sumir, os programas recebem um erro em
	// segundos, em vez de travarem até ele voltar.
	o := fmt.Sprintf("credentials=%s,ip=%s,uid=%d,gid=%d,forceuid,forcegid,iocharset=utf8,nosuid,nodev,soft,echo_interval=10", secret, ip, uid, gid)
	if c.User == "" {
		o += ",guest"
	}
	if c.All {
		o += ",file_mode=0666,dir_mode=0777"
	} else {
		o += ",file_mode=0600,dir_mode=0700"
	}
	if c.ReadOnly {
		o += ",ro"
	}
	return o
}

// connect monta a unidade. Chamada com op travado.
func (n *network) connect(u *netUnit) (err error) {
	defer func() {
		n.set(u, func(s *netState) {
			if err == nil {
				s.State, s.Error, s.halt, s.down = "on", "", false, time.Time{}
				return
			}
			var le *loginError
			s.State, s.Error, s.halt = "off", err.Error(), errors.As(err, &le)
		})
	}()
	c := n.conf(u)
	if _, err := exec.LookPath("mount.cifs"); err != nil {
		return bad("falta o programa que abre unidades de rede (pacote cifs-utils)")
	}
	ip, err := reach(c.Host)
	if err != nil {
		return err
	}
	var uid, gid uint32
	if a, err := lookupLinuxUser(c.Owner); err == nil {
		uid, gid = a.UID, a.GID
	}
	if err := os.MkdirAll(c.dir(), 0o755); err != nil {
		return err
	}
	out, err := netRun("mount", "-t", "cifs", "-o", c.options(ip, n.secret(c.ID), uid, gid), c.source(), c.dir())
	if err != nil {
		_ = os.Remove(c.dir())
		return mountError(c, out, err)
	}
	// A senha pode valer para o computador e não para a pasta.
	d, err := os.Open(c.dir())
	if err == nil {
		_, err = d.Readdirnames(1)
		d.Close()
	}
	if errors.Is(err, fs.ErrPermission) {
		_, _ = command("umount", c.dir())
		_ = os.Remove(c.dir())
		return refused(c.User)
	}
	n.set(u, func(s *netState) { s.ip = ip })
	n.measure(u)
	log.Printf("rede: %s montada em %s", c.source(), c.dir())
	return nil
}

func (n *network) measure(u *netUnit) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(n.conf(u).dir(), &st); err != nil {
		return err
	}
	total, _, free := usage(n.conf(u).dir())
	n.set(u, func(s *netState) { s.Total, s.Free = total, free })
	return nil
}

// detach solta a unidade. Com force, mesmo que o computador não responda.
func (n *network) detach(c netConf, force bool) error {
	s := n.storage
	s.mu.Lock()
	defer s.mu.Unlock()
	if !c.mounted() {
		return nil
	}
	if s.backingUp != nil && s.backingUp(c.dir()) {
		return &httpError{409, "há um backup em andamento nesta unidade; espere terminar ou cancele em Backup"}
	}
	if !force {
		if l := s.usedBy(c.dir()); len(l) > 0 {
			return &httpError{409, "pare antes os containers que usam esta unidade: " + strings.Join(l, ", ")}
		}
	}
	if s.release != nil {
		s.release(c.dir())
	}
	args := []string{c.dir()}
	if force {
		args = []string{"-l", c.dir()}
	}
	if out, err := netRun("umount", args...); err != nil {
		if strings.Contains(out, "busy") {
			return &httpError{409, "a unidade está em uso por algum programa; feche os arquivos em " + c.dir() + " e tente de novo"}
		}
		return fmt.Errorf("não consegui desconectar %s: %s", c.dir(), strings.TrimSpace(cmp.Or(out, err.Error())))
	}
	_ = os.Remove(c.dir()) // só remove se estiver vazia
	return nil
}

// ---- acompanhar ----

func (n *network) follow() {
	for ; ; time.Sleep(15 * time.Second) {
		for _, u := range n.list() {
			if u.op.TryLock() { // a verificação anterior pode estar esperando a rede
				go func() {
					defer u.op.Unlock()
					n.check(u)
				}()
			}
		}
	}
}

// check confere uma unidade e a conecta de novo se o computador voltou. Chamada com
// op travado.
func (n *network) check(u *netUnit) {
	c, st := n.conf(u), n.state(u)
	if !n.has(u) {
		return
	}
	if !c.mounted() {
		if !st.halt && n.connect(u) == nil {
			// Os containers ligados antes da unidade ficariam com a pasta vazia.
			n.storage.restartUsers(c.dir())
		}
		return
	}
	// Pergunta antes pela rede: tocar na pasta de um computador desligado demora.
	ip, err := reach(c.Host)
	alive := err == nil
	if err == nil {
		n.set(u, func(s *netState) { s.ip = ip })
		if err = n.measure(u); err != nil {
			err = fmt.Errorf("a unidade não está respondendo: %w", err)
		}
	}
	if err == nil {
		n.set(u, func(s *netState) { s.State, s.Error, s.down = "on", "", time.Time{} })
		return
	}
	if st.down.IsZero() {
		st.down = time.Now()
	}
	n.set(u, func(s *netState) { s.State, s.Error, s.down = "off", err.Error(), st.down })
	// Uma falha curta se resolve sozinha. Depois de um minuto, soltar a pasta evita que
	// tudo o que passa por ela fique esperando; ela volta quando o computador voltar.
	if time.Since(st.down) > time.Minute && (alive || len(n.storage.usedBy(c.dir())) == 0) {
		if err := n.detach(c, true); err != nil {
			log.Printf("rede: %v", err)
		}
	}
}

func (n *network) has(u *netUnit) bool { return slices.Contains(n.list(), u) }

// ---- usado pelo resto do painel ----

// ready conecta a unidade, se preciso, e devolve a pasta dela.
func (n *network) ready(id string) (netConf, error) {
	u, err := n.find(id)
	if err != nil {
		return netConf{}, err
	}
	u.op.Lock()
	defer u.op.Unlock()
	c, st := n.conf(u), n.state(u)
	if !n.has(u) {
		return c, &httpError{404, "esta unidade de rede não existe mais"}
	}
	if c.mounted() {
		if _, err = reach(c.Host); err == nil {
			err = n.measure(u)
		}
	} else if st.halt {
		err = errors.New(st.Error)
	} else {
		err = n.connect(u)
	}
	if err != nil {
		return c, &httpError{409, "a unidade de rede " + c.Name + " não está conectada: " + err.Error()}
	}
	return c, nil
}

// dirs são as pastas reservadas para as unidades, conectadas ou não.
func (n *network) dirs() (out []fstabLine) {
	for _, u := range n.list() {
		out = append(out, fstabLine{UUID: netKey + n.conf(u).ID, Dir: n.conf(u).dir()})
	}
	return
}

// down lista as pastas que travariam quem as abrisse agora. A verificação de rotina
// demora a notar um computador que acabou de sair, então pergunta de novo a cada um.
func (n *network) down() (out []string) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, u := range n.list() {
		c, st := n.conf(u), n.state(u)
		if st.State == "" || st.State == "on" && st.ip == "" {
			continue
		}
		wg.Go(func() {
			if st.State == "on" {
				if d, err := net.DialTimeout("tcp", net.JoinHostPort(st.ip, "445"), 1500*time.Millisecond); err == nil {
					d.Close()
					return
				}
			}
			mu.Lock()
			defer mu.Unlock()
			out = append(out, c.dir())
		})
	}
	wg.Wait()
	return
}

// away diz se p fica em uma unidade que não está conectada agora.
func (n *network) away(p string) error {
	for _, u := range n.list() {
		if under(p, n.conf(u).dir()) && (n.state(u).State == "off" || !n.conf(u).mounted()) {
			return errors.New("a unidade de rede " + n.conf(u).Name + " não está conectada")
		}
	}
	return nil
}

// asDisks mostra as unidades como volumes de um disco por computador: uma cópia na
// mesma máquina de onde vieram os arquivos não protege contra a perda dela.
func (n *network) asDisks() (out []*blk) {
	by := map[string]*blk{}
	for _, u := range n.list() {
		c := n.conf(u)
		key := cmp.Or(n.state(u).ip, strings.ToLower(c.Host))
		d := by[key]
		if d == nil {
			d = &blk{Name: c.Host, Type: "rede"}
			by[key] = d
			out = append(out, d)
		}
		id, dir := netKey+c.ID, c.dir()
		v := &blk{Name: c.Name, Type: "rede", UUID: &id}
		if c.mounted() {
			v.Mountpoint = &dir
		}
		d.Children = append(d.Children, v)
	}
	return
}

func (n *network) candidates() (out []bkDisk) {
	for _, u := range n.list() {
		c, st := n.conf(u), n.state(u)
		if c.ReadOnly || st.State != "on" {
			continue
		}
		out = append(out, bkDisk{UUID: netKey + c.ID, Title: c.Name, Fstype: "rede", Mount: c.dir(), Size: st.Total, Free: st.Free, Network: true,
			Warning: "As cópias não são criptografadas: quem puder abrir " + c.address() + " na rede consegue vê-las. O outro computador precisa estar ligado no horário do backup."})
	}
	return
}

// ---- telas ----

type netView struct {
	netConf
	netState
	Dir      string `json:"dir"`
	Address  string `json:"address"`
	Password bool   `json:"password"`
}

func (n *network) view(*http.Request) (any, error) {
	_, err := exec.LookPath("mount.cifs")
	out := []netView{}
	for _, u := range n.list() {
		c := n.conf(u)
		out = append(out, netView{c, n.state(u), c.dir(), c.address(), c.User != ""})
	}
	return map[string]any{"installed": err == nil, "units": out}, nil
}

func (n *network) install(*http.Request) (any, error) {
	if !n.setup.TryLock() {
		return nil, &httpError{409, "a instalação já está em andamento"}
	}
	return n.jobs.start("Instalar unidades de rede", func(j *job) error {
		defer n.setup.Unlock()
		apt := func(args ...string) error {
			return j.run("env", append([]string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_SUSPEND=1", "apt-get", "-o", "DPkg::Lock::Timeout=120"}, args...)...)
		}
		if err := apt("update"); err != nil {
			j.logf("Não consegui atualizar a lista de pacotes. Tentando com a lista atual.")
		}
		return apt("install", "-y", "--no-install-recommends", "cifs-utils", "smbclient")
	}), nil
}

type netReq struct {
	ID, Address, Name, User, Password string
	All, ReadOnly                     bool
}

// put cria ou muda uma unidade. Só fica guardada se a conexão funcionar.
func (n *network) put(owner string, in netReq) (any, error) {
	host, share, sub, err := parseAddress(in.Address)
	if err != nil {
		return nil, err
	}
	if share == "" {
		return nil, bad(`falta a pasta no endereço, como em \\%s\Pasta`, host)
	}
	cred, user, err := n.login(in.ID, host, in.User, in.Password)
	if err != nil {
		return nil, err
	}
	domain, _, _ := parseLogin(in.User, "")
	c := netConf{ID: in.ID, Name: in.Name, Host: host, Share: share, Sub: sub, User: user, Domain: domain, Owner: owner, All: in.All, ReadOnly: in.ReadOnly}
	if in.ID != "" {
		return n.change(c, cred)
	}
	if !reFolder.MatchString(c.Name) {
		return nil, bad("nome inválido: use letras sem acento, números, - e _")
	}
	c.ID = strings.ToLower(rand.Text()[:12])
	u := &netUnit{conf: c}
	u.op.Lock()
	defer u.op.Unlock()
	n.mu.Lock()
	for _, o := range n.units {
		if strings.EqualFold(o.conf.Name, c.Name) {
			n.mu.Unlock()
			return nil, bad("já existe uma unidade de rede chamada %s", o.conf.Name)
		}
	}
	// Entra na lista antes de conectar para reservar o nome.
	n.units = append(n.units, u)
	n.mu.Unlock()
	err = n.storage.emptyDir(c.dir(), netKey+c.ID)
	if err == nil {
		err = n.writeSecret(n.secret(c.ID), cred)
	}
	if err == nil {
		err = n.connect(u)
	}
	if err == nil {
		n.mu.Lock()
		err = n.save()
		n.mu.Unlock()
		if err != nil {
			_ = n.detach(c, false)
		}
	}
	if err != nil {
		n.forget(u)
		return nil, err
	}
	return map[string]string{"path": c.dir()}, nil
}

func (n *network) forget(u *netUnit) {
	n.mu.Lock()
	n.units = slices.DeleteFunc(n.units, func(x *netUnit) bool { return x == u })
	n.mu.Unlock()
	_ = os.Remove(n.secret(n.conf(u).ID))
}

// change troca os dados de uma unidade. Se os novos não funcionarem, os antigos voltam.
func (n *network) change(c netConf, cred []byte) (any, error) {
	u, err := n.find(c.ID)
	if err != nil {
		return nil, err
	}
	u.op.Lock()
	defer u.op.Unlock()
	if !n.has(u) {
		return nil, &httpError{404, "esta unidade de rede não existe mais"}
	}
	// O nome é a pasta: mudá-lo quebraria backups e aplicativos que a usam.
	old, was := n.conf(u), n.conf(u).mounted()
	c.Name, c.Owner = old.Name, old.Owner
	oldCred, err := os.ReadFile(n.secret(c.ID))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := n.detach(old, n.state(u).State == "off" && len(n.storage.usedBy(old.dir())) == 0); err != nil {
		return nil, err
	}
	swap := func(x netConf, b []byte) error {
		if err := n.writeSecret(n.secret(x.ID), b); err != nil {
			return err
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		u.conf = x
		return nil
	}
	if err = swap(c, cred); err == nil {
		if err = n.connect(u); err == nil {
			n.mu.Lock()
			err = n.save()
			n.mu.Unlock()
			if err == nil {
				return map[string]string{"path": c.dir()}, nil
			}
			_ = n.detach(c, false)
		}
	}
	if serr := swap(old, oldCred); serr != nil {
		log.Printf("rede: não consegui voltar os dados de %s: %v", old.Name, serr)
	} else if was {
		_ = n.connect(u)
	}
	return nil, err
}

func (n *network) retry(r *http.Request) (any, error) {
	u, err := n.find(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	u.op.Lock()
	defer u.op.Unlock()
	if !n.has(u) {
		return nil, &httpError{404, "esta unidade de rede não existe mais"}
	}
	if n.conf(u).mounted() {
		n.check(u)
		if st := n.state(u); st.State != "on" {
			return nil, &httpError{502, st.Error}
		}
		return nil, nil
	}
	if err := n.connect(u); err != nil {
		return nil, err
	}
	go n.storage.restartUsers(n.conf(u).dir())
	return nil, nil
}

func (n *network) remove(r *http.Request) (any, error) {
	u, err := n.find(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	u.op.Lock()
	defer u.op.Unlock()
	off := n.state(u).State == "off" && len(n.storage.usedBy(n.conf(u).dir())) == 0
	if err := n.detach(n.conf(u), off); err != nil {
		return nil, err
	}
	n.forget(u)
	n.mu.Lock()
	defer n.mu.Unlock()
	return nil, n.save()
}
