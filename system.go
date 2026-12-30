package main

import (
	"bufio"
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
	Hostname string    `json:"hostname"`
	OS       string    `json:"os"`
	Kernel   string    `json:"kernel"`
	Arch     string    `json:"arch"`
	IPs      []string  `json:"ips"`
	Cores    int       `json:"cores"`
	CPU      float64   `json:"cpu"`
	CPUHist  []float64 `json:"cpuHist"`
	Load     string    `json:"load"`
	MemTotal uint64    `json:"memTotal"`
	MemUsed  uint64    `json:"memUsed"`
	Uptime   uint64    `json:"uptime"`
	Temp     float64   `json:"temp"`
	RxRate   float64   `json:"rxRate"`
	TxRate   float64   `json:"txRate"`
	DiskSize uint64    `json:"diskTotal"`
	DiskUsed uint64    `json:"diskUsed"`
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
	go s.loop()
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

func (s *system) loop() {
	const step = 3 * time.Second
	idle0, total0 := cpuTimes()
	rx0, tx0 := netBytes()
	last := time.Now()
	for {
		time.Sleep(step)
		idle, total := cpuTimes()
		rx, tx := netBytes()
		secs := time.Since(last).Seconds()
		last = time.Now()
		mt, mu := memory()
		up, _ := strconv.ParseFloat(first(readLine("/proc/uptime")), 64)
		host, _ := os.Hostname()
		dt, du, _ := usage("/")
		load := strings.Fields(readLine("/proc/loadavg"))

		s.mu.Lock()
		i := &s.info
		if total > total0 && idle >= idle0 {
			i.CPU = 100 * (1 - float64(idle-idle0)/float64(total-total0))
		}
		i.CPUHist = append(i.CPUHist, i.CPU)
		if len(i.CPUHist) > 60 {
			i.CPUHist = append([]float64(nil), i.CPUHist[len(i.CPUHist)-60:]...)
		}
		i.RxRate, i.TxRate = rate(rx, rx0, secs), rate(tx, tx0, secs)
		i.MemTotal, i.MemUsed, i.Uptime, i.Hostname = mt, mu, uint64(up), host
		i.DiskSize, i.DiskUsed, i.Temp, i.IPs = dt, du, temperature(), localIPs()
		if len(load) >= 3 {
			i.Load = strings.Join(load[:3], "  ")
		}
		s.mu.Unlock()
		idle0, total0, rx0, tx0 = idle, total, rx, tx
	}
}

func (s *system) snapshot() sysInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.info
	i.CPUHist = append([]float64{}, i.CPUHist...)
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

func cpuTimes() (idle, total uint64) {
	b, _ := os.ReadFile("/proc/stat")
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	// guest e guest_nice já estão somados em user e nice.
	for i := 1; i < len(f) && i <= 8; i++ {
		v, _ := strconv.ParseUint(f[i], 10, 64)
		total += v
		if i == 4 || i == 5 {
			idle += v
		}
	}
	return
}

func memory() (total, used uint64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return
	}
	defer f.Close()
	var avail uint64
	for sc := bufio.NewScanner(f); sc.Scan(); {
		p := strings.Fields(sc.Text())
		if len(p) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(p[1], 10, 64)
		switch p[0] {
		case "MemTotal:":
			total = v * 1024
		case "MemAvailable:":
			avail = v * 1024
		}
	}
	return total, total - min(avail, total)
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
