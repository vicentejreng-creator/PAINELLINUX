package main

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Um disco com defeito, cabo ruim ou pouca energia pode aparecer para o Linux sem
// responder à leitura. O kernel então não mostra partições nem formato, igual a um
// disco novo. Por isso, antes de tratar um disco como vazio, o painel tenta lê-lo.

type contentState string

const (
	contentKnown    contentState = ""         // tem formato ou partições reconhecidos
	contentBlank    contentState = "blank"    // lido, e o começo está zerado
	contentUnknown  contentState = "unknown"  // lido, e tem algo que o sistema não reconhece
	contentChecking contentState = "checking" // a leitura ainda não terminou
	contentMute     contentState = "mute"     // não responde à leitura
)

const (
	probeWait  = 15 * time.Second // um HD parado leva alguns segundos para acordar
	probeAgain = 3 * time.Minute
)

type probe struct {
	start, end time.Time // end vazio: ainda lendo
	state      contentState
}

func (p *probe) view(now time.Time) contentState {
	switch {
	case !p.end.IsZero():
		return p.state
	case now.Sub(p.start) > probeWait:
		return contentMute
	}
	return contentChecking
}

// readStart lê o começo do disco. Pode ficar presa por minutos em um disco ruim.
func readStart(dev string) contentState {
	f, err := os.OpenFile(dev, os.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return contentMute
	}
	defer f.Close()
	buf := make([]byte, 64<<10)
	n, err := io.ReadFull(f, buf)
	if n == 0 || err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return contentMute
	}
	if len(bytes.Trim(buf[:n], "\x00")) == 0 {
		return contentBlank
	}
	return contentUnknown
}

// content diz se dá para confiar que um disco sem formato está mesmo vazio.
// Nunca espera pela leitura, para um disco ruim não travar a tela.
func (s *storage) content(d *blk) contentState {
	var worst contentState
	rank := []contentState{contentKnown, contentBlank, contentUnknown, contentChecking, contentMute}
	d.walk(func(n *blk) {
		if len(n.Children) > 0 || str(n.Fstype) != "" || len(n.mounts()) > 0 {
			return
		}
		if st := s.probeNode(d, n); slices.Index(rank, st) > slices.Index(rank, worst) {
			worst = st
		}
	})
	return worst
}

func (s *storage) probeNode(d, n *blk) contentState {
	key, now := attachment(d.Name)+"|"+n.Name, time.Now()
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	p := s.probes[key]
	if p != nil && (p.end.IsZero() || p.state != contentMute || now.Sub(p.end) < probeAgain) {
		return p.view(now)
	}
	if s.probes == nil {
		s.probes = map[string]*probe{}
	}
	again := p != nil
	p = &probe{start: now}
	s.probes[key] = p
	if again {
		p.start = now.Add(-2 * probeWait) // continua como mudo até provar o contrário
	}
	go func() {
		st := readStart(n.Path)
		s.probeMu.Lock()
		p.state, p.end = st, time.Now()
		s.probeMu.Unlock()
		switch {
		case st == contentMute:
			log.Printf("discos: %s aparece, mas não responde à leitura", n.Name)
		case st == contentUnknown && n == d:
			// Talvez só não respondesse quando o kernel procurou as partições.
			_, _ = command("blockdev", "--rereadpt", n.Path)
			_, _ = command("udevadm", "trigger", "--action=change", "--subsystem-match=block", "--sysname-match="+n.Name+"*")
		}
	}()
	return p.view(now)
}

// probeReset faz os discos mudos serem lidos de novo na próxima consulta.
func (s *storage) probeReset() {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	for k, p := range s.probes {
		if !p.end.IsZero() {
			delete(s.probes, k)
		}
	}
}

// formattable recusa formatar um disco que não foi possível ler.
func (s *storage) formattable(d *blk) error {
	switch s.content(d) {
	case contentMute:
		return &httpError{409, "este disco não responde à leitura e pode ter arquivos; confira o cabo e a energia antes de formatar"}
	case contentChecking:
		return &httpError{409, "o painel ainda está lendo este disco; espere alguns segundos e tente de novo"}
	}
	return nil
}

// mute lista os discos que aparecem, mas não respondem.
func (s *storage) mute() (names []string, err error) {
	disks, err := s.scan()
	if err != nil {
		return nil, err
	}
	for _, d := range disks {
		if system, _ := protection(d, "", nil); !system && s.content(d) == contentMute {
			names = append(names, diskName(d))
		}
	}
	return
}

const muteKey = "mute"

func judgeMute(names []string, gone []absentDisk) (f findings) {
	if len(names) == 0 {
		return findings{ok: []string{muteKey}}
	}
	p := problem{Key: muteKey, Level: len(names), Title: "Disco não responde", Done: "O disco que não respondia voltou ou foi retirado.",
		Text: strings.Join(names, ", ") + " aparece no servidor, mas não responde à leitura. Não formate: os arquivos podem estar intactos. Confira o cabo, a energia e a porta USB."}
	if len(names) > 1 {
		p.Title, p.Done = "Discos não respondem", "Os discos que não respondiam voltaram ou foram retirados."
		p.Text = strings.Replace(strings.Replace(p.Text, " aparece no servidor, mas não responde ", " aparecem no servidor, mas não respondem ", 1), "Não formate:", "Não os formate:", 1)
	}
	var dirs []string
	for _, g := range gone {
		dirs = append(dirs, g.Dir)
	}
	if len(dirs) > 0 {
		p.Text += " Pastas sem disco agora: " + strings.Join(dirs, ", ") + "."
	}
	f.bad = []problem{p}
	return
}
