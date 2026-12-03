// Package actions is the complete list of things the privileged agent will do.
//
// There is no action that runs arbitrary commands. Each action has typed
// parameters that are decoded strictly and validated, a minimum role, and an
// optional requirement that the user recently confirmed with a second factor.
package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// Role mirrors the panel roles. The agent re-checks it so that a bug in the
// panel cannot hand out more power than the role allows.
type Role string

const (
	RoleViewer   Role = "viewer"
	RoleOperator Role = "operator"
	RoleAdmin    Role = "admin"
)

func (r Role) Rank() int {
	switch r {
	case RoleViewer:
		return 1
	case RoleOperator:
		return 2
	case RoleAdmin:
		return 3
	}
	return 0
}

// ReauthWindow is how recent a second factor confirmation must be for a
// sensitive action.
const ReauthWindow = 5 * time.Minute

// MaxParamsBytes bounds the size of any params document.
const MaxParamsBytes = 16 * 1024

// Error codes returned to the panel. Messages never contain internal detail.
const (
	CodeBadRequest    = "bad_request"
	CodeUnknown       = "unknown_action"
	CodeForbidden     = "forbidden"
	CodeReauth        = "reauth_required"
	CodeInvalidParams = "invalid_params"
	CodeFailed        = "failed"
	CodeTimeout       = "timeout"
)

// Error is a failure that is safe to show to the caller.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func invalid(format string, args ...any) *Error {
	return &Error{Code: CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

// Runner executes a fixed program with fixed arguments. Implementations must
// never involve a shell.
type Runner interface {
	Run(ctx context.Context, bin string, args ...string) ([]byte, error)
}

// InputRunner is a Runner that can also feed standard input.
type InputRunner interface {
	RunInput(ctx context.Context, bin string, input []byte, args ...string) ([]byte, error)
}

// Env holds what actions need from the system.
type Env struct {
	Run   Runner
	Proc  ProcReader
	Files FS
	// WebServer forces the web server driver; empty means detect (tests set it).
	WebServer string
	// LookupUser finds a system user's ids; nil means the real system.
	LookupUser func(name string) (uid, gid int, err error)
	// LookupGroup finds a system group's id; nil means the real system.
	LookupGroup func(name string) (gid int, err error)
	Now         func() time.Time
	// Sites opens a site's folder for the file manager; nil means the real file system.
	Sites SiteFiles
	// Logs reads the end of a site's web server log; nil means the real files.
	Logs LogReader
}

// ProcReader reads small system files such as /proc/meminfo.
type ProcReader interface {
	ReadFile(path string) ([]byte, error)
	Hostname() (string, error)
}

// Def describes one action.
type Def struct {
	Name      string
	MinRole   Role
	Sensitive bool
	Timeout   time.Duration
	// Target returns a short, non-secret description of what the action acts
	// on, for the audit log. It must never include secret values.
	Target func(params json.RawMessage) string
	Run    func(ctx context.Context, env *Env, params json.RawMessage) (any, error)
}

// AuditDetailer is a result that adds a short, non-secret detail to the
// audit line of a successful action (a release command's exit code). It must
// never carry output or secret values.
type AuditDetailer interface {
	AuditDetail() string
}

// Registry is the closed set of actions.
type Registry struct {
	defs map[string]*Def
}

func NewRegistry(defs ...*Def) *Registry {
	r := &Registry{defs: map[string]*Def{}}
	for _, d := range defs {
		if _, dup := r.defs[d.Name]; dup {
			panic("actions: duplicate action " + d.Name)
		}
		if d.Timeout == 0 {
			d.Timeout = 30 * time.Second
		}
		r.defs[d.Name] = d
	}
	return r
}

func (r *Registry) Get(name string) (*Def, bool) {
	d, ok := r.defs[name]
	return d, ok
}

// Names lists registered actions, for the permission review screen.
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.defs))
	for n := range r.defs {
		out = append(out, n)
	}
	return out
}

// Default is the registry used by the real agent.
// extraDefs are actions that files of their own add in init(), so a feature
// does not have to edit the long list below.
var extraDefs []*Def

// RegisterDefs adds actions to the registry the agent uses. Call it from init().
func RegisterDefs(d ...*Def) { extraDefs = append(extraDefs, d...) }

func Default() *Registry {
	return NewRegistry(append([]*Def{SystemInfo, ServiceStatus, ServiceRestart, ComponentList, ComponentInstall, ComponentRemove, SiteList, SiteAdd, SiteRemove, DBList, DBCreate, DBDrop, EnvApply, DeployKey, DeployRun, DeployList, DeployRollback, TunePlan, TuneApply, WordPressInstall, AppStatus, AppRestart, AppLogs, BackupCreate, BackupList, BackupVerify, BackupDelete, BackupKey, FirewallStatus, FirewallAdd, FirewallRemove, FirewallEnable, FirewallDisable, FirewallConfirm, FirewallCancel, WebServerStatus, WebServerSet, TLSIssue, SiteOptions, SiteCodeMode, WordPressUpdate, WordPressVerify, WordPressPlugins, SiteScan, SiteIsolate, SiteUnisolate, WordPressRotate, BackupRestore, PermissionsList, HardeningCheck, UpdateCheck, UpdateApply, UpdateRollback, SiteWPCron, DeployAutoSet, DeployAuto, DeployAutoStatus, FMList, FMRead, FMWrite, FMUpload, FMMkdir, FMDelete, FMRename, DockerList, DockerRun, DockerOp, DockerLogs, CrowdSecStatus, VIPStatus, VIPSet, TransferPack, TransferRead, TransferWrite, TransferDiscard, TransferImport, PgReplPrimary, PgReplReplica, PgReplStatus, PgReplPromote, PgReplDisable, PgReplProbe, FMCopy, FMChmod, FMZip, FMExtract, FMDownload, DBPassword, DockerImages, WPRead, WPChange, WPLogin, WPClone, WPSnapshot, RepoSuryEnable, RepoSuryDisable, PHPExtList, PHPExtInstall, PHPExtRemove, RemoteGet, RemoteSet, RemoteClear, RemoteTest, RemotePush, SiteHosts, CronSave, CronDelete, CronRun, CronList, CronLog, SiteStats, SiteLogs, TrafficSummary, DBAdminerStart, DBAdminerStop}, extraDefs...)...)
}

// Decode parses params strictly: unknown fields, trailing data and oversized
// documents are all refused. An absent document is treated as an empty object.
func Decode(raw json.RawMessage, v any) error { return DecodeLimit(raw, v, MaxParamsBytes) }

// DecodeLimit is Decode with a larger size bound, for the few actions that
// carry file contents.
func DecodeLimit(raw json.RawMessage, v any, limit int) error {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		raw = json.RawMessage(`{}`)
	}
	if len(raw) > limit {
		return invalid("params too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("params are not valid")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid("unexpected data after params")
	}
	return nil
}
