package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

type docker struct {
	socket string
	hc     *http.Client
}

func newDocker(socket string) *docker {
	return &docker{socket: socket, hc: &http.Client{
		Timeout: 90 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
		}},
	}}
}

// call fala com a API do Docker. O caminho sem versão usa a versão do próprio
// servidor, o que funciona tanto em Docker antigo quanto novo.
func (d *docker) call(method, path string, q url.Values, out any) error {
	u := "http://docker" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		return err
	}
	res, err := d.hc.Do(req)
	if err != nil {
		return &httpError{503, "não consegui falar com o Docker; ele está instalado e rodando?"}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 400 {
		var m struct{ Message string }
		_ = json.Unmarshal(body, &m)
		if m.Message == "" {
			m.Message = res.Status
		}
		code := res.StatusCode
		if code >= 500 {
			code = 502
		}
		return &httpError{code, "Docker: " + m.Message}
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = body
		return nil
	}
	if out != nil && len(body) > 0 {
		return json.Unmarshal(body, out)
	}
	return nil
}

var (
	reID    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)
	reImage = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@-]{0,400}$`)
)

func pathID(r *http.Request, key string) (string, error) {
	id := r.PathValue(key)
	if !reID.MatchString(id) {
		return "", bad("identificador inválido")
	}
	return id, nil
}

func (d *docker) info(*http.Request) (any, error) {
	var v struct {
		ServerVersion, DockerRootDir                             string
		Containers, ContainersRunning, ContainersStopped, Images int
	}
	if err := d.call("GET", "/info", nil, &v); err != nil {
		return nil, err
	}
	compose, err := command("docker", "compose", "version", "--short")
	if err != nil {
		compose = ""
	}
	return map[string]any{"version": v.ServerVersion, "root": v.DockerRootDir, "compose": compose,
		"containers": v.Containers, "running": v.ContainersRunning, "stopped": v.ContainersStopped, "images": v.Images}, nil
}

type container struct {
	ID      string `json:"Id"`
	Names   []string
	Image   string
	ImageID string
	State   string
	Status  string
	Created int64
	Ports   []struct {
		IP          string
		PrivatePort int
		PublicPort  int
		Type        string
	}
	Labels map[string]string
	Mounts []struct{ Type, Name, Source, Destination string }
}

func (c container) name() string {
	if len(c.Names) == 0 {
		return c.ID[:12]
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

func (d *docker) ps(all bool) ([]container, error) {
	q := url.Values{}
	if all {
		q.Set("all", "1")
	}
	cs := []container{}
	err := d.call("GET", "/containers/json", q, &cs)
	return cs, err
}

func (d *docker) containers(*http.Request) (any, error) {
	cs, err := d.ps(true)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, c := range cs {
		ports, seen := []map[string]any{}, map[string]bool{}
		for _, p := range c.Ports {
			k := fmt.Sprintf("%s %d:%d", p.Type, p.PublicPort, p.PrivatePort)
			if p.PublicPort == 0 || seen[k] {
				continue
			}
			seen[k] = true
			ports = append(ports, map[string]any{"public": p.PublicPort, "private": p.PrivatePort, "type": p.Type, "ip": p.IP})
		}
		vols := []string{}
		for _, m := range c.Mounts {
			if m.Type == "volume" {
				vols = append(vols, m.Name)
			}
		}
		out = append(out, map[string]any{"id": c.ID, "name": c.name(), "image": c.Image, "imageId": c.ImageID,
			"state": c.State, "status": c.Status, "created": c.Created, "ports": ports, "volumes": vols,
			"project": c.Labels["com.docker.compose.project"]})
	}
	return out, nil
}

func (d *docker) stats(*http.Request) (any, error) {
	cs, err := d.ps(false)
	if err != nil {
		return nil, err
	}
	type cpu struct {
		CPUUsage struct {
			Total uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		System uint64 `json:"system_cpu_usage"`
		Online uint64 `json:"online_cpus"`
	}
	type result struct {
		CPU float64 `json:"cpu"`
		Mem uint64  `json:"mem"`
	}
	out := map[string]result{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, c := range cs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var v struct {
				CPU cpu `json:"cpu_stats"`
				Pre cpu `json:"precpu_stats"`
				Mem struct {
					Usage uint64
					Stats map[string]uint64
				} `json:"memory_stats"`
			}
			if d.call("GET", "/containers/"+c.ID+"/stats", url.Values{"stream": {"false"}}, &v) != nil {
				return
			}
			var res result
			if v.CPU.System > v.Pre.System && v.CPU.CPUUsage.Total >= v.Pre.CPUUsage.Total {
				res.CPU = float64(v.CPU.CPUUsage.Total-v.Pre.CPUUsage.Total) / float64(v.CPU.System-v.Pre.System) * float64(v.CPU.Online) * 100
			}
			// Mesmo cálculo do "docker stats": desconta o cache de arquivos.
			res.Mem = v.Mem.Usage
			cache := v.Mem.Stats["inactive_file"]
			if t, ok := v.Mem.Stats["total_inactive_file"]; ok {
				cache = t
			}
			if cache < res.Mem {
				res.Mem -= cache
			}
			mu.Lock()
			out[c.ID] = res
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out, nil
}

func (d *docker) logs(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	var info struct{ Config struct{ Tty bool } }
	if err := d.call("GET", "/containers/"+id+"/json", nil, &info); err != nil {
		return nil, err
	}
	var raw []byte
	if err := d.call("GET", "/containers/"+id+"/logs", url.Values{"stdout": {"1"}, "stderr": {"1"}, "tail": {"500"}}, &raw); err != nil {
		return nil, err
	}
	if !info.Config.Tty {
		raw = demux(raw)
	}
	return map[string]string{"logs": string(raw)}, nil
}

// demux remove o cabeçalho de 8 bytes que o Docker põe em cada trecho de log.
func demux(b []byte) []byte {
	var out []byte
	for len(b) >= 8 {
		n := int(binary.BigEndian.Uint32(b[4:8]))
		b = b[8:]
		if n > len(b) {
			n = len(b)
		}
		out = append(out, b[:n]...)
		b = b[n:]
	}
	return out
}

func (d *docker) containerAction(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	switch a := r.PathValue("action"); a {
	case "start", "stop", "restart":
		return nil, d.call("POST", "/containers/"+id+"/"+a, nil, nil)
	}
	return nil, bad("ação desconhecida")
}

func (d *docker) removeContainer(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	// Sem v=1: os volumes (dados) nunca são apagados junto.
	return nil, d.call("DELETE", "/containers/"+id, url.Values{"force": {"1"}}, nil)
}

func (d *docker) images(*http.Request) (any, error) {
	var imgs []struct {
		ID          string `json:"Id"`
		RepoTags    []string
		RepoDigests []string
		Size        int64
		Created     int64
	}
	if err := d.call("GET", "/images/json", nil, &imgs); err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, i := range imgs {
		tags := []string{}
		for _, t := range i.RepoTags {
			if t != "<none>:<none>" {
				tags = append(tags, t)
			}
		}
		out = append(out, map[string]any{"id": i.ID, "tags": tags, "digests": i.RepoDigests, "size": i.Size, "created": i.Created})
	}
	return out, nil
}

func (d *docker) removeImage(r *http.Request) (any, error) {
	ref := r.URL.Query().Get("ref")
	if !reImage.MatchString(ref) || strings.Contains(ref, "..") {
		return nil, bad("imagem inválida")
	}
	return nil, d.call("DELETE", "/images/"+ref, nil, nil)
}

func (d *docker) pruneImages(*http.Request) (any, error) {
	var v struct{ SpaceReclaimed int64 }
	err := d.call("POST", "/images/prune", url.Values{"filters": {`{"dangling":["false"]}`}}, &v)
	return map[string]int64{"reclaimed": v.SpaceReclaimed}, err
}

func (d *docker) volumes(*http.Request) (any, error) {
	var v struct {
		Volumes []struct {
			Name, Driver, Mountpoint, CreatedAt string
			Labels                              map[string]string
		}
	}
	if err := d.call("GET", "/volumes", nil, &v); err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, x := range v.Volumes {
		out = append(out, map[string]any{"name": x.Name, "driver": x.Driver, "path": x.Mountpoint, "created": x.CreatedAt,
			"project": x.Labels["com.docker.compose.project"]})
	}
	return out, nil
}

func (d *docker) removeVolume(r *http.Request) (any, error) {
	name, err := pathID(r, "name")
	if err != nil {
		return nil, err
	}
	return nil, d.call("DELETE", "/volumes/"+name, nil, nil)
}

func (s *server) pullImage(r *http.Request) (any, error) {
	var in struct{ Image string }
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	in.Image = strings.TrimSpace(in.Image)
	if !reImage.MatchString(in.Image) {
		return nil, bad("nome de imagem inválido")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, bad("o Docker não está instalado")
	}
	return s.jobs.start("Baixar "+in.Image, func(j *job) error { return j.run("docker", "pull", in.Image) }), nil
}
