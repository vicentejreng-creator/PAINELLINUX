package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// accounts cria usuários e troca senhas no próprio Linux, com os programas do
// sistema (useradd e chpasswd). Só mexe em contas locais de pessoas: nem nas do
// sistema, nem no root.
type accounts struct {
	mu     sync.Mutex // uma mudança por vez
	auth   *auth
	docker *docker
}

const minPassword = 8

// Níveis de acesso de uma conta, os mesmos que o painel mostra em Ajustes.
const (
	levelCommon = "comum"
	levelDocker = "docker"
	levelAdmin  = "admin"
)

// Mais restrito que reUser: é o formato que todos os Debian e derivados aceitam.
var reNewUser = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type accountView struct {
	Name    string `json:"name"`
	Level   string `json:"level"`
	Me      bool   `json:"me"`
	Problem string `json:"problem,omitempty"` // por que a conta não consegue entrar
}

func checkNewPassword(name, pw string) error {
	switch {
	case !utf8.ValidString(pw) || strings.ContainsFunc(pw, unicode.IsControl):
		return bad("a senha tem símbolos que não podem ser usados")
	case utf8.RuneCountInString(pw) < minPassword:
		return bad("a senha precisa ter pelo menos %d caracteres", minPassword)
	case len(pw) > 200:
		return bad("a senha é grande demais")
	case strings.EqualFold(pw, name):
		return bad("a senha não pode ser igual ao nome do usuário")
	}
	return nil
}

// setPassword entrega a senha pela entrada do programa, para ela não aparecer na
// lista de processos. A senha nunca vai para o registro do painel.
func setPassword(name, pw string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, "chpasswd")
	c.Env = append(os.Environ(), "LC_ALL=C")
	c.Stdin = strings.NewReader(name + ":" + pw + "\n")
	c.WaitDelay = time.Second
	if out, err := c.CombinedOutput(); err != nil {
		log.Printf("chpasswd recusou a senha de %s: %s (%v)", name, strings.TrimSpace(string(out)), err)
		return fmt.Errorf("o Linux não aceitou a troca de senha de %s", name)
	}
	return nil
}

// localAccounts lê só o arquivo do servidor: contas de rede (LDAP) têm a senha
// guardada em outro lugar.
func localAccounts() ([]string, error) {
	b, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return nil, err
	}
	return parseAccounts(string(b)), nil
}

// noPassword diz quais contas estão sem senha ou bloqueadas.
func noPassword(shadow string) map[string]bool {
	m := map[string]bool{}
	for l := range strings.Lines(shadow) {
		if f := strings.Split(l, ":"); len(f) > 1 && (f[1] == "" || f[1][0] == '!' || f[1][0] == '*') {
			m[f[0]] = true
		}
	}
	return m
}

func (a *accounts) level(u *linuxUser) string {
	switch {
	case u.Admin:
		return levelAdmin
	case u.canDocker(a.docker.socket):
		return levelDocker
	}
	return levelCommon
}

// levels lista os níveis que este servidor consegue dar a uma conta nova.
func levels() []string {
	out := []string{levelCommon}
	if _, err := user.LookupGroup("docker"); err == nil {
		out = append(out, levelDocker)
	}
	_, noSudo := exec.LookPath("sudo")
	if _, err := user.LookupGroup("sudo"); err == nil && noSudo == nil {
		out = append(out, levelAdmin)
	}
	return out
}

func (a *accounts) list(r *http.Request) (any, error) {
	me := a.auth.user(r)
	if me == nil {
		return nil, &httpError{401, "sessão expirada, entre novamente"}
	}
	names, err := localAccounts()
	if err != nil {
		return nil, err
	}
	shadow, err := os.ReadFile("/etc/shadow")
	if err != nil {
		return nil, err
	}
	locked := noPassword(string(shadow))
	out := []accountView{}
	for _, n := range names {
		u, err := lookupLinuxUser(n)
		if errors.Is(err, errNoUser) {
			continue
		}
		if err != nil {
			return nil, err
		}
		v := accountView{Name: n, Level: a.level(u), Me: n == me.Name}
		if locked[n] {
			v.Problem = "sem senha ou bloqueada"
		} else if u.canLogin() != nil {
			v.Problem = "vencida: não consegue entrar"
		}
		out = append(out, v)
	}
	return map[string]any{"users": out, "levels": levels(), "minPassword": minPassword}, nil
}

func (a *accounts) create(r *http.Request) (any, error) {
	var in struct{ Name, Password, Level string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if !reNewUser.MatchString(in.Name) {
		return nil, bad("nome de usuário inválido: comece com uma letra e use só letras minúsculas sem acento, números, - e _ (até 32)")
	}
	if in.Name == publicUser {
		return nil, bad("o nome %s é usado pelas pastas públicas; escolha outro", in.Name)
	}
	if err := checkNewPassword(in.Name, in.Password); err != nil {
		return nil, err
	}
	if !slices.Contains([]string{levelCommon, levelDocker, levelAdmin}, in.Level) {
		return nil, bad("escolha o que o usuário pode fazer")
	}
	if !slices.Contains(levels(), in.Level) {
		return nil, bad("este servidor não tem o %s instalado, necessário para esse nível de acesso", map[string]string{levelDocker: "Docker", levelAdmin: "sudo"}[in.Level])
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, db := range []string{"passwd", "group"} {
		_, err := quick("", "getent", db, in.Name)
		var ee *exec.ExitError
		if err == nil {
			return nil, &httpError{409, "o nome " + in.Name + " já está em uso neste servidor; escolha outro"}
		} else if !errors.As(err, &ee) || ee.ExitCode() != 2 {
			return nil, fmt.Errorf("não consegui consultar os usuários do sistema: %w", err)
		}
	}
	// Uma pasta que sobrou de outra pessoa não pode passar para a conta nova.
	home := filepath.Join("/home", in.Name)
	if _, err := os.Lstat(home); err == nil {
		return nil, &httpError{409, "já existe a pasta " + home + ", talvez de um usuário antigo; escolha outro nome"}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	args := []string{"--create-home", "--home-dir", home, "--shell", "/bin/bash", "--user-group"}
	switch in.Level {
	case levelDocker:
		args = append(args, "--groups", "docker")
	case levelAdmin:
		args = append(args, "--groups", "sudo")
	}
	// A conta nasce bloqueada e só passa a valer quando recebe a senha.
	if _, err := command("useradd", append(args, in.Name)...); err != nil {
		return nil, fmt.Errorf("não consegui criar o usuário: %w", err)
	}
	if err := setPassword(in.Name, in.Password); err != nil {
		if _, e := command("userdel", "--remove", in.Name); e != nil {
			log.Printf("a conta %s ficou criada, sem senha: %v", in.Name, e)
		}
		return nil, err
	}
	log.Printf("usuário %s criado com o nível %s", in.Name, in.Level)
	// O sudoers pode ter sido mudado à mão: mostra o que a conta pode de verdade.
	u, err := lookupLinuxUser(in.Name)
	if err != nil {
		return nil, err
	}
	return map[string]any{"name": in.Name, "level": a.level(u)}, nil
}

// reset troca a senha de outra pessoa. A própria passa por change, que pede a atual.
func (a *accounts) reset(r *http.Request) (any, error) {
	var in struct{ Password string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	name := r.PathValue("name")
	me := a.auth.user(r)
	if me == nil {
		return nil, &httpError{401, "sessão expirada, entre novamente"}
	}
	if name == me.Name {
		return nil, bad("para trocar a sua própria senha, informe também a atual")
	}
	names, err := localAccounts()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(names, name) {
		return nil, &httpError{404, "usuário não encontrado"}
	}
	if err := checkNewPassword(name, in.Password); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := setPassword(name, in.Password); err != nil {
		return nil, err
	}
	log.Printf("senha de %s trocada por %s", name, me.Name)
	return nil, nil
}

// change troca a senha de quem está usando o painel. Todas as sessões abertas
// com a senha antiga caem, e este navegador recebe uma nova.
func (a *accounts) change(r *http.Request) (any, error) {
	var in struct{ Current, Password string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	me := a.auth.user(r)
	if me == nil {
		return nil, &httpError{401, "sessão expirada, entre novamente"}
	}
	if err := checkNewPassword(me.Name, in.Password); err != nil {
		return nil, err
	}
	// Mesmo limite de tentativas do login: uma sessão esquecida aberta não pode
	// servir para adivinhar a senha.
	if err := a.auth.attempt(clientIP(r)); err != nil {
		return nil, err
	}
	a.auth.checkMu.Lock()
	ok, err := a.auth.password(me.Name, in.Current)
	a.auth.checkMu.Unlock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &httpError{403, "a senha atual está incorreta"}
	}
	a.auth.success(clientIP(r))
	if in.Current == in.Password {
		return nil, bad("a senha nova é igual à atual")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := setPassword(me.Name, in.Password); err != nil {
		return nil, err
	}
	log.Printf("%s trocou a própria senha", me.Name)
	u, err := a.auth.account(me.Name)
	if err != nil {
		return nil, err
	}
	return map[string]string{"token": a.auth.newSession(u)}, nil
}
