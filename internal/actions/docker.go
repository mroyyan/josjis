package actions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"josjis/internal/validate"
)

const (
	dockerBin     = "/usr/bin/docker"
	dockerLabel   = "josjis=1"
	maxContainers = 40
	maxDockerEnv  = 20
	dockerTimeout = 8 * time.Minute
)

var (
	dockerNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,39}$`)
	dockerImageRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,60}(/[a-z0-9][a-z0-9._-]{0,60}){0,4}(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?(@sha256:[0-9a-f]{64})?$`)
)

// dockerImageHasHost reports whether an image name starts with a registry host
// other than Docker Hub. Docker reads the first part as a host when it has a
// dot, a colon, or is "localhost"; names the panel's own apps pin by digest
// (n8n, from docker.io) never come through docker.run.
func dockerImageHasHost(image string) bool {
	first, _, ok := strings.Cut(image, "/")
	if !ok {
		return false // nginx, redis:7: Docker Hub's library
	}
	if first == "docker.io" {
		return false
	}
	return first == "localhost" || strings.ContainsAny(first, ".:")
}

// dockerCaps is the whole list of capabilities a container may keep.
var dockerCaps = []string{"CHOWN", "SETUID", "SETGID", "DAC_OVERRIDE", "FOWNER", "NET_BIND_SERVICE", "KILL"}

// dockerArgs runs docker as root in a throwaway unit: the client needs the
// daemon socket, which the agent's own sandbox does not allow.
func dockerArgs(args ...string) []string {
	return append([]string{"--quiet", "--pipe", "--wait", "--collect", dockerBin}, args...)
}

func dockerInstalled(ctx context.Context, env *Env) error {
	if _, ok := installedPackages(ctx, env)["docker.io"]; !ok {
		return invalid("install Docker from Components first")
	}
	return nil
}

// Container is what the panel shows.
type Container struct {
	Name   string `json:"name"`
	Image  string `json:"image"`
	State  string `json:"state"`
	Status string `json:"status"`
	Ports  string `json:"ports"`
}

// listContainers returns only containers this panel created.
func listContainers(ctx context.Context, env *Env) ([]Container, error) {
	out, err := env.Run.Run(ctx, systemdRun, dockerArgs("ps", "-a", "--no-trunc", "--filter", "label="+dockerLabel, "--format", "{{json .}}")...)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "Docker did not answer; is the service running?"}
	}
	var res []Container
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		var r struct{ Names, Image, State, Status, Ports string }
		if json.Unmarshal(sc.Bytes(), &r) != nil || !dockerNameRe.MatchString(r.Names) {
			continue
		}
		res = append(res, Container{Name: r.Names, Image: r.Image, State: r.State, Status: r.Status, Ports: r.Ports})
		if len(res) >= 200 {
			break
		}
	}
	if res == nil {
		res = []Container{}
	}
	return res, nil
}

func hasContainer(list []Container, name string) bool {
	for _, c := range list {
		if c.Name == name {
			return true
		}
	}
	return false
}

type dockerParams struct {
	Name          string            `json:"name"`
	Image         string            `json:"image"`
	HostPort      int               `json:"host_port"`
	ContainerPort int               `json:"container_port"`
	MemoryMB      int               `json:"memory_mb"`
	Env           map[string]string `json:"env"`
	Op            string            `json:"op"`
	Lines         int               `json:"lines"`
}

func dockerTarget(raw json.RawMessage) string {
	var p dockerParams
	if json.Unmarshal(raw, &p) != nil || !dockerNameRe.MatchString(p.Name) {
		return "docker"
	}
	return p.Name
}

// DockerList shows the containers the panel manages.
var DockerList = &Def{
	Name: "docker.list", MinRole: RoleAdmin, Timeout: 30 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		if err := dockerInstalled(ctx, env); err != nil {
			return nil, err
		}
		list, err := listContainers(ctx, env)
		if err != nil {
			return nil, err
		}
		return map[string]any{"containers": list}, nil
	},
}

// DockerRun starts a container with fixed, conservative settings. Only the
// image, a name, one port (published on 127.0.0.1 only), a memory limit and
// environment variables are chosen by the caller: no volumes, no host
// network, no privileges, no extra flags. The environment goes through
// standard input so values never appear in a process list.
var DockerRun = &Def{
	Name: "docker.run", MinRole: RoleAdmin, Sensitive: true, Timeout: dockerTimeout, Target: dockerTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p dockerParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Op != "" || p.Lines != 0 {
			return nil, invalid("unexpected field")
		}
		if !dockerNameRe.MatchString(p.Name) {
			return nil, invalid("the name must be lower case letters, digits, - or _")
		}
		if len(p.Image) > 200 || !dockerImageRe.MatchString(p.Image) {
			return nil, invalid("the image name is not valid")
		}
		if dockerImageHasHost(p.Image) {
			return nil, invalid("only Docker Hub images are accepted (a name like nginx or acme/app); an image from another registry is not")
		}
		if p.HostPort != 0 {
			if validate.UnprivilegedPort(p.HostPort) != nil {
				return nil, invalid("the host port must be between 1024 and 65535")
			}
			if p.ContainerPort < 1 || p.ContainerPort > 65535 {
				return nil, invalid("the container port is not valid")
			}
		} else if p.ContainerPort != 0 {
			return nil, invalid("a container port needs a host port")
		}
		mem := p.MemoryMB
		if mem == 0 {
			mem = 256
		}
		if mem < 64 || mem > 8192 {
			return nil, invalid("memory must be between 64 and 8192 MB")
		}
		if len(p.Env) > maxDockerEnv {
			return nil, invalid("too many environment variables")
		}
		var envFile strings.Builder
		keys := make([]string, 0, len(p.Env))
		for k := range p.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if validate.EnvName(k) != nil || validate.EnvValue(p.Env[k]) != nil {
				return nil, invalid("an environment variable is not valid")
			}
			envFile.WriteString(k + "=" + p.Env[k] + "\n")
		}
		if err := dockerInstalled(ctx, env); err != nil {
			return nil, err
		}
		list, err := listContainers(ctx, env)
		if err != nil {
			return nil, err
		}
		if len(list) >= maxContainers {
			return nil, invalid("too many containers")
		}
		if hasContainer(list, p.Name) {
			return nil, invalid("a container with that name already exists")
		}
		args := []string{"run", "-d", "--name", p.Name, "--label", dockerLabel, "--restart", "unless-stopped",
			"--memory", fmt.Sprintf("%dm", mem), "--memory-swap", fmt.Sprintf("%dm", mem), "--cpus", "1", "--pids-limit", "256",
			"--security-opt", "no-new-privileges", "--pull", "missing"}
		// Ordinary images (nginx, redis, databases) start as root inside the
		// container and drop to their own user, which needs a few capabilities.
		// Everything else, including raw sockets, mknod and chroot, stays off.
		args = append(args, "--cap-drop", "ALL")
		for _, c := range dockerCaps {
			args = append(args, "--cap-add", c)
		}
		if p.HostPort != 0 {
			args = append(args, "-p", "127.0.0.1:"+strconv.Itoa(p.HostPort)+":"+strconv.Itoa(p.ContainerPort)+"/tcp")
		}
		if envFile.Len() > 0 {
			args = append(args, "--env-file", "/dev/stdin")
		}
		args = append(args, "--", p.Image)
		ir, ok := env.Run.(InputRunner)
		if !ok {
			return nil, &Error{Code: CodeFailed, Message: "this runner cannot pass input"}
		}
		if _, err := ir.RunInput(ctx, systemdRun, []byte(envFile.String()), dockerArgs(args...)...); err != nil {
			_, _ = env.Run.Run(ctx, systemdRun, dockerArgs("rm", "-f", "--", p.Name)...)
			return nil, &Error{Code: CodeFailed, Message: "the container could not be started; check the image name and the port"}
		}
		return map[string]any{"name": p.Name, "result": "started", "bind": "127.0.0.1"}, nil
	},
}

// DockerOp starts, stops, restarts or removes one of the panel's containers.
var DockerOp = &Def{
	Name: "docker.op", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: dockerTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p dockerParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !dockerNameRe.MatchString(p.Name) {
			return nil, invalid("the name is not valid")
		}
		verb := map[string][]string{"start": {"start"}, "stop": {"stop", "-t", "20"}, "restart": {"restart", "-t", "20"}, "remove": {"rm", "-f"}}[p.Op]
		if verb == nil || p.Image != "" || p.HostPort != 0 || p.ContainerPort != 0 || p.MemoryMB != 0 || p.Env != nil || p.Lines != 0 {
			return nil, invalid("the operation is not valid")
		}
		if err := dockerInstalled(ctx, env); err != nil {
			return nil, err
		}
		list, err := listContainers(ctx, env)
		if err != nil {
			return nil, err
		}
		if !hasContainer(list, p.Name) {
			return nil, invalid("no such container created by the panel")
		}
		if _, err := env.Run.Run(ctx, systemdRun, dockerArgs(append(verb, "--", p.Name)...)...); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the operation failed"}
		}
		return map[string]string{"name": p.Name, "result": p.Op}, nil
	},
}

// DockerLogs returns the end of a container's log.
var DockerLogs = &Def{
	Name: "docker.logs", MinRole: RoleAdmin, Timeout: 30 * time.Second, Target: dockerTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p dockerParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !dockerNameRe.MatchString(p.Name) || p.Op != "" || p.Image != "" || p.HostPort != 0 || p.ContainerPort != 0 || p.MemoryMB != 0 || p.Env != nil {
			return nil, invalid("the request is not valid")
		}
		n := p.Lines
		if n == 0 {
			n = 100
		}
		if n < 1 || n > 500 {
			return nil, invalid("lines must be between 1 and 500")
		}
		if err := dockerInstalled(ctx, env); err != nil {
			return nil, err
		}
		list, err := listContainers(ctx, env)
		if err != nil {
			return nil, err
		}
		if !hasContainer(list, p.Name) {
			return nil, invalid("no such container created by the panel")
		}
		out, err := env.Run.Run(ctx, systemdRun, dockerArgs("logs", "--tail", strconv.Itoa(n), "--", p.Name)...)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the log could not be read"}
		}
		if len(out) > 48*1024 {
			out = out[len(out)-48*1024:]
		}
		return map[string]string{"name": p.Name, "logs": strings.ToValidUTF8(string(out), "?")}, nil
	},
}

var dockerSearchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,60}$`)

// ImageHit is one image the caller can pick: already on this server, or found
// on Docker Hub.
type ImageHit struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Stars       int    `json:"stars,omitempty"`
	Official    bool   `json:"official,omitempty"`
	Local       bool   `json:"local"`
	Size        string `json:"size,omitempty"`
}

// DockerImages lists the images already on the server, or, with a query,
// searches Docker Hub through the daemon. It only reads; nothing is pulled.
var DockerImages = &Def{
	Name: "docker.images", MinRole: RoleAdmin, Timeout: 40 * time.Second,
	Target: func(raw json.RawMessage) string { return "docker" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Query string `json:"query"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Query != "" && !dockerSearchRe.MatchString(p.Query) {
			return nil, invalid("the search text is not valid")
		}
		if err := dockerInstalled(ctx, env); err != nil {
			return nil, err
		}
		hits := []ImageHit{}
		if p.Query == "" {
			out, err := env.Run.Run(ctx, systemdRun, dockerArgs("images", "--format", "{{json .}}")...)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "Docker did not answer; is the service running?"}
			}
			sc := bufio.NewScanner(bytes.NewReader(out))
			for sc.Scan() && len(hits) < 100 {
				var r struct{ Repository, Tag, Size string }
				if json.Unmarshal(sc.Bytes(), &r) != nil || r.Repository == "<none>" || r.Tag == "<none>" {
					continue
				}
				name := r.Repository + ":" + r.Tag
				if len(name) > 200 || !dockerImageRe.MatchString(name) {
					continue
				}
				hits = append(hits, ImageHit{Name: name, Local: true, Size: strings.ToValidUTF8(r.Size, "?")})
			}
			return map[string]any{"images": hits}, nil
		}
		out, err := env.Run.Run(ctx, systemdRun, dockerArgs("search", "--limit", "12", "--format", "{{json .}}", "--", p.Query)...)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "Docker Hub did not answer; check that the server can reach the internet"}
		}
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() && len(hits) < 12 {
			var r struct {
				Name, Description string
				StarCount         json.Number
				IsOfficial        any
			}
			if json.Unmarshal(sc.Bytes(), &r) != nil || len(r.Name) > 200 || !dockerImageRe.MatchString(r.Name) {
				continue
			}
			stars, _ := r.StarCount.Int64()
			d := strings.ToValidUTF8(r.Description, "?")
			if len(d) > 140 {
				d = d[:140]
				d = strings.ToValidUTF8(d, "") + "…"
			}
			off := false
			switch v := r.IsOfficial.(type) {
			case bool:
				off = v
			case string:
				off = v == "[OK]" || v == "true"
			}
			hits = append(hits, ImageHit{Name: r.Name, Description: d, Stars: int(stars), Official: off})
		}
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].Official != hits[j].Official {
				return hits[i].Official
			}
			return hits[i].Stars > hits[j].Stars
		})
		return map[string]any{"images": hits}, nil
	},
}
