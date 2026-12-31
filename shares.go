package main

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// shares compartilha pastas na rede local com o Samba. A lista fica com o painel
// e vira um arquivo próprio, incluído no fim do smb.conf: o que a pessoa já tinha
// configurado à mão continua igual.
//
// O Samba age com a conta de quem se conecta, então as permissões do Linux
// continuam valendo pela rede.
type shares struct {
	mu    sync.Mutex
	store string // lista do painel, em JSON
	dir   string // /etc/samba
	files *files
	jobs  *jobs
}

type share struct {
	Name  string   `json:"name"`
	Path  string   `json:"path"`
	Users []string `json:"users"`
	Write bool     `json:"write"`
	// Public abre a pasta a qualquer pessoa da rede, sem senha. Todas agem como o
	// dono da pasta (Owner), para o que uma grava as outras também poderem usar.
	Public bool   `json:"public,omitempty"`
	Owner  string `json:"owner,omitempty"`
}

type shareView struct {
	share
	Missing bool `json:"missing"` // a pasta sumiu ou o disco não está montado
}

func newShares(dataDir string, f *files, js *jobs) *shares {
	return &shares{store: filepath.Join(dataDir, "shares.json"), dir: env("PAINEL_SAMBA", "/etc/samba"), files: f, jobs: js}
}

func (s *shares) mainConf() string { return filepath.Join(s.dir, "smb.conf") }
func (s *shares) ourConf() string  { return filepath.Join(s.dir, "painel-linux.conf") }

func sambaInstalled() bool {
	for _, p := range []string{"smbd", "smbpasswd", "pdbedit", "testparm"} {
		if _, err := exec.LookPath(p); err != nil {
			return false
		}
	}
	return true
}

func (s *shares) load() ([]share, error) {
	b, err := os.ReadFile(s.store)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []share
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("a lista de compartilhamentos em %s está danificada: %w", s.store, err)
	}
	return out, nil
}

// ---- regras ----

var reShare = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,39}$`)

func checkShareName(n string) error {
	if !reShare.MatchString(n) || strings.HasSuffix(n, " ") || strings.HasSuffix(n, ".") {
		return bad("nome na rede inválido: use até 40 letras, números, espaços, pontos, - e _")
	}
	if slices.Contains([]string{"global", "homes", "printers", "print", "ipc", "admin"}, strings.ToLower(n)) {
		return bad("o nome %s é reservado, escolha outro", n)
	}
	return nil
}

// suggestName aproveita o nome da pasta, sem o que o nome na rede não aceita.
func suggestName(p string) string {
	n := []rune(strings.Trim(regexp.MustCompile(`[^\p{L}\p{N} ._-]+`).ReplaceAllString(filepath.Base(p), " "), " ._-"))
	n = n[:min(len(n), 40)]
	if out := strings.TrimRight(string(n), " ."); checkShareName(out) == nil {
		return out
	}
	return "Pasta"
}

// sharePath devolve o caminho real da pasta, se ela puder ser compartilhada.
func sharePath(p string) (string, error) {
	p, err := cleanPath(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fileError(err)
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", fileError(err)
	}
	if !st.IsDir() {
		return "", bad("só pastas podem ser compartilhadas")
	}
	return real, allowedShare(real)
}

func allowedShare(real string) error {
	if slices.Contains(systemDirs, real) {
		return &httpError{403, "não é possível compartilhar " + real + ": é uma pasta do sistema"}
	}
	for _, d := range []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/proc", "/root", "/run", "/sbin", "/sys", "/usr", "/var/lib"} {
		if under(real, d) && !strings.HasPrefix(real, "/run/media/") {
			return &httpError{403, "não é possível compartilhar " + real + ": é uma pasta do sistema"}
		}
	}
	// No smb.conf, % inicia uma variável e \ no fim continua a linha.
	if strings.ContainsAny(real, "%\\\"") || strings.ContainsFunc(real, func(r rune) bool { return r < ' ' || r == 0x7f }) || strings.TrimSpace(real) != real {
		return bad("o caminho desta pasta tem símbolos que o compartilhamento não aceita (%%, \\, aspas); renomeie a pasta")
	}
	return nil
}

func shareConf(list []share) string {
	var b strings.Builder
	b.WriteString("# Criado pelo Painel Linux. Não edite: use a tela Arquivos do painel.\n")
	if hasPublic(list) {
		// Quem não tem conta aqui entra como convidado. Convidado só abre o que tem
		// "guest ok"; com senha errada numa conta que existe, continua recusado.
		b.WriteString("\n[global]\n\tmap to guest = Bad User\n")
	}
	for _, x := range list {
		ro := "yes"
		if x.Write {
			ro = "no"
		}
		who := "\tguest ok = no\n\tvalid users = " + strings.Join(x.Users, " ") + "\n"
		if x.Public {
			who = "\tguest ok = yes\n"
			if x.Owner != "" {
				who += "\tforce user = " + x.Owner + "\n"
			}
		}
		// inherit permissions: o que é criado pela rede segue a pasta onde está.
		fmt.Fprintf(&b, "\n[%s]\n\tpath = %s\n%s\tinvalid users = root\n\tread only = %s\n\tbrowseable = yes\n\tmap archive = no\n\tinherit permissions = yes\n",
			x.Name, x.Path, who, ro)
	}
	return b.String()
}

// baseConf é o smb.conf de quem instala o Samba pelo painel. O que vem na
// distribuição também compartilha as pastas pessoais e impressoras, o que
// ninguém pediu.
func baseConf(include string) string {
	return `# Criado pelo Painel Linux. O arquivo original está em smb.conf.painel-backup.
[global]
	workgroup = WORKGROUP
	server string = %h
	server role = standalone server
	obey pam restrictions = yes
	map to guest = never
	log file = /var/log/samba/log.%m
	max log size = 1000
	load printers = no
	printcap name = /dev/null
	disable spoolss = yes
` + includeLine(include)
}

func includeLine(file string) string {
	return "\n# Compartilhamentos feitos pelo Painel Linux\ninclude = " + file + "\n"
}

func hasInclude(conf, file string) bool {
	for l := range strings.Lines(conf) {
		k, v, ok := strings.Cut(l, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "include") && strings.TrimSpace(v) == file {
			return true
		}
	}
	return false
}

// ---- contas ----

type shareAccount struct {
	Name     string `json:"name"`
	Password bool   `json:"password"` // já tem senha de rede
	Access   string `json:"access"`   // write, read ou none, pelas permissões do Linux
}

func parseAccounts(passwd string) (out []string) {
	for l := range strings.Lines(passwd) {
		f := strings.Split(strings.TrimSpace(l), ":")
		if len(f) != 7 || !reUser.MatchString(f[0]) {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		sh := filepath.Base(f[6])
		if err == nil && uid >= 1000 && uid < 60000 && sh != "nologin" && sh != "false" {
			out = append(out, f[0])
		}
	}
	return
}

// sambaUsers lista quem já tem senha de rede.
func sambaUsers() (map[string]bool, error) {
	out, err := quick("", "pdbedit", "-L")
	if err != nil {
		return nil, fmt.Errorf("não consegui consultar as senhas de rede: %w", err)
	}
	m := map[string]bool{}
	for l := range strings.Lines(out) {
		if n, _, ok := strings.Cut(l, ":"); ok {
			m[n] = true
		}
	}
	return m, nil
}

func (s *shares) accounts(r *http.Request, dir string) ([]shareAccount, error) {
	pw, err := quick("", "getent", "passwd")
	if err != nil {
		return nil, fmt.Errorf("não consegui consultar os usuários do sistema: %w", err)
	}
	have := map[string]bool{}
	if sambaInstalled() {
		if have, err = sambaUsers(); err != nil {
			return nil, err
		}
	}
	out := []shareAccount{}
	for _, n := range parseAccounts(pw) {
		a := shareAccount{Name: n, Password: have[n], Access: "none"}
		if u, err := lookupLinuxUser(n); err == nil {
			if b, _, err := s.files.call(r.Context(), u, fileReq{Op: "access", Path: dir}, nil, nil); err == nil {
				_ = json.Unmarshal(b, &a.Access)
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// ---- pastas públicas ----

func hasPublic(l []share) bool { return slices.ContainsFunc(l, func(x share) bool { return x.Public }) }

// publicUser existe porque o Windows 11 atual recusa acesso sem senha. Nesses
// computadores a pessoa entra com esta conta, que não abre sessão no servidor e
// só alcança as pastas públicas.
const publicUser = "publico"

func (s *shares) publicFile() string { return filepath.Join(filepath.Dir(s.store), "senha-publica") }

func (s *shares) publicPassword() string {
	b, _ := os.ReadFile(s.publicFile())
	return strings.TrimSpace(string(b))
}

func (s *shares) openPublic() error {
	if s.publicPassword() != "" {
		return nil
	}
	if line, err := quick("", "getent", "passwd", publicUser); err == nil {
		u, err := parsePasswd(line, publicUser)
		if err != nil {
			return err
		}
		if b := filepath.Base(u.Shell); b != "nologin" && b != "false" {
			return nil // é a conta de alguém: fica só o acesso sem senha
		}
	} else if _, err := command("useradd", "--system", "--no-create-home", "--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", publicUser); err != nil {
		return fmt.Errorf("não consegui criar a conta das pastas públicas: %w", err)
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1e6))
	if err != nil {
		return err
	}
	pw := fmt.Sprintf("%06d", n)
	if _, err := quick(pw+"\n"+pw+"\n", "smbpasswd", "-s", "-a", publicUser); err != nil {
		return fmt.Errorf("não consegui preparar a conta das pastas públicas: %w", err)
	}
	return writeAtomic(s.publicFile(), []byte(pw), 0o600)
}

// closePublic retira a conta quando não sobra nenhuma pasta pública.
func (s *shares) closePublic(l []share) {
	if !hasPublic(l) && s.publicPassword() != "" {
		_, _ = quick("", "smbpasswd", "-x", publicUser)
		_ = os.Remove(s.publicFile())
	}
}

// publicOwner escolhe com que conta agir numa pasta pública e confere se ela
// consegue. Pastas do sistema ficam com o convidado comum, sem direitos extras.
func (s *shares) publicOwner(r *http.Request, dir string, write bool) (string, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return "", fileError(err)
	}
	owner, as := "", "nobody"
	if uid := st.Sys().(*syscall.Stat_t).Uid; uid >= 1000 && uid < 60000 {
		if u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10)); err == nil && reUser.MatchString(u.Username) {
			owner, as = u.Username, u.Username
		}
	}
	u, err := lookupLinuxUser(as)
	if err != nil {
		return "", err
	}
	b, _, err := s.files.call(r.Context(), u, fileReq{Op: "access", Path: dir}, nil, nil)
	if err != nil {
		return "", err
	}
	var can string
	if err := json.Unmarshal(b, &can); err != nil {
		return "", err
	}
	if can == "none" || write && can != "write" {
		what := "ver"
		if can != "none" {
			what = "alterar"
		}
		return "", bad("as permissões desta pasta não deixam qualquer pessoa %s os arquivos; em Propriedades, libere Ler, Escrever e Entrar para Outros", what)
	}
	return owner, nil
}

// ---- rotas ----

// list e options não esperam a trava: a instalação do Samba a segura por minutos,
// e as gravações trocam o arquivo inteiro de uma vez.
func (s *shares) list(*http.Request) (any, error) {
	l, err := s.load()
	if err != nil {
		return nil, err
	}
	out := []shareView{}
	for _, x := range l {
		st, err := os.Stat(x.Path)
		out = append(out, shareView{x, err != nil || !st.IsDir()})
	}
	return map[string]any{"installed": sambaInstalled(), "shares": out}, nil
}

func (s *shares) options(r *http.Request) (any, error) {
	p, err := sharePath(r.URL.Query().Get("path"))
	if err != nil {
		return nil, err
	}
	l, err := s.load()
	if err != nil {
		return nil, err
	}
	var cur *share
	for i := range l {
		if l[i].Path == p {
			cur = &l[i]
		}
	}
	acc, err := s.accounts(r, p)
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	return map[string]any{"installed": sambaInstalled(), "path": p, "share": cur, "name": suggestName(p), "accounts": acc, "host": host, "publicUser": publicUser, "publicPassword": s.publicPassword()}, nil
}

func (s *shares) install(*http.Request) (any, error) {
	if sambaInstalled() {
		return nil, bad("o compartilhamento de rede já está instalado")
	}
	if !s.mu.TryLock() {
		return nil, &httpError{409, "outra mudança nos compartilhamentos está em andamento"}
	}
	return s.jobs.start("Instalar compartilhamento de rede", func(j *job) error {
		defer s.mu.Unlock()
		_, err := os.Stat(s.mainConf())
		fresh := errors.Is(err, fs.ErrNotExist)
		apt := func(args ...string) error {
			return j.run("env", append([]string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_SUSPEND=1", "apt-get", "-o", "DPkg::Lock::Timeout=120"}, args...)...)
		}
		if err := apt("update"); err != nil {
			j.logf("Não consegui atualizar a lista de pacotes. Tentando com a lista atual.")
		}
		if err := apt("install", "-y", "--no-install-recommends", "samba"); err != nil {
			return err
		}
		if fresh || s.pristine() {
			old, err := os.ReadFile(s.mainConf())
			if err == nil {
				err = writeAtomic(s.mainConf()+".painel-backup", old, 0o644)
			}
			if err == nil {
				err = writeAtomic(s.mainConf(), []byte(baseConf(s.ourConf())), 0o644)
			}
			if err != nil {
				return err
			}
		}
		l, err := s.load()
		if err != nil {
			return err
		}
		if err := s.apply(l); err != nil {
			return err
		}
		// Faz o servidor aparecer em Rede no Windows. Sem ele o endereço funciona igual.
		// O nome do pacote varia conforme a versão do sistema.
		if apt("install", "-y", "--no-install-recommends", "wsdd-server") != nil && apt("install", "-y", "--no-install-recommends", "wsdd") != nil {
			j.logf("Sem o wsdd, o servidor não aparece sozinho em Rede no Windows, mas o endereço funciona.")
		}
		return nil
	}), nil
}

// pristine diz se o smb.conf ainda é o da distribuição, que registra o md5 dos
// arquivos que entregou. Assim um arquivo mudado à mão nunca é trocado.
func (s *shares) pristine() bool {
	b, err := os.ReadFile(s.mainConf())
	reg, err2 := os.ReadFile("/var/lib/ucf/hashfile")
	if err != nil || err2 != nil {
		return false
	}
	want := fmt.Sprintf("%x %s", md5.Sum(b), s.mainConf())
	for l := range strings.Lines(string(reg)) {
		if strings.Join(strings.Fields(l), " ") == want {
			return true
		}
	}
	return false
}

// apply grava a configuração, confere com o próprio Samba e volta atrás se ele
// não aceitar. Quem chama já tem a trava.
func (s *shares) apply(l []share) error {
	main, err := os.ReadFile(s.mainConf())
	if err != nil {
		return fmt.Errorf("não consegui ler a configuração do Samba: %w", err)
	}
	old, err := os.ReadFile(s.ourConf())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := writeAtomic(s.ourConf(), []byte(shareConf(l)), 0o644); err != nil {
		return err
	}
	touched := !hasInclude(string(main), s.ourConf())
	undo := func(err error) error {
		_ = writeAtomic(s.ourConf(), old, 0o644)
		if touched {
			_ = writeAtomic(s.mainConf(), main, 0o644)
		}
		return err
	}
	if touched {
		if err := writeAtomic(s.mainConf()+".painel-backup", main, 0o644); err != nil {
			return undo(err)
		}
		if err := writeAtomic(s.mainConf(), append(slices.Clone(main), includeLine(s.ourConf())...), 0o644); err != nil {
			return undo(err)
		}
	}
	for _, x := range l {
		got, err := quick("", "testparm", "-s", "--section-name="+x.Name, "--parameter-name=path", s.mainConf())
		if err != nil || got != x.Path {
			return undo(fmt.Errorf("o Samba não aceitou o compartilhamento %s", x.Name))
		}
	}
	b, _ := json.MarshalIndent(l, "", "  ")
	if err := writeAtomic(s.store, b, 0o600); err != nil {
		return undo(err)
	}
	return s.reload(len(l) > 0)
}

func (s *shares) reload(start bool) error {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		_, _ = command("smbcontrol", "smbd", "reload-config")
		return nil
	}
	if start {
		if _, err := command("systemctl", "enable", "--now", "smbd.service"); err != nil {
			return fmt.Errorf("a configuração foi salva, mas o Samba não iniciou: %w", err)
		}
	}
	if _, err := command("systemctl", "is-active", "--quiet", "smbd.service"); err == nil {
		_, _ = command("smbcontrol", "smbd", "reload-config")
	}
	return nil
}

func sections(testparm string) (out []string) {
	for l := range strings.Lines(testparm) {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") {
			out = append(out, l[1:len(l)-1])
		}
	}
	return
}

func (s *shares) save(r *http.Request) (any, error) {
	var in struct {
		share
		Passwords map[string]string `json:"passwords"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	p, err := sharePath(in.Path)
	if err != nil {
		return nil, err
	}
	if err := checkShareName(in.Name); err != nil {
		return nil, err
	}
	if in.Public {
		in.Users, in.Passwords = []string{}, nil
	} else if len(in.Users) == 0 {
		return nil, bad("escolha pelo menos um usuário")
	}
	if !sambaInstalled() {
		return nil, bad("instale antes o compartilhamento de rede")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return nil, err
	}
	before := ""
	next := slices.DeleteFunc(slices.Clone(list), func(x share) bool {
		if x.Path == p {
			before = x.Name
		}
		return x.Path == p
	})
	taken, _ := quick("", "testparm", "-s", s.mainConf())
	for _, n := range sections(taken) {
		if strings.EqualFold(n, in.Name) && !strings.EqualFold(n, before) {
			return nil, &httpError{409, "já existe um compartilhamento chamado " + in.Name + "; escolha outro nome"}
		}
	}
	pw, err := quick("", "getent", "passwd")
	if err != nil {
		return nil, fmt.Errorf("não consegui consultar os usuários do sistema: %w", err)
	}
	valid := parseAccounts(pw)
	have, err := sambaUsers()
	if err != nil {
		return nil, err
	}
	for _, u := range in.Users {
		if !slices.Contains(valid, u) {
			return nil, bad("o usuário %s não pode usar compartilhamentos", u)
		}
		if x := in.Passwords[u]; x == "" && !have[u] {
			return nil, bad("crie uma senha de rede para %s", u)
		} else if x != "" && (strings.ContainsAny(x, "\r\n\x00") || len(x) < 5 || len(x) > 127) {
			return nil, bad("a senha de rede de %s precisa ter pelo menos 5 caracteres", u)
		}
	}
	for _, u := range in.Users {
		x := in.Passwords[u]
		if x == "" {
			continue
		}
		if _, err := quick(x+"\n"+x+"\n", "smbpasswd", "-s", "-a", u); err != nil {
			return nil, bad("o Samba recusou a senha de rede de %s; tente outra", u)
		}
		if _, err := quick("", "smbpasswd", "-e", u); err != nil {
			return nil, fmt.Errorf("não consegui ativar a senha de rede de %s: %w", u, err)
		}
	}
	x := share{Name: in.Name, Path: p, Users: in.Users, Write: in.Write, Public: in.Public}
	if x.Public {
		if x.Owner, err = s.publicOwner(r, p, x.Write); err != nil {
			return nil, err
		}
		if err := s.openPublic(); err != nil {
			return nil, err
		}
	}
	next = append(next, x)
	if err := s.apply(next); err != nil {
		s.closePublic(list)
		return nil, err
	}
	s.closePublic(next)
	if before != "" { // quem perdeu o acesso não continua com a conexão aberta
		_, _ = command("smbcontrol", "smbd", "close-share", before)
	}
	return map[string]any{"name": in.Name, "firewall": firewallBlocks(), "publicUser": publicUser, "publicPassword": s.publicPassword()}, nil
}

// firewallBlocks avisa quando o ufw está ligado sem liberar o compartilhamento.
func firewallBlocks() bool {
	out, err := quick("", "ufw", "status")
	return err == nil && strings.Contains(out, "Status: active") && !strings.Contains(out, "445") && !strings.Contains(out, "Samba")
}

func (s *shares) remove(r *http.Request) (any, error) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return nil, err
	}
	next := slices.DeleteFunc(slices.Clone(l), func(x share) bool { return x.Name == name })
	if len(next) == len(l) {
		return nil, &httpError{404, "compartilhamento não encontrado"}
	}
	if !sambaInstalled() { // o Samba foi removido por fora: só limpa a lista
		b, _ := json.MarshalIndent(next, "", "  ")
		return nil, writeAtomic(s.store, b, 0o600)
	}
	if err := s.apply(next); err != nil {
		return nil, err
	}
	s.closePublic(next)
	_, _ = command("smbcontrol", "smbd", "close-share", name)
	return nil, nil
}

// release encerra as conexões às pastas de um disco que vai ser desmontado.
func (s *shares) release(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, _ := s.load()
	for _, x := range l {
		if under(x.Path, dir) {
			_, _ = command("smbcontrol", "smbd", "close-share", x.Name)
		}
	}
}
