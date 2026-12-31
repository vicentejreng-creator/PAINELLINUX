package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestParseAddress(t *testing.T) {
	for in, want := range map[string]string{
		`\\192.168.0.10\Fotos`:          "192.168.0.10|Fotos|",
		`//nas/dados/Meus Vídeos/2026/`: "nas|dados|Meus Vídeos/2026",
		`smb://nas.local/backup`:        "nas.local|backup|",
		` PC-SALA\C$ `:                  "PC-SALA|C$|",
		`192.168.0.10`:                  "192.168.0.10||",
		``:                              "",
		`\\pc\a,uid=0`:                  "",
		`\\pc\a\..\b`:                   "",
		`\\pc;x\a`:                      "",
		`-o\a`:                          "",
		"\\\\pc\\a\nb":                  "",
	} {
		h, s, sub, err := parseAddress(in)
		got := h + "|" + s + "|" + sub
		if want == "" && err == nil || want != "" && (err != nil || got != want) {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	if c := (netConf{Host: "pc", Share: "a", Sub: "b/c"}); c.address() != `\\pc\a\b\c` || c.source() != "//pc/a/b/c" {
		t.Error(c.address(), c.source())
	}
}

func TestNetLogin(t *testing.T) {
	d := t.TempDir()
	n := newNetwork(d, &storage{}, newJobs())
	n.units = []*netUnit{{conf: netConf{ID: "x", Host: "pc", User: "ana", Domain: "CASA"}}}
	if err := n.writeSecret(n.secret("x"), credentials("CASA", "ana", "s,1 ")); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(n.secret("x")); st.Mode().Perm() != 0o600 {
		t.Error("a senha não está protegida")
	}
	b, _, err := n.login("x", "PC", `CASA\ana`, "")
	if err != nil || string(b) != "username=ana\npassword=s,1 \ndomain=CASA\n" {
		t.Errorf("%q %v", b, err)
	}
	// A senha guardada não pode ir para outro computador nem outro usuário.
	for _, c := range [][2]string{{"outro", `CASA\ana`}, {"pc", "ana"}, {"pc", `CASA\bia`}} {
		if _, _, err := n.login("x", c[0], c[1], ""); err == nil {
			t.Errorf("aceitou %v", c)
		}
	}
	for _, c := range [][2]string{{"a\nb", "x"}, {"a", "x\ny"}, {"", "x"}, {`CASA\`, ""}} {
		if _, _, err := n.login("", "pc", c[0], c[1]); err == nil {
			t.Errorf("aceitou %q", c)
		}
	}
}

func TestMountError(t *testing.T) {
	c := netConf{Host: "pc", Share: "a", User: "ana"}
	var le *loginError
	if err := mountError(c, "mount error(13): Permission denied", errors.New("x")); !errors.As(err, &le) {
		t.Error("senha recusada precisa parar as tentativas:", err)
	}
	for code, part := range map[string]string{"2": "não encontrei", "95": "SMB 1", "79": "nls_utf8", "112": "parou de responder"} {
		if err := mountError(c, "mount error("+code+"): x", errors.New("x")); errors.As(err, &le) || !strings.Contains(err.Error(), part) {
			t.Error(code, err)
		}
	}
}

func TestReachRefusesSelf(t *testing.T) {
	if _, err := reach("127.0.0.1"); !errors.Is(err, errOwnShare) {
		t.Error(err)
	}
}

func TestNetworkInBackup(t *testing.T) {
	n := &network{units: []*netUnit{
		{conf: netConf{ID: "a", Name: "fotos", Host: "nas"}, netState: netState{ip: "10.0.0.2", State: "on"}},
		{conf: netConf{ID: "b", Name: "copias", Host: "10.0.0.2"}, netState: netState{ip: "10.0.0.2", State: "on"}},
		{conf: netConf{ID: "c", Name: "outro", Host: "pc", ReadOnly: true}, netState: netState{ip: "10.0.0.3", State: "on"}},
	}}
	disks := n.asDisks()
	if len(disks) != 2 {
		t.Fatal("um disco por computador:", len(disks))
	}
	for i, d := range disks { // finge que estão montadas
		for _, c := range d.Children {
			p := "/mnt/" + c.Name
			disks[i].Children[slices.Index(d.Children, c)].Mountpoint = &p
		}
	}
	if !sameDisk(disks, "/mnt/fotos/2026", "rede:b") || sameDisk(disks, "/mnt/outro", "rede:b") || sameDisk(disks, "/home", "rede:b") {
		t.Error("origem e destino no mesmo computador")
	}
	if l := n.candidates(); len(l) != 2 || l[0].UUID != "rede:a" {
		t.Error("somente leitura não serve para backup:", l)
	}
	s := &storage{fstab: filepath.Join(t.TempDir(), "fstab"), network: n}
	if s.away("/mnt/fotos/x") == nil || s.away("/home") != nil {
		t.Error("pasta de unidade desconectada")
	}
	if s.dirFree("/mnt/fotos", "disco") == nil || s.dirFree("/mnt/fotos", "rede:a") != nil {
		t.Error("pasta reservada")
	}
}

func TestNetDownMessages(t *testing.T) {
	err := &os.PathError{Op: "open", Path: "/mnt/x", Err: syscall.EHOSTDOWN}
	if !strings.Contains(fileError(err).msg, "unidade de rede") || !strings.Contains(onDisk(err).Error(), "unidade de rede") {
		t.Error(fileError(err), onDisk(err))
	}
	if !cifsAt("//pc/a /mnt/x cifs rw 0 0\n", "/mnt/x") || cifsAt("/dev/sdb1 /mnt/x ext4 rw 0 0\n", "/mnt/x") {
		t.Error("cifsAt")
	}
}

func TestReservedNames(t *testing.T) {
	for in, want := range map[string]string{"aux.c": "%61ux.c", "CON": "%43ON", "com1.txt": "%63om1.txt", "contas": "contas", "auxiliar.txt": "auxiliar.txt"} {
		if got := safeName(in); got != want {
			t.Error(in, got)
		}
	}
}

func TestParseShares(t *testing.T) {
	if l := parseShares("Disk|Fotos|minhas\nDisk|C$|\nIPC|IPC$|x\nPrinter|hp|\n"); !slices.Equal(l, []string{"Fotos"}) {
		t.Error(l)
	}
}
