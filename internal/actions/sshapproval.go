package actions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Changing the SSH keys of the login account (ssh.keys.add and ssh.keys.remove)
// needs a proof the panel cannot forge. The login account usually has sudo, so
// a key added by a compromised panel would be a way to root. The proof is a
// one-time approval an administrator makes on the server itself:
//
//	sudo josjis ssh-keys allow --minutes 10
//
// which writes a small file only root can write. The agent checks it (owner,
// mode, no link, not expired) and removes it as it uses it, so one approval
// covers one change. The file lives in the agent's own state folder (mode
// 0700, root): the agent's sandbox can write there, the panel cannot.

// SSHApprovalPath is where the approval is kept.
var SSHApprovalPath = "/var/lib/josjis-agent/ssh-keys-allowed"

// sshApprovalOwner is the user id the approval file and its folder must belong
// to; tests change it.
var sshApprovalOwner = 0

const (
	// SSHApprovalDefaultMinutes and SSHApprovalMaxMinutes bound how long an approval lives.
	SSHApprovalDefaultMinutes = 10
	SSHApprovalMaxMinutes     = 60
)

const sshApprovalHint = "changing SSH keys needs a local approval: on the server, run `sudo josjis ssh-keys allow --minutes 10`, then try again"

type sshApproval struct {
	Created int64 `json:"created"`
	Expires int64 `json:"expires"`
}

// WriteSSHApproval makes the approval (the `ssh-keys allow` command; root).
func WriteSSHApproval(now time.Time, minutes int) (time.Time, error) {
	if minutes < 1 || minutes > SSHApprovalMaxMinutes {
		return time.Time{}, fmt.Errorf("--minutes must be between 1 and %d", SSHApprovalMaxMinutes)
	}
	dir := filepath.Dir(SSHApprovalPath)
	if err := checkApprovalDir(dir); err != nil {
		return time.Time{}, err
	}
	exp := now.Add(time.Duration(minutes) * time.Minute)
	b, err := json.Marshal(sshApproval{Created: now.Unix(), Expires: exp.Unix()})
	if err != nil {
		return time.Time{}, err
	}
	tmp, err := os.CreateTemp(dir, ".ssh-keys-allowed-*")
	if err != nil {
		return time.Time{}, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return time.Time{}, err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return time.Time{}, err
	}
	if err := tmp.Close(); err != nil {
		return time.Time{}, err
	}
	if err := os.Rename(tmp.Name(), SSHApprovalPath); err != nil {
		return time.Time{}, err
	}
	return exp, nil
}

func checkApprovalDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !st.IsDir() || int(sys.Uid) != sshApprovalOwner || st.Mode().Perm()&0o022 != 0 {
		return errors.New("the agent's state folder is not a folder only root can write")
	}
	return nil
}

// consumeSSHApproval checks the approval and removes it. Anything wrong with
// it (missing, a link, not a plain file, wrong owner or mode, unreadable,
// expired, or valid for longer than allowed) refuses the change.
func consumeSSHApproval(now time.Time) error {
	need := &Error{Code: CodeForbidden, Message: sshApprovalHint}
	if checkApprovalDir(filepath.Dir(SSHApprovalPath)) != nil {
		return need
	}
	st, err := os.Lstat(SSHApprovalPath)
	if err != nil {
		return need
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !st.Mode().IsRegular() || int(sys.Uid) != sshApprovalOwner || st.Mode().Perm()&^0o600 != 0 || st.Size() > 1024 {
		_ = os.Remove(SSHApprovalPath)
		return &Error{Code: CodeForbidden, Message: "the SSH key approval file is not as `josjis ssh-keys allow` writes it (owner, mode or kind), so it was discarded; " + sshApprovalHint}
	}
	b, err := os.ReadFile(SSHApprovalPath)
	if err != nil {
		return need
	}
	// One use: gone before anything else happens.
	if err := os.Remove(SSHApprovalPath); err != nil {
		return &Error{Code: CodeFailed, Message: "the SSH key approval could not be used up"}
	}
	var a sshApproval
	if json.Unmarshal(b, &a) != nil || a.Expires <= a.Created || a.Expires-a.Created > int64(SSHApprovalMaxMinutes*60) {
		return &Error{Code: CodeForbidden, Message: "the SSH key approval file is not valid; " + sshApprovalHint}
	}
	if !now.Before(time.Unix(a.Expires, 0)) {
		return &Error{Code: CodeForbidden, Message: "the SSH key approval has expired; " + sshApprovalHint}
	}
	return nil
}
