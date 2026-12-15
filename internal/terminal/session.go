package terminal

import (
	"fmt"
	"io"
	"regexp"
	"time"

	"golang.org/x/crypto/ssh"
)

// Session wraps a remote interactive shell/exec for browser terminal bridging.
type Session struct {
	SSH     *ssh.Session
	Stdin   io.WriteCloser
	Stdout  io.Reader
	Stderr  io.Reader
	Created time.Time
}

func Start(client *ssh.Client, command string) (*Session, error) {
	if client == nil {
		return nil, fmt.Errorf("ssh client is nil")
	}
	sess, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := sess.RequestPty("xterm-256color", 40, 120, modes); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("pty: %w", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	if command == "" {
		err = sess.Shell()
	} else {
		err = sess.Start(command)
	}
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	return &Session{SSH: sess, Stdin: stdin, Stdout: stdout, Stderr: stderr, Created: time.Now()}, nil
}

func (s *Session) Close() error {
	if s == nil || s.SSH == nil {
		return nil
	}
	return s.SSH.Close()
}

var dockerNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// ValidContainerName restricts docker exec targets to Docker's name charset.
func ValidContainerName(name string) bool {
	return name != "" && len(name) <= 128 && dockerNameRe.MatchString(name)
}

// DockerExec builds a docker exec command for a validated container name.
func DockerExec(container string) (string, error) {
	if !ValidContainerName(container) {
		return "", fmt.Errorf("invalid container name")
	}
	return fmt.Sprintf("docker exec -it %s sh", container), nil
}

// DockerAttach attaches to the container's main process. Ctrl-p Ctrl-q detaches
// without stopping it, and signals from this session are not forwarded.
func DockerAttach(container string) (string, error) {
	if !ValidContainerName(container) {
		return "", fmt.Errorf("invalid container name")
	}
	return fmt.Sprintf("docker logs --tail 100 %s 2>&1; exec docker attach --detach-keys=ctrl-p,ctrl-q --sig-proxy=false %s", container, container), nil
}
