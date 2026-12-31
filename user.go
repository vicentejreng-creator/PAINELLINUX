package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// linuxUser é uma conta do sistema, com o que o Linux permite a ela.
type linuxUser struct {
	Name     string
	UID, GID uint32
	Groups   []uint32 // inclui o grupo principal e os suplementares
	Home     string
	Shell    string
	Admin    bool // root, ou quem o sudo deixa abrir um shell de root

	secret [32]byte // muda quando a senha ou a validade da conta muda
}

var reUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

// quick executa uma consulta curta ao sistema. O limite evita que um sudo ou
// NSS travado na rede prenda o painel.
func quick(stdin, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Env = append(os.Environ(), "LC_ALL=C")
	c.Stdin = strings.NewReader(stdin)
	c.WaitDelay = time.Second
	out, err := c.Output()
	return strings.TrimSpace(string(out)), err
}

var errNoUser = errors.New("usuário não encontrado")

func parsePasswd(line, name string) (*linuxUser, error) {
	f := strings.Split(line, ":")
	// O getent também aceita números (uid), então conferimos o nome devolvido.
	if len(f) != 7 || f[0] != name {
		return nil, errNoUser
	}
	uid, err1 := strconv.ParseUint(f[2], 10, 32)
	gid, err2 := strconv.ParseUint(f[3], 10, 32)
	if err1 != nil || err2 != nil {
		return nil, errNoUser
	}
	u := &linuxUser{Name: name, UID: uint32(uid), GID: uint32(gid), Home: f[5], Shell: f[6]}
	if u.Shell == "" {
		u.Shell = "/bin/sh"
	}
	return u, nil
}

// lookupLinuxUser lê a conta, os grupos e os direitos de administrador.
func lookupLinuxUser(name string) (*linuxUser, error) {
	if !reUser.MatchString(name) {
		return nil, errNoUser
	}
	line, err := quick("", "getent", "passwd", name)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 2 {
			return nil, errNoUser
		}
		return nil, fmt.Errorf("não consegui consultar os usuários do sistema: %w", err)
	}
	u, err := parsePasswd(line, name)
	if err != nil {
		return nil, err
	}
	ids, err := quick("", "id", "-G", "--", name)
	if err != nil {
		return nil, fmt.Errorf("não consegui consultar os grupos de %s: %w", name, err)
	}
	for _, s := range strings.Fields(ids) {
		g, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return nil, err
		}
		u.Groups = append(u.Groups, uint32(g))
	}
	shadow, _ := quick("", "getent", "shadow", name)
	u.secret = sha256.Sum256([]byte(line + "\n" + shadow))
	u.Admin = u.UID == 0
	if !u.Admin {
		// Pergunta ao próprio sudo, em vez de olhar o grupo: assim valem também
		// as regras do sudoers. Quem só pode rodar alguns comandos não é admin.
		_, err := quick("", "sudo", "-n", "-l", "-U", name, "-u", "root", "/bin/sh")
		u.Admin = err == nil
	}
	return u, nil
}

// canLogin aplica as regras de acesso da conta: shell válido e prazo de validade.
func (u *linuxUser) canLogin() error {
	if b := filepath.Base(u.Shell); b == "nologin" || b == "false" {
		return &httpError{403, "esta conta do Linux não permite login"}
	}
	_, err := quick("", "unix_chkpwd", u.Name, "chkexpiry")
	var ee *exec.ExitError
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &ee):
		return fmt.Errorf("não consegui verificar a conta: %w", err)
	}
	switch ee.ExitCode() {
	case 12, 27: // PAM_NEW_AUTHTOK_REQD, PAM_AUTHTOK_EXPIRED
		return &httpError{403, "a senha desta conta venceu; peça a um administrador para trocá-la em Ajustes, ou use o comando passwd no servidor"}
	case 13: // PAM_ACCT_EXPIRED
		return &httpError{403, "esta conta do Linux está vencida"}
	}
	return &httpError{403, "o Linux recusou esta conta"}
}

// checkPassword confere a senha com o unix_chkpwd, o verificador do próprio PAM.
// Ele entende todos os formatos de senha do sistema.
func checkPassword(name, pw string) (bool, error) {
	if pw == "" || len(pw) > 500 || strings.ContainsRune(pw, 0) {
		return false, nil
	}
	_, err := quick(pw+"\x00", "unix_chkpwd", name, "nonull")
	var ee *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &ee) && ee.Exited():
		return false, nil
	}
	return false, fmt.Errorf("não consegui verificar a senha: %w", err)
}

// canDocker diz se o usuário consegue falar com o Docker neste servidor: pelas
// permissões do socket (normalmente o grupo docker) ou como administrador.
func (u *linuxUser) canDocker(socket string) bool {
	if u.Admin {
		return true
	}
	fi, err := os.Stat(socket)
	if err != nil {
		// Docker parado ou não instalado: vale o grupo, para o aviso certo aparecer.
		g, err := user.LookupGroup("docker")
		return err == nil && slices.Contains(u.gids(), g.Gid)
	}
	st := fi.Sys().(*syscall.Stat_t)
	switch mode := fi.Mode().Perm(); {
	case st.Uid == u.UID:
		return mode&0o200 != 0
	case slices.Contains(u.Groups, st.Gid):
		return mode&0o020 != 0
	default:
		return mode&0o002 != 0
	}
}

func (u *linuxUser) gids() (out []string) {
	for _, g := range u.Groups {
		out = append(out, strconv.FormatUint(uint64(g), 10))
	}
	return
}

// accountStamp muda quando algum arquivo de contas ou do sudo é alterado.
func accountStamp() string {
	files := []string{"/etc/passwd", "/etc/group", "/etc/shadow", "/etc/sudoers", "/etc/sudoers.d"}
	more, _ := filepath.Glob("/etc/sudoers.d/*")
	var b strings.Builder
	for _, f := range append(files, more...) {
		if fi, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "%s %d %d\n", f, fi.ModTime().UnixNano(), fi.Size())
		}
	}
	return b.String()
}
