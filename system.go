package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type sysInfo struct {
	Hostname  string    `json:"hostname"`
	OS        string    `json:"os"`
	Kernel    string    `json:"kernel"`
	Arch      string    `json:"arch"`
	IPs       []string  `json:"ips"`
	Cores     int       `json:"cores"`
	CPUModel  string    `json:"cpuModel"`
	CPU       float64   `json:"cpu"`
	CPUCores  []float64 `json:"cpuCores"`
	Load      []float64 `json:"load"` // 1, 5 e 15 minutos
	MemTotal  uint64    `json:"memTotal"`
	MemUsed   uint64    `json:"memUsed"`
	MemCache  uint64    `json:"memCache"`
	SwapTotal uint64    `json:"swapTotal"`
	SwapUsed  uint64    `json:"swapUsed"`
	Uptime    uint64    `json:"uptime"`
	Temp      float64   `json:"temp"`
	RxRate    float64   `json:"rxRate"`
	TxRate    float64   `json:"txRate"`
	ReadRate  float64   `json:"readRate"`
	WriteRate float64   `json:"writeRate"`
	DiskSize  uint64    `json:"diskTotal"`
	DiskUsed  uint64    `json:"diskUsed"`
	DiskFree  uint64    `json:"diskFree"`
	Hist      history   `json:"hist"`
}

type system struct {
	mu   sync.Mutex
	info sysInfo
}

func newSystem() *system {
	s := &system{}
	s.info.OS = osName()
	s.info.Arch = runtime.GOARCH
	s.info.Cores = runtime.NumCPU()
	s.info.Kernel = readLine("/proc/sys/kernel/osrelease")
	s.info.CPUModel = cpuModel()
	c := readCounters()
	s.sample(c, c) // a tela já abre com memória e disco, antes da primeira medição
	go s.loop(c)
	return s
}

func readLine(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func osName() string {
	b, _ := os.ReadFile("/etc/os-release")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return "Linux"
}

// counters são os contadores acumulados; a diferença entre duas leituras dá o uso.
type counters struct {
	at          time.Time
	cpu         cpuTime
	names       []string
	cores       map[string]cpuTime
	rx, tx      uint64
	read, wrote uint64
}

func readCounters() (c counters) {
	c.at = time.Now()
	stat, _ := os.ReadFile("/proc/stat")
	c.cpu, c.names, c.cores = parseCPU(string(stat))
	c.rx, c.tx = netBytes()
	ds, _ := os.ReadFile("/proc/diskstats")
	c.read, c.wrote = parseDiskstats(string(ds), realDisk)
	return
}

func (s *system) loop(last counters) {
	for {
		time.Sleep(sampleEvery)
		c := readCounters()
		s.sample(last, c)
		last = c
	}
}

func (s *system) sample(last, c counters) {
	secs := c.at.Sub(last.at).Seconds()
	mi, _ := os.ReadFile("/proc/meminfo")
	m := parseMem(string(mi))
	up, _ := strconv.ParseFloat(first(readLine("/proc/uptime")), 64)
	host, _ := os.Hostname()
	dt, du, df := usage("/")
	temp, ips := temperature(), localIPs()
	load := []float64{}
	for _, f := range strings.Fields(readLine("/proc/loadavg")) {
		if v, err := strconv.ParseFloat(f, 64); err == nil && len(load) < 3 {
			load = append(load, v)
		}
	}
	cores := make([]float64, 0, len(c.names))
	for _, n := range c.names {
		var v float64
		if before, ok := last.cores[n]; ok { // um núcleo pode ser ligado com o painel aberto
			v = round1(c.cores[n].busy(before))
		}
		cores = append(cores, v)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	i := &s.info
	i.CPU, i.CPUCores, i.Load = c.cpu.busy(last.cpu), cores, load
	i.RxRate, i.TxRate = rate(c.rx, last.rx, secs), rate(c.tx, last.tx, secs)
	i.ReadRate, i.WriteRate = rate(c.read, last.read, secs), rate(c.wrote, last.wrote, secs)
	i.MemTotal, i.MemUsed, i.MemCache, i.SwapTotal, i.SwapUsed = m.total, m.used, m.cache, m.swapTotal, m.swapUsed
	i.Uptime, i.Hostname, i.Temp, i.IPs = uint64(up), host, temp, ips
	i.DiskSize, i.DiskUsed, i.DiskFree = dt, du, df
	if secs > 0 {
		i.Hist.add(c.at, i)
	}
}

func (s *system) snapshot() sysInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.info
	i.Hist = i.Hist.clone()
	return i
}

func rate(now, before uint64, secs float64) float64 {
	if now < before || secs <= 0 {
		return 0
	}
	return float64(now-before) / secs
}

func first(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

func virtualIface(n string) bool {
	for _, p := range []string{"lo", "docker", "br-", "veth", "virbr"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

func netBytes() (rx, tx uint64) {
	b, _ := os.ReadFile("/proc/net/dev")
	for _, l := range strings.Split(string(b), "\n") {
		name, rest, ok := strings.Cut(strings.TrimSpace(l), ":")
		f := strings.Fields(rest)
		if !ok || virtualIface(name) || len(f) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(f[0], 10, 64)
		t, _ := strconv.ParseUint(f[8], 10, 64)
		rx, tx = rx+r, tx+t
	}
	return
}

func localIPs() []string {
	out := []string{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if virtualIface(i.Name) || i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				out = append(out, n.IP.String())
			}
		}
	}
	return out
}

func temperature() float64 {
	var best float64
	files, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	hw, _ := filepath.Glob("/sys/class/hwmon/hwmon*/temp1_input")
	for _, f := range append(files, hw...) {
		v, _ := strconv.ParseFloat(readLine(f), 64)
		if v /= 1000; v > best && v < 130 {
			best = v
		}
	}
	return best
}

func usage(path string) (total, used, free uint64) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return
	}
	bs := uint64(st.Bsize)
	return st.Blocks * bs, (st.Blocks - st.Bfree) * bs, st.Bavail * bs
}
