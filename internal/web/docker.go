package web

import (
	"net/http"
	"regexp"
	"time"
)

var containerNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,39}$`)

func (s *Server) handleDockerList(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "docker.list", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type dockerRunRequest struct {
	Name          string            `json:"name"`
	Image         string            `json:"image"`
	HostPort      int               `json:"host_port"`
	ContainerPort int               `json:"container_port"`
	MemoryMB      int               `json:"memory_mb"`
	Env           map[string]string `json:"env"`
}

// handleDockerRun starts a container in the background: pulling an image can
// take minutes. The agent applies the fixed flags and checks every field again.
func (s *Server) handleDockerRun(w http.ResponseWriter, r *http.Request) {
	var req dockerRunRequest
	if !decodeLimit(w, r, &req, 32*1024) {
		return
	}
	if !containerNameRe.MatchString(req.Name) || req.Image == "" || len(req.Image) > 200 {
		writeError(w, http.StatusBadRequest, "check the name and the image")
		return
	}
	s.startAgentJob(w, r, "docker.run", req.Name, req, req.Image, true, 9*time.Minute)
}

func (s *Server) handleDockerOp(w http.ResponseWriter, r *http.Request) {
	name, op := r.PathValue("name"), r.PathValue("op")
	if !containerNameRe.MatchString(name) {
		writeError(w, http.StatusNotFound, "no such container")
		return
	}
	if op != "start" && op != "stop" && op != "restart" && op != "remove" {
		writeError(w, http.StatusBadRequest, "unknown operation")
		return
	}
	res, ok := s.callAgent(w, r, "docker.op", map[string]string{"name": name, "op": op})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleDockerLogs(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !containerNameRe.MatchString(name) {
		writeError(w, http.StatusNotFound, "no such container")
		return
	}
	res, ok := s.callAgent(w, r, "docker.logs", map[string]any{"name": name, "lines": 200})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleDockerImages lists local images, or searches Docker Hub with ?q=.
func (s *Server) handleDockerImages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if len(q) > 61 {
		writeError(w, http.StatusBadRequest, "the search text is too long")
		return
	}
	res, ok := s.callAgent(w, r, "docker.images", map[string]string{"query": q})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
