package main

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Histórico do dashboard: uma amostra a cada 3 segundos, 15 minutos no total.
const (
	sampleEvery = 3 * time.Second
	histLen     = 300
)

// history guarda as séries em colunas, da amostra mais antiga para a mais nova.
type history struct {
	Time  []int64   `json:"t"` // milissegundos desde 1970
	CPU   []float64 `json:"cpu"`
	Mem   []float64 `json:"mem"`
	Rx    []float64 `json:"rx"`
	Tx    []float64 `json:"tx"`
	Read  []float64 `json:"read"`
	Write []float64 `json:"write"`
}

func push[T any](s []T, v T) []T {
	if len(s) >= histLen {
		s = s[len(s)-histLen+1:]
	}
	return append(s, v)
}

func (h *history) add(now time.Time, i *sysInfo) {
	h.Time = push(h.Time, now.UnixMilli())
	h.CPU = push(h.CPU, round1(i.CPU))
	h.Mem = push(h.Mem, round1(percent(i.MemUsed, i.MemTotal)))
	h.Rx = push(h.Rx, math.Round(i.RxRate))
	h.Tx = push(h.Tx, math.Round(i.TxRate))
	h.Read = push(h.Read, math.Round(i.ReadRate))
	h.Write = push(h.Write, math.Round(i.WriteRate))
}

func (h history) clone() history {
	return history{Time: append([]int64{}, h.Time...), CPU: append([]float64{}, h.CPU...), Mem: append([]float64{}, h.Mem...),
		Rx: append([]float64{}, h.Rx...), Tx: append([]float64{}, h.Tx...),
		Read: append([]float64{}, h.Read...), Write: append([]float64{}, h.Write...)}
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func percent(a, b uint64) float64 {
	if b == 0 {
		return 0
	}
	return 100 * float64(a) / float64(b)
}

type cpuTime struct{ idle, total uint64 }

// busy é a porcentagem de uso entre duas leituras.
func (t cpuTime) busy(before cpuTime) float64 {
	if t.total <= before.total || t.idle < before.idle {
		return 0
	}
	return max(0, 100*(1-float64(t.idle-before.idle)/float64(t.total-before.total)))
}

// parseCPU lê o /proc/stat: o total e cada núcleo, pelo nome (cpu0, cpu1...).
func parseCPU(stat string) (all cpuTime, names []string, cores map[string]cpuTime) {
	cores = map[string]cpuTime{}
	for _, l := range strings.Split(stat, "\n") {
		f := strings.Fields(l)
		if len(f) < 5 || !strings.HasPrefix(f[0], "cpu") {
			continue
		}
		var t cpuTime
		// guest e guest_nice já estão somados em user e nice.
		for i := 1; i < len(f) && i <= 8; i++ {
			v, _ := strconv.ParseUint(f[i], 10, 64)
			t.total += v
			if i == 4 || i == 5 {
				t.idle += v
			}
		}
		if f[0] == "cpu" {
			all = t
		} else {
			names = append(names, f[0])
			cores[f[0]] = t
		}
	}
	return
}

type memInfo struct{ total, used, cache, swapTotal, swapUsed uint64 }

func parseMem(meminfo string) (m memInfo) {
	v := map[string]uint64{}
	for _, l := range strings.Split(meminfo, "\n") {
		if p := strings.Fields(l); len(p) >= 2 {
			n, _ := strconv.ParseUint(p[1], 10, 64)
			v[p[0]] = n * 1024
		}
	}
	m.total = v["MemTotal:"]
	avail := min(v["MemAvailable:"], m.total)
	m.used = m.total - avail
	// Cache que o Linux devolve quando algum programa precisa de memória.
	m.cache = avail - min(v["MemFree:"], avail)
	m.swapTotal = v["SwapTotal:"]
	m.swapUsed = m.swapTotal - min(v["SwapFree:"], m.swapTotal)
	return
}

// parseDiskstats soma os bytes lidos e gravados dos discos aceitos por real.
// Partições, LVM e RAID ficam de fora para não contar a mesma gravação duas vezes.
func parseDiskstats(stats string, real func(string) bool) (read, written uint64) {
	for _, l := range strings.Split(stats, "\n") {
		f := strings.Fields(l)
		if len(f) < 10 || !real(f[2]) {
			continue
		}
		r, _ := strconv.ParseUint(f[5], 10, 64)
		w, _ := strconv.ParseUint(f[9], 10, 64)
		read, written = read+r*512, written+w*512 // o setor aqui é sempre de 512 bytes
	}
	return
}

func realDisk(name string) bool {
	_, err := os.Stat(filepath.Join("/sys/block", strings.ReplaceAll(name, "/", "!"), "device"))
	return err == nil
}

func cpuModel() string {
	b, _ := os.ReadFile("/proc/cpuinfo")
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.Join(strings.Fields(v), " ")
		}
	}
	// Em placas ARM, como o Raspberry Pi, só existe o nome da placa.
	return strings.Trim(readLine("/proc/device-tree/model"), "\x00 ")
}
