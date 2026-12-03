package iac

import (
	"context"
	"errors"
	"net/url"
	"sort"

	"josjis/internal/panelclient"
	"josjis/internal/validate"
)

// API is what the package needs from a panel client.
type API interface {
	Do(ctx context.Context, method, path string, body, out any) error
}

// Live is what a panel reports now, in the file's own shape.
type Live struct {
	Sites    map[string]Site
	TaskIDs  map[string]string // "domain/name" -> id
	ProcIDs  map[string]string
	Schedule Schedule
	Warnings []string
}

type liveTask struct {
	ID string `json:"id"`
	Task
}

type liveProc struct {
	ID string `json:"id"`
	Process
}

// ReadLive reads sites, tasks, processes and the backup schedule, with GET
// requests only. A missing optional endpoint (404) is a warning, not an error.
func ReadLive(ctx context.Context, api API) (*Live, error) {
	var sites struct {
		Sites []Site `json:"sites"`
	}
	if err := api.Do(ctx, "GET", "/api/v1/sites", nil, &sites); err != nil {
		return nil, err
	}
	l := &Live{Sites: map[string]Site{}, TaskIDs: map[string]string{}, ProcIDs: map[string]string{}, Schedule: Schedule{Time: "03:00"}}
	for _, s := range sites.Sites {
		if validate.Domain(s.Domain) != nil {
			l.Warnings = append(l.Warnings, "a site with an unusable name was skipped")
			continue
		}
		s.Tasks, s.Processes = nil, nil
		d := url.PathEscape(s.Domain)
		var tasks struct {
			Tasks []liveTask `json:"tasks"`
		}
		if err := api.Do(ctx, "GET", "/api/v1/sites/"+d+"/tasks", nil, &tasks); err != nil {
			switch {
			case notApplicable(err): // this kind of site has no scheduled tasks
			case notFound(err):
				l.Warnings = append(l.Warnings, s.Domain+": tasks could not be read")
			default:
				return nil, err
			}
		}
		for _, t := range tasks.Tasks {
			if !idRe.MatchString(t.ID) {
				continue
			}
			s.Tasks = append(s.Tasks, t.Task)
			l.TaskIDs[Key(s.Domain, t.Name)] = t.ID
		}
		var procs struct {
			Processes []liveProc `json:"processes"`
		}
		if err := api.Do(ctx, "GET", "/api/v1/sites/"+d+"/processes", nil, &procs); err != nil {
			switch {
			case notApplicable(err): // only PHP sites and apps have processes
			case notFound(err):
				l.Warnings = append(l.Warnings, s.Domain+": processes could not be read")
			default:
				return nil, err
			}
		}
		for _, p := range procs.Processes {
			if !idRe.MatchString(p.ID) {
				continue
			}
			s.Processes = append(s.Processes, p.Process)
			l.ProcIDs[Key(s.Domain, p.Name)] = p.ID
		}
		l.Sites[s.Domain] = s
	}
	var sc Schedule
	if err := api.Do(ctx, "GET", "/api/v1/backups/schedule", nil, &sc); err != nil {
		if !notFound(err) {
			return nil, err
		}
	} else if sc.Time != "" {
		l.Schedule = sc
	}
	return l, nil
}

// notApplicable is the panel saying that this kind of site does not have the thing asked for (a 400).
func notApplicable(err error) bool {
	var pe *panelclient.Error
	return errors.As(err, &pe) && pe.Status == 400
}

func notFound(err error) bool {
	var pe *panelclient.Error
	return errors.As(err, &pe) && pe.Status == 404
}

// Export turns the live state into a file: secrets are never in Live, and the
// managed set lists everything written, so a later apply --prune has a boundary.
func Export(l *Live) *File {
	f := &File{Format: FormatVersion, Notice: Notice, Sites: []Site{}}
	m := &Managed{Sites: []string{}, Tasks: []string{}, Processes: []string{}}
	var names []string
	for d := range l.Sites {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		s := l.Sites[d].normalize()
		// Every key is written, empty or not, so the file says what the server does
		// and applying it back keeps meaning "make the server look like this".
		s.Present = nil
		s.Upstreams, s.Weights = nonNilList(s.Upstreams), nonNilList(s.Weights)
		s.Aliases, s.Redirects = nonNilList(s.Aliases), nonNilList(s.Redirects)
		if s.Access == nil {
			s.Access = &Access{}
		}
		s.Tasks, s.Processes = nonNilList(s.Tasks), nonNilList(s.Processes)
		f.Sites = append(f.Sites, s)
		m.Sites = append(m.Sites, d)
		for _, t := range s.Tasks {
			m.Tasks = append(m.Tasks, Key(d, t.Name))
		}
		for _, p := range s.Processes {
			m.Processes = append(m.Processes, Key(d, p.Name))
		}
	}
	f.Managed = m
	sc := l.Schedule
	f.Backups = &Backups{Schedule: &sc}
	return f
}

func nonNilList[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}
