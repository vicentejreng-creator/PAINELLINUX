package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// power desliga e reinicia o servidor. O horário marcado fica com o systemd, e
// não com o painel: continua valendo se o painel reiniciar, e o comando
// "shutdown -c" do terminal também cancela.
type power struct {
	jobs    *jobs
	updates *updates
	file    string        // agendamento, mantido pelo systemd
	wait    time.Duration // tempo para a resposta chegar ao navegador
}

func newPower(js *jobs, u *updates) *power {
	return &power{jobs: js, updates: u, file: "/run/systemd/shutdown/scheduled", wait: 2 * time.Second}
}

const maxDelay = 30 * 24 * time.Hour

var powerModes = map[string]string{"poweroff": "Desligar", "reboot": "Reiniciar"}

type schedule struct {
	Action string    `json:"action"` // poweroff ou reboot
	At     time.Time `json:"at"`
	In     int       `json:"in"` // segundos que faltam, para não depender do relógio do navegador
}

func parseSchedule(s string, now time.Time) *schedule {
	var x schedule
	for l := range strings.Lines(s) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		switch k {
		case "USEC":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				x.At = time.UnixMicro(n)
			}
		case "MODE":
			x.Action = v
		}
	}
	if powerModes[x.Action] == "" || x.At.IsZero() {
		return nil
	}
	x.In = max(0, int(x.At.Sub(now).Seconds()))
	return &x
}

func (p *power) scheduled() *schedule {
	b, err := os.ReadFile(p.file)
	if err != nil {
		return nil
	}
	return parseSchedule(string(b), time.Now())
}

func (p *power) state(*http.Request) (any, error) {
	return map[string]any{"schedule": p.scheduled(), "running": p.jobs.running(), "updating": p.updates.task().State == "running"}, nil
}

func logind(method string, args ...string) error {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return bad("este servidor não usa o systemd; desligue pelo terminal")
	}
	_, err := command("busctl", append([]string{"call", "org.freedesktop.login1", "/org/freedesktop/login1", "org.freedesktop.login1.Manager", method}, args...)...)
	return err
}

// set desliga ou reinicia: agora, ou daqui a In segundos.
func (p *power) set(r *http.Request) (any, error) {
	var in struct {
		Action string
		In     int64
		Force  bool // a pessoa viu que há tarefas em andamento e quer assim mesmo
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if powerModes[in.Action] == "" {
		return nil, bad("ação desconhecida")
	}
	if in.In < 0 || in.In > int64(maxDelay/time.Second) {
		return nil, bad("escolha um horário nos próximos 30 dias")
	}
	if in.In > 0 {
		at := time.Now().Add(time.Duration(in.In) * time.Second)
		if err := logind("ScheduleShutdown", "st", in.Action, strconv.FormatInt(at.UnixMicro(), 10)); err != nil {
			return nil, fmt.Errorf("não consegui marcar o horário: %w", err)
		}
		log.Printf("%s marcado para %s", powerModes[in.Action], at.Format("02/01/2006 15:04"))
		return map[string]any{"schedule": p.scheduled()}, nil
	}
	if p.updates.task().State == "running" {
		return nil, &httpError{409, "há uma atualização em andamento. Espere ela terminar: desligar agora pode deixar o sistema sem ligar"}
	}
	if busy := p.jobs.running(); len(busy) > 0 && !in.Force {
		return nil, &httpError{409, "há tarefas em andamento: " + strings.Join(busy, ", ")}
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return nil, bad("este servidor não usa o systemd; desligue pelo terminal")
	}
	time.AfterFunc(p.wait, func() {
		if _, err := command("systemctl", in.Action); err != nil {
			log.Printf("%s: %v", in.Action, err)
		}
	})
	return nil, nil
}

func (p *power) cancel(*http.Request) (any, error) {
	if p.scheduled() == nil {
		return nil, nil
	}
	if err := logind("CancelScheduledShutdown"); err != nil {
		return nil, fmt.Errorf("não consegui cancelar: %w", err)
	}
	return nil, nil
}
