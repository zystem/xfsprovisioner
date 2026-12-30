package door

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// PushConfig is one run of the rsync client of the source agent (SPEC 6.9): it pushes a directory into
// the module of the door of the target node, through "<Self> rsh".
type PushConfig struct {
	Rsync string // the rsync binary
	Self  string // the agent binary, which rsync runs as its remote shell ("<Self> rsh")
	Addr  string // host:port of the door
	Pin   string // fingerprint of its certificate
	// TokenFile is a projected ServiceAccount token with the audience of the door.
	TokenFile string
	Volume    string // the name of the PV
	Src       string // absolute path of the directory to send
	Checksum  bool   // compare the content, not size and time (the last pass)
	Bandwidth uint64 // bytes per second; 0 means no limit
	Timeout   time.Duration
	// Env is the environment of rsync; nil means the environment of this process.
	Env []string
}

// Args are the arguments of rsync. They are never joined into a string for a shell.
func (c PushConfig) Args() ([]string, error) {
	switch {
	case c.Rsync == "" || c.Self == "" || c.Addr == "" || c.Pin == "" || c.TokenFile == "" || c.Volume == "" || c.Src == "":
		return nil, errors.New("the push is not fully described")
	case strings.ContainsAny(c.Self, " \t\r\n"):
		return nil, fmt.Errorf("the path of the agent binary has a space: %q", c.Self)
	case strings.HasPrefix(c.Src, "-") || !strings.HasPrefix(c.Src, "/"):
		return nil, fmt.Errorf("the source %q is not an absolute path", c.Src)
	}
	// --inplace with --partial: a run that goes on after a cut writes into the file that the cut left. Without
	// it rsync writes a second copy next to the partial one, and the volume's quota (the size of the volume)
	// must hold both: a cut at 200 MB of a 300 MB file in a 400 MiB volume never finished (found on 2026-12-29).
	args := []string{"-aHAXS", "--numeric-ids", "--delete", "--partial", "--inplace", "--stats",
		// The marker of the directory is ours and is never sent (the module drops it on the other side too).
		"--filter=-x user.xfsprovisioner.*",
		"--rsh=" + c.Self + " rsh"}
	if c.Checksum {
		args = append(args, "--checksum")
	}
	if c.Bandwidth > 0 {
		args = append(args, fmt.Sprintf("--bwlimit=%d", max(c.Bandwidth/1024, 1)))
	}
	// "--" ends the options; the host is a name that rsync does not look up: the remote shell ignores it.
	return append(args, "--", strings.TrimRight(c.Src, "/")+"/", "node::move/"), nil
}

// Push runs rsync and returns its summary (the "--stats" block). A failure carries the last lines of
// what rsync wrote.
func Push(ctx context.Context, c PushConfig) (string, error) {
	args, err := c.Args()
	if err != nil {
		return "", err
	}
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, c.Rsync, args...) //nolint:gosec // G204: the rsync path is the agent's own flag and args is made by this package
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(env, EnvAddr+"="+c.Addr, EnvPin+"="+c.Pin, EnvTokenFile+"="+c.TokenFile, EnvVolume+"="+c.Volume)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("rsync: %w: %s", err, tail(errb.String(), 600))
	}
	return out.String(), nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = "..." + s[len(s)-n:]
	}
	return s
}
