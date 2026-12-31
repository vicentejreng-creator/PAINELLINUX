package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Este arquivo cuida de discos que entram e saem com o servidor ligado, e de
// baias: aparelhos que mostram vários HDs por um só cabo USB. Numa baia, os HDs
// costumam ter o mesmo modelo, o mesmo tamanho e até o mesmo número de série, e a
// letra (sdb, sdc...) muda a cada vez que ela é ligada.

const sysBlock = "/sys/class/block/"

// attachment identifica a conexão atual de um disco. Muda quando ele é
// desconectado e volta, mesmo que receba a mesma letra.
func attachment(name string) string {
	where, err := filepath.EvalSymlinks(sysBlock + name)
	if err != nil {
		return ""
	}
	seq, _ := os.ReadFile(sysBlock + name + "/diskseq") // não existe no Debian 11
	return strings.TrimSpace(string(seq)) + "|" + where
}

// identity resume tudo o que distingue um disco dos outros. A tela devolve esse
// código ao formatar ou ejetar, para o painel não agir no disco errado se as
// letras tiverem mudado.
func (b *blk) identity() string {
	s := fmt.Sprintf("%s|%s|%s|%d", attachment(b.Name), str(b.Model), str(b.Serial), b.Size)
	b.walk(func(n *blk) { s += "|" + n.Name + "=" + str(n.UUID) })
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:12])
}

var errDiskChanged = &httpError{409, "os discos mudaram desde que a tela foi carregada; atualize e confira de novo"}

var reUSBDev = regexp.MustCompile(`^[0-9]+-[0-9]+(\.[0-9]+)*$`)

// usbPath separa, do endereço do disco no kernel, a porta USB do servidor e o
// aparelho USB. HDs de uma baia têm sempre a mesma porta. Têm também o mesmo
// aparelho quando um único circuito atende a todos.
func usbPath(sys string) (port, dev string) {
	at := ""
	for _, c := range strings.Split(strings.TrimPrefix(sys, "/"), "/") {
		at += "/" + c
		if reUSBDev.MatchString(c) {
			if port == "" {
				port = at
			}
			dev = at
		}
	}
	return
}

func (b *blk) usb() (port, dev string) {
	where, err := filepath.EvalSymlinks(sysBlock + b.Name)
	if err != nil {
		return "", ""
	}
	return usbPath(where)
}

// ---- ejetar ----

func (s *storage) eject(r *http.Request) (any, error) {
	var in struct {
		Disk, ID string
		All      bool // todos os discos da mesma porta USB
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, n, disks, err := s.find(in.Disk)
	if err != nil {
		return nil, err
	}
	if d != n || str(d.Tran) != "usb" {
		return nil, bad("só discos USB podem ser ejetados")
	}
	if d.identity() != in.ID {
		return nil, errDiskChanged
	}
	out := []*blk{d}
	if port, _ := d.usb(); in.All && port != "" {
		out = slices.DeleteFunc(slices.Clone(disks), func(x *blk) bool { p, _ := x.usb(); return p != port })
	}
	root, uuids := s.dockerRoot(), mountedByUUID(disks)
	for _, x := range out { // confere todos antes de mexer no primeiro
		if _, why := protection(x, root, uuids); why != "" {
			return nil, &httpError{403, x.Name + " não pode ser ejetado: " + why}
		}
		if err := s.canUnmount(x); err != nil {
			return nil, err
		}
	}
	for _, x := range out {
		if err := s.unmountAll(x); err != nil {
			return nil, err
		}
		s.let(x, x)
	}
	syscall.Sync()
	return nil, s.powerOff(out, disks)
}

// powerOff desliga os discos já desmontados. Desligar o aparelho USB desliga tudo
// o que está nele, então isso só é feito quando nenhum outro disco depende dele.
func (s *storage) powerOff(out, disks []*blk) error {
	leaving := func(x *blk) bool { return slices.Contains(out, x) }
	for _, d := range out {
		if _, err := os.Stat(sysBlock + d.Name); err != nil {
			continue // já saiu junto com outro do mesmo aparelho
		}
		_, dev := d.usb()
		shared := dev == "" || slices.ContainsFunc(disks, func(x *blk) bool { _, o := x.usb(); return o == dev && !leaving(x) })
		if !shared {
			// Sem o udisksctl: ele reconhece os discos pelo número de série e, com
			// números repetidos, poderia desligar o HD vizinho.
			for _, x := range out {
				if _, o := x.usb(); o == dev {
					if err := detach(x.Name); err != nil {
						return fmt.Errorf("os volumes foram desmontados, mas não consegui desligar %s: %w", x.Name, err)
					}
				}
			}
			_ = os.WriteFile(dev+"/remove", []byte("1"), 0o200) // corta a conexão USB; os HDs já pararam
			continue
		}
		if err := detach(d.Name); err != nil {
			return fmt.Errorf("os volumes foram desmontados, mas não consegui desligar %s: %w", d.Name, err)
		}
	}
	return nil
}

// detach para e solta um disco só, sem tocar nos outros do mesmo aparelho.
func detach(name string) error {
	dev := "/sys/block/" + name + "/device/"
	// Pede ao kernel que pare o motor do HD ao soltá-lo. O nome da opção depende
	// da versão do kernel; sem ela o disco sai do mesmo jeito, só que girando.
	for _, opt := range []string{"manage_system_start_stop", "manage_start_stop"} {
		files, _ := filepath.Glob(dev + "scsi_disk/*/" + opt)
		for _, f := range files {
			_ = os.WriteFile(f, []byte("1"), 0o200)
		}
	}
	return os.WriteFile(dev+"delete", []byte("1"), 0o200)
}

// rescan procura discos que a baia não anunciou, como um HD trocado com ela
// ligada ou um que foi ejetado e continua no lugar.
func (s *storage) rescan(*http.Request) (any, error) {
	s.probeReset()
	if !s.mu.TryLock() {
		return nil, nil // formatando ou montando: a lista já serve
	}
	defer func() {
		s.mu.Unlock()
		s.settle()
	}()
	// Quem pediu para procurar quer outra tentativa nos discos que não montaram.
	st := s.loadState()
	if len(st.Failed) > 0 {
		maps.DeleteFunc(st.Settled, func(k string, _ bool) bool { return st.Failed[k[strings.LastIndex(k, "|")+1:]] })
		clear(st.Failed)
		s.saveState(st)
	}
	hosts, _ := filepath.Glob("/sys/class/scsi_host/host*")
	for _, h := range hosts {
		where, err := filepath.EvalSymlinks(h)
		if err != nil {
			continue
		}
		if port, _ := usbPath(where); port != "" {
			_ = os.WriteFile(h+"/scan", []byte("- - -"), 0o200)
		}
	}
	_, _ = command("udevadm", "settle", "--timeout=5")
	return nil, nil
}

// ---- discos que entram e saem ----

// attachState é o que o painel lembra das conexões, inclusive entre reinícios.
type attachState struct {
	Boot     string          `json:"boot"`
	Settled  map[string]bool `json:"settled"`  // conexões já montadas uma vez; não insiste depois
	Failed   map[string]bool `json:"failed"`   // UUIDs conectados que não montaram
	Released map[string]bool `json:"released"` // UUIDs desmontados por alguém: a falta deles não é problema
}

func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

// loadState devolve uma cópia, que saveState põe no lugar.
func (s *storage) loadState() *attachState {
	if st := s.att.Load(); st != nil {
		return &attachState{st.Boot, maps.Clone(st.Settled), maps.Clone(st.Failed), maps.Clone(st.Released)}
	}
	st := &attachState{}
	if b, err := os.ReadFile(s.state); err == nil {
		_ = json.Unmarshal(b, st)
	}
	if id := bootID(); st.Boot != id || st.Settled == nil {
		st.Boot, st.Settled = id, map[string]bool{}
	}
	if st.Failed == nil {
		st.Failed = map[string]bool{}
	}
	if st.Released == nil {
		st.Released = map[string]bool{}
	}
	return st
}

func (s *storage) saveState(st *attachState) {
	s.att.Store(st)
	if s.state == "" {
		return
	}
	b, _ := json.Marshal(st)
	if err := writeAtomic(s.state, b, 0o600); err != nil {
		log.Printf("discos: não consegui gravar %s: %v", s.state, err)
	}
}

// let anota que alguém desmontou o volume: ele não volta a ser montado sozinho
// nem gera aviso ao ser desconectado.
func (s *storage) let(disk, node *blk) {
	st := s.loadState()
	at := attachment(disk.Name)
	node.walk(func(n *blk) {
		if u := str(n.UUID); u != "" {
			st.Settled[at+"|"+u], st.Released[u] = true, true
		}
	})
	s.saveState(st)
}

type fstabLine struct {
	UUID, Dir string
	Managed   bool // criada pelo painel
}

// fstabData são as montagens automáticas nas áreas de discos do usuário, criadas
// pelo painel ou à mão.
func fstabData(tab string) (out []fstabLine) {
	for _, l := range strings.Split(tab, "\n") {
		f := strings.Fields(l)
		if len(f) < 4 || !strings.HasPrefix(f[0], "UUID=") && !strings.HasPrefix(f[0], "/dev/disk/by-uuid/") {
			continue
		}
		dir := unescapeMount.Replace(f[1])
		if userMount(dir) && !slices.Contains(strings.Split(f[3], ","), "noauto") {
			out = append(out, fstabLine{fstabUUID(l), dir, fstabManaged(l)})
		}
	}
	return
}

func (s *storage) planned() []fstabLine {
	b, _ := os.ReadFile(s.fstab)
	return fstabData(string(b))
}

// reserved são as pastas dos discos e das unidades de rede, mesmo desligados.
func (s *storage) reserved() []fstabLine {
	if s.network == nil {
		return s.planned()
	}
	return append(s.planned(), s.network.dirs()...)
}

// deadMounts são montagens cujo disco não existe mais, porque o cabo foi puxado
// ou a baia foi desligada. Elas seguram a pasta e impedem o disco de voltar.
func deadMounts(mountinfo string, exists func(path string) bool) (dirs []string) {
	for l := range strings.Lines(mountinfo) {
		left, right, ok := strings.Cut(l, " - ")
		f, src := strings.Fields(left), strings.Fields(right)
		if !ok || len(f) < 5 || len(src) < 2 || !strings.HasPrefix(src[1], "/dev/") {
			continue
		}
		dir := unescapeMount.Replace(f[4])
		if !userMount(dir) {
			continue
		}
		node := "/sys/dev/block/" + f[2]
		if strings.HasPrefix(f[2], "0:") { // Btrfs não mostra o número do disco
			if strings.HasPrefix(src[1], "/dev/mapper/") {
				continue
			}
			node = sysBlock + filepath.Base(src[1])
		}
		if !exists(node) {
			dirs = append(dirs, dir)
		}
	}
	slices.Reverse(dirs) // as de dentro primeiro
	return
}

var unescapeMount = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return !errors.Is(err, os.ErrNotExist)
}

// follow acompanha as conexões enquanto o painel estiver ligado. O systemd só
// monta o que está no fstab na partida do servidor: uma baia ligada depois, ou
// que demora a acordar os HDs, ficaria sem montar.
func (s *storage) follow() {
	last, left := "", 0
	for {
		// Consultar o kernel custa pouco; o resto só roda quando algo mudou. O
		// estado é lido antes de conferir: um HD que chega enquanto outro é
		// montado muda o próximo estado e não passa despercebido.
		if sig := attachSignature(); sig != last {
			last, left = sig, 5
		}
		if left > 0 {
			// O disco aparece no kernel antes de o udev descobrir o que há nele.
			_, _ = command("udevadm", "settle", "--timeout=10")
			if again, ran := s.settle(); ran {
				if left--; !again {
					left = min(left, 1) // confere mais uma vez e para
				}
			}
		}
		time.Sleep(4 * time.Second)
	}
}

func attachSignature() string {
	var b strings.Builder
	es, _ := os.ReadDir(sysBlock)
	for _, e := range es {
		seq, _ := os.ReadFile(sysBlock + e.Name() + "/diskseq")
		b.WriteString(e.Name() + "=" + string(seq))
	}
	m, _ := os.ReadFile("/proc/self/mountinfo")
	b.Write(m)
	return b.String()
}

// settle solta as montagens mortas e monta os discos do fstab que chegaram.
// again pede outra tentativa: um HD pode demorar a responder.
func (s *storage) settle() (again, ran bool) {
	if !s.mu.TryLock() {
		return false, false
	}
	defer s.mu.Unlock()
	info, _ := os.ReadFile("/proc/self/mountinfo")
	for _, dir := range deadMounts(string(info), pathExists) {
		log.Printf("discos: o disco de %s foi desconectado sem ejetar", dir)
		if s.release != nil {
			s.release(dir)
		}
		if _, err := command("umount", "-l", dir); err != nil {
			log.Printf("discos: não consegui soltar %s: %v", dir, err)
		}
	}
	disks, err := s.scan()
	if err != nil {
		return true, true
	}
	st, ours, mounted := s.loadState(), s.planned(), mountedByUUID(disks)
	before, _ := json.Marshal(st)
	seen := map[string]bool{}
	for _, d := range disks {
		at := attachment(d.Name)
		d.walk(func(n *blk) {
			u := str(n.UUID)
			i := slices.IndexFunc(ours, func(l fstabLine) bool { return l.UUID == u })
			if u == "" || i < 0 {
				return
			}
			key := at + "|" + u
			seen[key] = true
			if len(n.mounts()) > 0 {
				st.Settled[key] = true
				delete(st.Failed, u)
				delete(st.Released, u)
				return
			}
			if _, dup := mounted[u]; dup || st.Settled[key] {
				return
			}
			dir := ours[i].Dir
			if err := mountFstab(dir); err != nil {
				log.Printf("discos: %s chegou, mas não consegui montar em %s: %v", n.Name, dir, err)
				if s.fails == nil {
					s.fails = map[string]int{}
				}
				if s.fails[key]++; s.fails[key] < 3 {
					again = true
				} else {
					st.Settled[key], st.Failed[u] = true, true
					delete(s.fails, key)
				}
				return
			}
			mounted[u] = n.Path
			st.Settled[key] = true
			delete(st.Failed, u)
			delete(st.Released, u)
			log.Printf("discos: %s montado em %s", n.Name, dir)
			go s.restartUsers(dir)
		})
	}
	for k := range st.Settled {
		if !seen[k] {
			delete(st.Settled, k)
		}
	}
	if after, _ := json.Marshal(st); string(after) != string(before) {
		s.saveState(st)
	}
	return again, true
}

func mountFstab(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Pelo systemd, para não montar duas vezes se ele também estiver montando.
	if unit, err := command("systemd-escape", "-p", "--suffix=mount", dir); err == nil {
		if _, err := command("systemctl", "start", unit); err == nil {
			return nil
		}
	}
	if exec.Command("findmnt", "-n", "--mountpoint", dir).Run() == nil {
		return nil
	}
	_, err := command("mount", dir)
	return err
}

// restartUsers reinicia os containers ligados que usam a pasta: eles começaram
// antes do disco e continuariam presos à pasta vazia ou ao disco que saiu.
func (s *storage) restartUsers(dir string) {
	if s.docker == nil {
		return
	}
	cs, err := s.docker.ps(false)
	if err != nil {
		return
	}
	for _, c := range cs {
		if p := c.Labels["com.docker.compose.project"]; p != "" && s.busy != nil && s.busy(p) {
			continue
		}
		for _, m := range c.Mounts {
			if m.Source != "" && under(m.Source, dir) {
				log.Printf("discos: reiniciando %s, que usa %s", c.name(), dir)
				if err := s.docker.call("POST", "/containers/"+c.ID+"/restart", nil, nil); err != nil {
					log.Printf("discos: não consegui reiniciar %s: %v", c.name(), err)
				}
				break
			}
		}
	}
}

// ---- discos ausentes ----

type absentDisk struct {
	UUID     string `json:"uuid"`
	Dir      string `json:"dir"`
	Managed  bool   `json:"managed"`
	Released bool   `json:"released"` // foi ejetado ou desmontado por alguém
}

// absent lista os discos com montagem automática que não estão disponíveis.
func (s *storage) absent() ([]absentDisk, error) {
	disks, err := s.scan()
	if err != nil {
		return nil, err
	}
	here := map[string]bool{}
	for _, d := range disks {
		d.walk(func(n *blk) { here[str(n.UUID)] = true })
	}
	st, out := s.loadState(), []absentDisk{}
	for _, l := range s.planned() {
		if !here[l.UUID] || st.Failed[l.UUID] {
			out = append(out, absentDisk{l.UUID, l.Dir, l.Managed, st.Released[l.UUID]})
		}
	}
	return out, nil
}

func (s *storage) absentView(*http.Request) (any, error) { return s.absent() }

// forget tira a montagem automática de um disco que não vai voltar.
func (s *storage) forget(r *http.Request) (any, error) {
	var in struct{ UUID string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	gone, err := s.absent()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(gone, func(a absentDisk) bool { return a.UUID == in.UUID })
	if i < 0 || s.loadState().Failed[in.UUID] {
		return nil, &httpError{409, "este disco está conectado; atualize a tela"}
	}
	if !gone[i].Managed {
		return nil, bad("esta montagem foi criada à mão em %s; altere por lá", s.fstab)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.editFstab(func(t string) string { return fstabRemove(t, in.UUID) }); err != nil {
		return nil, err
	}
	st := s.loadState()
	delete(st.Released, in.UUID)
	s.saveState(st)
	_ = os.Remove(gone[i].Dir) // só remove se estiver vazia
	return nil, nil
}

// awayFrom diz em que pasta deveria estar montado o disco de p, se ele não
// estiver lá. Sem isso, a pasta vazia pareceria um disco com tudo apagado.
func awayFrom(p string, ours []fstabLine, mounts [][2]string) string {
	for _, l := range ours {
		if under(p, l.Dir) && !slices.ContainsFunc(mounts, func(m [2]string) bool { return m[0] == l.Dir }) {
			return l.Dir
		}
	}
	return ""
}

func (s *storage) away(p string) error {
	if s.network != nil {
		if err := s.network.away(p); err != nil {
			return err
		}
	}
	mounts := mountPoints()
	if dir := awayFrom(p, s.planned(), mounts); dir != "" {
		return errors.New("o disco de " + dir + " não está conectado ou não responde")
	}
	// Um disco montado por outro programa não está no fstab, mas deixa a pasta vazia.
	if userMount(p) && !slices.ContainsFunc(mounts, func(m [2]string) bool { return userMount(m[0]) && under(p, m[0]) }) {
		if es, err := os.ReadDir(p); err == nil && len(es) == 0 {
			return errors.New("a pasta está vazia e não há disco montado nela")
		}
	}
	return nil
}
