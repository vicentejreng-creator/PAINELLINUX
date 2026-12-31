package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type storage struct {
	mu        sync.Mutex // uma operação de disco por vez
	fstab     string
	allowLoop bool // só para testes
	docker    *docker
	jobs      *jobs
	network   *network
	release   func(dir string) // fecha as conexões de rede às pastas do disco
	backingUp func(dir string) bool
	busy      func(project string) bool // o painel está mexendo neste aplicativo

	state string                      // arquivo com o que se sabe das conexões
	att   atomic.Pointer[attachState] // nunca alterado no lugar: quem grava troca, com mu travado
	fails map[string]int

	probeMu sync.Mutex
	probes  map[string]*probe
}

// blk é um nó da árvore do lsblk.
type blk struct {
	Name        string    `json:"name"`
	Path        string    `json:"path"`
	Type        string    `json:"type"`
	Size        uint64    `json:"size"`
	Model       *string   `json:"model"`
	Serial      *string   `json:"serial"`
	Fstype      *string   `json:"fstype"`
	Label       *string   `json:"label"`
	UUID        *string   `json:"uuid"`
	Tran        *string   `json:"tran"`
	RM          bool      `json:"rm"`
	Hotplug     bool      `json:"hotplug"`
	Rota        bool      `json:"rota"`
	RO          bool      `json:"ro"`
	Mountpoint  *string   `json:"mountpoint"`
	Mountpoints []*string `json:"mountpoints"`
	Children    []*blk    `json:"children"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func (b *blk) mounts() []string {
	var out []string
	for _, m := range append(b.Mountpoints, b.Mountpoint) {
		if m != nil && *m != "" {
			out = append(out, *m)
		}
	}
	return out
}

func (b *blk) walk(fn func(*blk)) {
	fn(b)
	for _, c := range b.Children {
		c.walk(fn)
	}
}

func parseLsblk(b []byte) ([]*blk, error) {
	var v struct{ Blockdevices []*blk }
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("não entendi a saída do lsblk: %w", err)
	}
	return v.Blockdevices, nil
}

// reEmmcArea são as áreas de firmware de um chip eMMC (mmcblk0boot0, mmcblk0rpmb).
// O kernel as mostra como discos, mas não servem para guardar arquivos.
var reEmmcArea = regexp.MustCompile(`^mmcblk[0-9]+(boot[0-9]+|rpmb|gp[0-9]+)$`)

func (s *storage) scan() ([]*blk, error) {
	cols := "NAME,PATH,TYPE,SIZE,MODEL,SERIAL,FSTYPE,LABEL,UUID,TRAN,RM,HOTPLUG,ROTA,RO,"
	// MOUNTPOINTS só existe a partir do util-linux 2.37; o Debian 11 usa 2.36.
	out, err := exec.Command("lsblk", "-J", "-b", "-o", cols+"MOUNTPOINTS").Output()
	if err != nil {
		out, err = exec.Command("lsblk", "-J", "-b", "-o", cols+"MOUNTPOINT").Output()
	}
	if err != nil {
		return nil, fmt.Errorf("lsblk falhou: %w", err)
	}
	all, err := parseLsblk(out)
	if err != nil {
		return nil, err
	}
	var disks []*blk
	for _, d := range all {
		if d.Size == 0 || strings.HasPrefix(d.Name, "zram") || strings.HasPrefix(d.Name, "ram") || reEmmcArea.MatchString(d.Name) {
			continue
		}
		if d.Type == "disk" || d.Type == "loop" && s.allowLoop {
			disks = append(disks, d)
		}
	}
	return disks, nil
}

// userMount diz se o ponto de montagem está numa área de discos do usuário.
// Qualquer outro lugar (/, /boot, /var, /home...) é tratado como sistema.
func userMount(p string) bool {
	p = filepath.Clean(p)
	for _, root := range []string{"/mnt/", "/media/", "/run/media/"} {
		if strings.HasPrefix(p, root) {
			return true
		}
	}
	return false
}

func under(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// protection explica por que um disco não pode ser alterado pelo painel.
// Vazio significa que pode. É uma lista do que é permitido, não do que é
// proibido: na dúvida, o disco fica protegido.
func protection(disk *blk, dockerRoot string, mountedUUIDs map[string]string) (system bool, reason string) {
	disk.walk(func(n *blk) {
		for _, m := range n.mounts() {
			switch {
			case m == "[SWAP]":
				system, reason = true, "contém a memória swap em uso"
			case !userMount(m):
				system, reason = true, "usado pelo sistema em "+m
			case dockerRoot != "" && under(dockerRoot, m) && !system:
				reason = "guarda os dados do Docker"
			}
		}
		if reason != "" {
			return
		}
		switch f := str(n.Fstype); {
		case f == "LVM2_member" || f == "linux_raid_member" || f == "zfs_member":
			reason = "faz parte de um conjunto LVM, RAID ou ZFS"
		case n.Type != "disk" && n.Type != "part" && n.Type != "loop":
			reason = "tem um volume " + n.Type + " aberto"
		}
		// Btrfs com vários discos só aparece montado em um deles.
		if u := str(n.UUID); u != "" && reason == "" {
			if dev, ok := mountedUUIDs[u]; ok && len(n.mounts()) == 0 && dev != n.Path {
				reason = "faz parte do mesmo sistema de arquivos montado em " + dev
			}
		}
	})
	return
}

func mountedByUUID(disks []*blk) map[string]string {
	m := map[string]string{}
	for _, d := range disks {
		d.walk(func(n *blk) {
			if u := str(n.UUID); u != "" && len(n.mounts()) > 0 {
				m[u] = n.Path
			}
		})
	}
	return m
}

func (s *storage) dockerRoot() string {
	var v struct{ DockerRootDir string }
	if s.docker == nil || s.docker.call("GET", "/info", nil, &v) != nil {
		return "/var/lib/docker"
	}
	if p, err := filepath.EvalSymlinks(v.DockerRootDir); err == nil {
		return p
	}
	return v.DockerRootDir
}

type partView struct {
	Name    string   `json:"name"`
	Path    string   `json:"path"`
	Size    uint64   `json:"size"`
	Fstype  string   `json:"fstype"`
	Label   string   `json:"label"`
	UUID    string   `json:"uuid"`
	Mounts  []string `json:"mounts"`
	Used    uint64   `json:"used"`
	Free    uint64   `json:"free"`
	Total   uint64   `json:"total"`
	Auto    bool     `json:"auto"`    // está no fstab
	Managed bool     `json:"managed"` // a linha do fstab é do painel
	Can     bool     `json:"canMount"`
	Unmount bool     `json:"canUnmount"`
}

type diskView struct {
	ID       string       `json:"id"`
	Port     string       `json:"port"` // porta USB do servidor; igual nos HDs de uma baia
	Name     string       `json:"name"`
	Path     string       `json:"path"`
	Model    string       `json:"model"`
	Serial   string       `json:"serial"`
	Size     uint64       `json:"size"`
	Tran     string       `json:"tran"`
	External bool         `json:"external"`
	SSD      bool         `json:"ssd"`
	RO       bool         `json:"ro"`
	System   bool         `json:"system"`
	Locked   string       `json:"locked"`
	Content  contentState `json:"content"`
	Parts    []partView   `json:"parts"`
}

func external(d *blk) bool { return str(d.Tran) == "usb" || d.RM || d.Hotplug && str(d.Tran) != "sata" }

func mountable(fs string) bool {
	switch fs {
	case "ext2", "ext3", "ext4", "xfs", "btrfs", "vfat", "exfat", "ntfs", "f2fs":
		return true
	}
	return false
}

func (s *storage) list(*http.Request) (any, error) {
	disks, err := s.scan()
	if err != nil {
		return nil, err
	}
	tab, _ := os.ReadFile(s.fstab)
	root, uuids := s.dockerRoot(), mountedByUUID(disks)
	out := []diskView{}
	for _, d := range disks {
		v := diskView{Name: d.Name, Path: d.Path, Model: str(d.Model), Serial: str(d.Serial), Size: d.Size, Tran: str(d.Tran),
			External: external(d), SSD: !d.Rota, RO: d.RO, Parts: []partView{}}
		v.ID = d.identity()
		v.Port, _ = d.usb()
		v.System, v.Locked = protection(d, root, uuids)
		if !v.System {
			v.Content = s.content(d)
		}
		d.walk(func(n *blk) {
			if len(n.Children) > 0 || n == d && str(n.Fstype) == "" && len(n.mounts()) == 0 {
				return
			}
			p := partView{Name: n.Name, Path: n.Path, Size: n.Size, Fstype: str(n.Fstype), Label: str(n.Label), UUID: str(n.UUID), Mounts: n.mounts()}
			if p.Mounts == nil {
				p.Mounts = []string{}
			}
			for _, m := range p.Mounts {
				if m != "[SWAP]" {
					p.Total, p.Used, p.Free = usage(m)
					break
				}
			}
			p.Auto, p.Managed = fstabHas(string(tab), p.UUID)
			_, dup := uuids[p.UUID]
			p.Can = len(p.Mounts) == 0 && mountable(p.Fstype) && !dup
			p.Unmount = len(p.Mounts) > 0
			for _, m := range p.Mounts {
				p.Unmount = p.Unmount && userMount(m)
			}
			v.Parts = append(v.Parts, p)
		})
		out = append(out, v)
	}
	return out, nil
}

func (s *storage) find(name string) (disk, node *blk, disks []*blk, err error) {
	disks, err = s.scan()
	if err != nil {
		return
	}
	for _, d := range disks {
		d.walk(func(n *blk) {
			if n.Name == name && node == nil {
				disk, node = d, n
			}
		})
	}
	if node == nil {
		err = &httpError{404, "disco não encontrado; ele foi desconectado?"}
	}
	return
}

// ---- fstab ----

// fstabMark identifica as linhas do painel. Opções "x-" são ignoradas pelo mount.
const fstabMark = "x-painel-linux"

func fstabManaged(line string) bool {
	f := strings.Fields(line)
	return len(f) >= 4 && slices.Contains(strings.Split(f[3], ","), fstabMark)
}

func fstabUUID(line string) string {
	f := strings.Fields(line)
	if len(f) < 2 || strings.HasPrefix(f[0], "#") {
		return ""
	}
	if u, ok := strings.CutPrefix(f[0], "UUID="); ok {
		return strings.Trim(u, `"`)
	}
	return strings.TrimPrefix(f[0], "/dev/disk/by-uuid/")
}

func fstabHas(tab, uuid string) (any, managed bool) {
	if uuid == "" {
		return
	}
	for _, l := range strings.Split(tab, "\n") {
		if fstabUUID(l) == uuid {
			any = true
			managed = managed || fstabManaged(l)
		}
	}
	return
}

// fstabRemove tira apenas linhas criadas pelo painel.
func fstabRemove(tab, uuid string) string {
	var keep []string
	for _, l := range strings.Split(tab, "\n") {
		if fstabUUID(l) == uuid && fstabManaged(l) {
			continue
		}
		keep = append(keep, l)
	}
	return strings.Join(keep, "\n")
}

func fstabAdd(tab, uuid, dir, fs string) string {
	if tab != "" && !strings.HasSuffix(tab, "\n") {
		tab += "\n"
	}
	// nofail: o servidor liga mesmo sem o disco. before=docker: os containers só
	// sobem depois do disco montado, para não gravarem na pasta vazia.
	opts := mountOpts(fs) + ",nofail,x-systemd.device-timeout=15,x-systemd.before=docker.service," + fstabMark
	return tab + fmt.Sprintf("UUID=%s %s %s %s 0 0\n", uuid, dir, mountType(fs), opts)
}

func (s *storage) editFstab(fn func(string) string) error {
	old, err := os.ReadFile(s.fstab)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	next := fn(string(old))
	if next == string(old) {
		return nil
	}
	if err := writeAtomic(s.fstab+".painel-backup", old, 0o644); err != nil {
		return err
	}
	if err := writeAtomic(s.fstab, []byte(next), 0o644); err != nil {
		return err
	}
	_, _ = command("systemctl", "daemon-reload")
	return nil
}

// ---- montar e desmontar ----

func mountType(fs string) string {
	if fs == "ntfs" {
		if _, err := exec.LookPath("ntfs-3g"); err == nil {
			return "ntfs-3g"
		}
		return "ntfs3"
	}
	return fs
}

func mountOpts(fs string) string {
	switch fs {
	case "vfat", "exfat", "ntfs":
		// Esses formatos não guardam dono: entregamos ao primeiro usuário comum.
		return "defaults,nosuid,nodev,uid=1000,gid=1000,umask=002"
	}
	return "defaults,nosuid,nodev"
}

var reFolder = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,40}$`)

// twins diz se há mais de um volume com o mesmo UUID, como em um HD clonado.
func twins(disks []*blk, uuid string) bool {
	count := 0
	for _, d := range disks {
		d.walk(func(n *blk) {
			if uuid != "" && str(n.UUID) == uuid {
				count++
			}
		})
	}
	return count > 1
}

func (s *storage) mount(r *http.Request) (any, error) {
	var in struct {
		Part, UUID, Folder string
		Auto               bool
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if !reFolder.MatchString(in.Folder) {
		return nil, bad("nome da pasta inválido: use letras sem acento, números, - e _")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, n, disks, err := s.find(in.Part)
	if err != nil {
		return nil, err
	}
	if str(n.UUID) != in.UUID {
		return nil, &httpError{409, "o disco mudou desde que a tela foi carregada; atualize e tente de novo"}
	}
	fs := str(n.Fstype)
	if len(n.mounts()) > 0 || len(n.Children) > 0 {
		return nil, bad("este volume já está em uso")
	}
	if !mountable(fs) {
		return nil, bad("não sei montar o formato %q", fs)
	}
	if dev, ok := mountedByUUID(disks)[in.UUID]; ok && in.UUID != "" {
		return nil, bad("este sistema de arquivos já está montado em %s", dev)
	}
	if in.Auto && twins(disks, in.UUID) && fs != "btrfs" {
		return nil, bad("há outro disco conectado com a mesma identificação, provavelmente uma cópia deste; monte sem a opção de montar sempre, ou desconecte o outro")
	}
	if err := s.mountAt(n, "/mnt/"+in.Folder, in.Auto); err != nil {
		return nil, err
	}
	return map[string]string{"path": "/mnt/" + in.Folder}, nil
}

// dirFree recusa a pasta reservada para outro disco, mesmo que ele esteja desligado.
func (s *storage) dirFree(dir, uuid string) error {
	for _, l := range s.reserved() {
		if l.Dir == dir && l.UUID != uuid {
			return bad("a pasta %s é de outro disco ou unidade de rede, que monta sozinho nela; escolha outro nome", dir)
		}
	}
	return nil
}

// emptyDir confere se dá para montar em dir. uuid é de quem vai usar a pasta.
func (s *storage) emptyDir(dir, uuid string) error {
	if err := s.dirFree(dir, uuid); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !fi.IsDir():
		return bad("%s existe e não é uma pasta", dir)
	}
	if es, err := os.ReadDir(dir); err != nil || len(es) > 0 {
		return bad("a pasta %s já tem arquivos ou outro disco; escolha outro nome", dir)
	}
	if out, _ := command("findmnt", "-n", "--mountpoint", dir); out != "" {
		return bad("já existe um disco montado em %s", dir)
	}
	return nil
}

func (s *storage) mountAt(n *blk, dir string, auto bool) error {
	if err := s.emptyDir(dir, str(n.UUID)); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	fs := str(n.Fstype)
	if _, err := command("mount", "-t", mountType(fs), "-o", mountOpts(fs), n.Path, dir); err != nil {
		_ = os.Remove(dir)
		return fmt.Errorf("não consegui montar: %w", err)
	}
	if auto {
		return s.setAuto(n, dir, true)
	}
	return nil
}

func (s *storage) setAuto(n *blk, dir string, on bool) error {
	uuid := str(n.UUID)
	if uuid == "" {
		return bad("este volume não tem UUID, então não dá para montar automaticamente")
	}
	tab, _ := os.ReadFile(s.fstab)
	if has, managed := fstabHas(string(tab), uuid); has && !managed {
		if on {
			return nil // já configurado à mão
		}
		return bad("a montagem automática foi criada manualmente em %s; altere por lá", s.fstab)
	}
	return s.editFstab(func(t string) string {
		t = fstabRemove(t, uuid)
		if on {
			t = fstabAdd(t, uuid, dir, str(n.Fstype))
		}
		return t
	})
}

func (s *storage) automount(r *http.Request) (any, error) {
	var in struct {
		Part, UUID string
		On         bool
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, n, _, err := s.find(in.Part)
	if err != nil {
		return nil, err
	}
	if str(n.UUID) != in.UUID {
		return nil, &httpError{409, "o disco mudou desde que a tela foi carregada; atualize e tente de novo"}
	}
	ms := n.mounts()
	if in.On && (len(ms) == 0 || !userMount(ms[0]) || strings.ContainsAny(ms[0], " \t\n\\#")) {
		return nil, bad("monte o volume pelo painel antes de ligar a montagem automática")
	}
	dir := ""
	if len(ms) > 0 {
		dir = ms[0]
	}
	return nil, s.setAuto(n, dir, in.On)
}

// usedBy lista containers ligados que usam uma pasta. Desmontar debaixo deles
// "funciona", mas o container continua preso ao disco antigo.
func (s *storage) usedBy(dir string) []string {
	if s.docker == nil {
		return nil
	}
	cs, err := s.docker.ps(false)
	if err != nil {
		return nil
	}
	var out []string
	for _, c := range cs {
		for _, m := range c.Mounts {
			if m.Source != "" && under(m.Source, dir) {
				out = append(out, c.name())
				break
			}
		}
	}
	return out
}

func (s *storage) canUnmount(n *blk) error {
	var dirs []string
	n.walk(func(x *blk) { dirs = append(dirs, x.mounts()...) })
	for _, m := range dirs {
		if !userMount(m) {
			return &httpError{403, m + " é usado pelo sistema e não pode ser desmontado"}
		}
		if s.backingUp != nil && s.backingUp(m) {
			return &httpError{409, "há um backup em andamento neste disco; espere terminar ou cancele em Backup"}
		}
		if u := s.usedBy(m); len(u) > 0 {
			return &httpError{409, "pare antes os containers que usam este disco: " + strings.Join(u, ", ")}
		}
	}
	return nil
}

func (s *storage) unmountAll(n *blk) error {
	if err := s.canUnmount(n); err != nil {
		return err
	}
	var dirs []string
	n.walk(func(x *blk) { dirs = append(dirs, x.mounts()...) })
	for _, m := range dirs {
		if s.release != nil {
			s.release(m)
		}
		if out, err := command("umount", m); err != nil {
			if strings.Contains(out, "busy") {
				return &httpError{409, "o disco está em uso por algum programa; feche os arquivos em " + m + " e tente de novo"}
			}
			return err
		}
		_ = os.Remove(m) // só remove se estiver vazia
	}
	return nil
}

func (s *storage) unmount(r *http.Request) (any, error) {
	var in struct{ Part, UUID string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, n, _, err := s.find(in.Part)
	if err != nil {
		return nil, err
	}
	if str(n.UUID) != in.UUID {
		return nil, errDiskChanged
	}
	if err := s.unmountAll(n); err != nil {
		return nil, err
	}
	s.let(d, n)
	return nil, nil
}

// ---- formatar ----

func mkfsCmd(fs, label, dev string) ([]string, error) {
	limit := map[string]int{"ext4": 16, "exfat": 11, "ntfs": 32}[fs]
	if limit == 0 {
		return nil, bad("formato não suportado")
	}
	if !reFolder.MatchString(label) || len(label) > limit {
		return nil, bad("nome do disco inválido: até %d letras sem acento, números, - e _", limit)
	}
	switch fs {
	case "ext4":
		return []string{"mkfs.ext4", "-F", "-L", label, "-E", "root_owner=1000:1000", dev}, nil
	case "exfat":
		return []string{"mkfs.exfat", "-L", label, dev}, nil
	}
	return []string{"mkfs.ntfs", "-f", "-L", label, dev}, nil
}

// exclusive confirma com o kernel que ninguém está usando o disco ou suas
// partições, inclusive containers que ainda o tenham montado.
func exclusive(dev string) error {
	fd, err := syscall.Open(dev, syscall.O_RDWR|syscall.O_EXCL|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.EBUSY) {
			return &httpError{409, "o disco ainda está em uso; pare os programas ou containers que o usam"}
		}
		return fmt.Errorf("não consegui abrir %s: %w", dev, err)
	}
	return syscall.Close(fd)
}

// automountRule pede aos montadores automáticos (udisks2, devmon, ambientes
// gráficos) que ignorem o disco e as partições dele.
func automountRule(disk string) string {
	parts := disk + "[0-9]*"
	if c := disk[len(disk)-1]; c >= '0' && c <= '9' {
		parts = disk + "p[0-9]*"
	}
	return fmt.Sprintf("SUBSYSTEM==\"block\", KERNEL==\"%s|%s\", ENV{UDISKS_IGNORE}=\"1\", ENV{UDISKS_PRESENTATION_NOPOLICY}=\"1\"\n", disk, parts)
}

// holdAutomount impede que outro programa monte o disco no meio da formatação:
// cada etapa avisa o udev, e eles montariam de novo o que acabamos de desmontar.
// A regra fica em /run, então nem uma queda de energia a deixa para trás.
// Sem udev não há o que segurar, por isso as falhas aqui não impedem a formatação.
func holdAutomount(disk string) (release func()) {
	const dir = "/run/udev/rules.d"
	file := filepath.Join(dir, "99-painel-linux-formatar.rules")
	apply := func() {
		_, _ = command("udevadm", "control", "--reload")
		_, _ = command("udevadm", "trigger", "--action=change", "--subsystem-match=block", "--sysname-match="+disk+"*")
		_, _ = command("udevadm", "settle", "--timeout=10")
	}
	if os.MkdirAll(dir, 0o755) != nil || os.WriteFile(file, []byte(automountRule(disk)), 0o644) != nil {
		return func() {}
	}
	apply()
	return func() {
		_ = os.Remove(file)
		apply()
	}
}

// newDir confere se o disco d, depois de formatado, vai poder ser montado em dir.
func (s *storage) newDir(dir string, d *blk) error {
	own, uuids := false, map[string]bool{}
	d.walk(func(n *blk) {
		own = own || slices.Contains(n.mounts(), dir)
		uuids[str(n.UUID)] = true
	})
	for _, l := range s.reserved() {
		if l.Dir == dir && !uuids[l.UUID] {
			return bad("a pasta %s é de outro disco; escolha outro nome", dir)
		}
	}
	if es, err := os.ReadDir(dir); !own && (err == nil && len(es) > 0 || err != nil && !errors.Is(err, os.ErrNotExist)) {
		return bad("já existe algo em %s; escolha outro nome", dir)
	}
	return nil
}

func (s *storage) format(r *http.Request) (any, error) {
	var in struct {
		Disk, ID, Confirm, Fs, Label string
		Mount                        bool
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Confirm != in.Disk {
		return nil, bad("digite %s para confirmar", in.Disk)
	}
	cmd, err := mkfsCmd(in.Fs, in.Label, "")
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath(cmd[0]); err != nil {
		return nil, bad("falta o programa %s neste servidor", cmd[0])
	}
	if _, err := exec.LookPath("parted"); err != nil {
		return nil, bad("falta o programa parted neste servidor")
	}
	if !s.mu.TryLock() {
		return nil, &httpError{409, "outra operação de disco está em andamento"}
	}
	started := false
	defer func() {
		if !started {
			s.mu.Unlock()
		}
	}()
	d, n, disks, err := s.find(in.Disk)
	if err != nil {
		return nil, err
	}
	if d != n {
		return nil, bad("só é possível formatar o disco inteiro")
	}
	// Nomes como sdb mudam de dono ao reconectar um USB, e os HDs de uma baia
	// podem ter o mesmo tamanho e o mesmo número de série.
	if d.identity() != in.ID {
		return nil, errDiskChanged
	}
	if err := s.formattable(d); err != nil {
		return nil, err
	}
	if in.Mount { // antes de apagar, e não depois
		if err := s.newDir("/mnt/"+in.Label, d); err != nil {
			return nil, err
		}
	}
	if _, why := protection(d, s.dockerRoot(), mountedByUUID(disks)); why != "" {
		return nil, &httpError{403, "disco protegido: " + why}
	}
	if d.RO {
		return nil, bad("o disco está protegido contra gravação")
	}
	release := holdAutomount(d.Name)
	defer func() {
		if !started {
			release()
		}
	}()
	if err := s.unmountAll(d); err != nil {
		return nil, err
	}
	if err := exclusive(d.Path); err != nil {
		return nil, err
	}
	started = true
	return s.jobs.start("Formatar "+d.Name, func(j *job) error {
		defer s.mu.Unlock()
		defer release()
		return s.doFormat(j, d, in.Fs, in.Label, in.Mount)
	}), nil
}

func (s *storage) doFormat(j *job, d *blk, fs, label string, mount bool) error {
	// Discos apagados não voltam: tira as montagens automáticas do painel.
	var uuids []string
	var parts []string
	d.walk(func(n *blk) {
		if u := str(n.UUID); u != "" {
			uuids = append(uuids, u)
		}
		if n != d {
			parts = append(parts, n.Path)
		}
	})
	if err := s.editFstab(func(t string) string {
		for _, u := range uuids {
			t = fstabRemove(t, u)
		}
		return t
	}); err != nil {
		return err
	}
	at := attachment(d.Name)
	for _, p := range append(parts, d.Path) {
		if err := j.run("wipefs", "-a", p); err != nil {
			return err
		}
	}
	kind := "ext4"
	if fs != "ext4" {
		kind = "ntfs" // tipo "dados Microsoft", que o Windows reconhece
	}
	if err := j.run("parted", "-s", "-a", "optimal", d.Path, "mklabel", "gpt", "mkpart", "dados", kind, "1MiB", "100%"); err != nil {
		return err
	}
	_, _ = command("partprobe", d.Path)
	_, _ = command("udevadm", "settle", "--timeout=10")
	var part *blk
	for range 20 {
		if nd, _, _, err := s.find(d.Name); err == nil && attachment(d.Name) == at && len(nd.Children) == 1 {
			if _, err := os.Stat(nd.Children[0].Path); err == nil {
				part = nd.Children[0]
				break
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	if part == nil {
		return errors.New("a partição nova não apareceu; reconecte o disco e tente de novo")
	}
	cmd, err := mkfsCmd(fs, label, part.Path)
	if err != nil {
		return err
	}
	if err := j.run(cmd[0], cmd[1:]...); err != nil {
		return err
	}
	_, _ = command("udevadm", "settle", "--timeout=10")
	if !mount {
		j.logf("Pronto.")
		return nil
	}
	for range 20 {
		if _, n, _, err := s.find(part.Name); err == nil && attachment(d.Name) == at && str(n.UUID) != "" && str(n.Fstype) == fs {
			dir := "/mnt/" + label
			if len(n.mounts()) > 0 {
				j.logf("O sistema já montou o disco em %s", n.mounts()[0])
				return nil
			}
			if err := s.mountAt(n, dir, true); err != nil {
				return fmt.Errorf("o disco foi formatado, mas %w", err)
			}
			j.logf("Montado em %s", dir)
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("o disco foi formatado, mas o sistema ainda não o reconheceu; atualize a tela e monte manualmente")
}

// ---- saúde (SMART) ----

type smartView struct {
	Supported bool   `json:"supported"`
	Passed    bool   `json:"passed"`
	Temp      int    `json:"temp"`
	Hours     int    `json:"hours"`
	Realloc   int64  `json:"realloc"`
	Pending   int64  `json:"pending"`
	WearUsed  int    `json:"wear"`
	Message   string `json:"message"`
	Serial    string `json:"serial"` // do próprio HD; o que a baia informa pode ser o dela
	Model     string `json:"model"`
}

func parseSmart(b []byte) smartView {
	var v struct {
		Status *struct{ Passed bool } `json:"smart_status"`
		Serial string                 `json:"serial_number"`
		Model  string                 `json:"model_name"`
		Temp   struct{ Current int }  `json:"temperature"`
		Power  struct{ Hours int }    `json:"power_on_time"`
		Attrs  struct {
			Table []struct {
				ID  int
				Raw struct{ Value int64 }
			}
		} `json:"ata_smart_attributes"`
		Nvme struct {
			Used int `json:"percentage_used"`
		} `json:"nvme_smart_health_information_log"`
	}
	if json.Unmarshal(b, &v) != nil || v.Status == nil {
		return smartView{Message: "Este disco não informa dados de saúde. Isso é comum em pen drives e em alguns adaptadores USB."}
	}
	out := smartView{Supported: true, Passed: v.Status.Passed, Temp: v.Temp.Current, Hours: v.Power.Hours, WearUsed: v.Nvme.Used, Serial: v.Serial, Model: v.Model}
	for _, a := range v.Attrs.Table {
		switch a.ID {
		case 5:
			out.Realloc = a.Raw.Value
		case 197:
			out.Pending = a.Raw.Value
		}
	}
	return out
}

func (s *storage) smart(r *http.Request) (any, error) {
	d, n, _, err := s.find(r.PathValue("disk"))
	if err != nil {
		return nil, err
	}
	if d != n {
		return nil, bad("escolha o disco inteiro")
	}
	if _, err := exec.LookPath("smartctl"); err != nil {
		return smartView{Message: "Instale o pacote smartmontools para ver a saúde do disco."}, nil
	}
	v, _ := readSmart(d, false)
	return v, nil
}
