package deploy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"
)

var (
	dockerImageRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]*$`)
	imageTagRe    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

// validImageName is a docker image reference without a tag (registry host
// may carry a port; a digest may follow @). It must never be parseable as a
// docker flag or contain shell metacharacters.
func validImageName(image string) bool {
	if image == "" || len(image) > 256 || !dockerImageRe.MatchString(image) {
		return false
	}
	if strings.Contains(image, "..") || strings.Contains(image, "//") ||
		strings.HasSuffix(image, "/") || strings.HasSuffix(image, ".") ||
		strings.HasSuffix(image, ":") || strings.HasSuffix(image, "@") {
		return false
	}
	if i := strings.Index(image, "@"); i >= 0 {
		digest := image[i+1:]
		if !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
			return false
		}
		for _, c := range digest[len("sha256:"):] {
			if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}

func validImageTag(tag string) bool { return imageTagRe.MatchString(tag) }

// cappedWriter bounds captured stderr from docker save/load.
type cappedWriter struct {
	buf bytes.Buffer
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if room := 64 << 10; c.buf.Len() < room {
		if len(p) > room-c.buf.Len() {
			c.buf.Write(p[:room-c.buf.Len()])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedWriter) String() string { return strings.TrimSpace(c.buf.String()) }

// TransferImage streams docker save on buildHost into docker load on deployHost.
func TransferImage(buildHost, deployHost *ssh.Client, image string) error {
	return TransferImageContext(context.Background(), buildHost, deployHost, image)
}

func TransferImageContext(ctx context.Context, buildHost, deployHost *ssh.Client, image string) error {
	if buildHost == nil || deployHost == nil {
		return fmt.Errorf("ssh client is nil")
	}
	// A tagged reference is name:tag; validate the name part strictly and
	// the tag separately so "img:tag" passes but flag-like values do not.
	name := image
	if !strings.Contains(image, "@") {
		if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") && i >= 0 {
			if !validImageTag(image[i+1:]) {
				return fmt.Errorf("invalid image name")
			}
			name = image[:i]
		}
	}
	if !validImageName(name) || len(image) > 300 {
		return fmt.Errorf("invalid image name")
	}
	buildSess, err := buildHost.NewSession()
	if err != nil {
		return fmt.Errorf("build session: %w", err)
	}
	defer buildSess.Close()

	deploySess, err := deployHost.NewSession()
	if err != nil {
		return fmt.Errorf("deploy session: %w", err)
	}
	defer deploySess.Close()

	// Cancellation closes both sessions so a hung save/load cannot pin the
	// deploy worker forever.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = buildSess.Close()
			_ = deploySess.Close()
		case <-done:
		}
	}()

	buildOut, err := buildSess.StdoutPipe()
	if err != nil {
		return err
	}
	deployIn, err := deploySess.StdinPipe()
	if err != nil {
		return err
	}

	var deployErr, buildErr cappedWriter
	deploySess.Stderr = &deployErr
	buildSess.Stderr = &buildErr

	if err := deploySess.Start("docker load"); err != nil {
		return fmt.Errorf("docker load start: %w", err)
	}
	if err := buildSess.Start("docker save " + image); err != nil {
		_ = deploySess.Close()
		return fmt.Errorf("docker save start: %w", err)
	}

	_, copyErr := io.Copy(deployIn, buildOut)
	_ = deployIn.Close()
	buildWait := buildSess.Wait()
	deployWait := deploySess.Wait()

	if ctx.Err() != nil {
		return ctx.Err()
	}
	if copyErr != nil {
		return fmt.Errorf("image stream: %w", copyErr)
	}
	if buildWait != nil {
		if msg := buildErr.String(); msg != "" {
			return fmt.Errorf("docker save: %w (%s)", buildWait, msg)
		}
		return fmt.Errorf("docker save: %w", buildWait)
	}
	if deployWait != nil {
		if msg := deployErr.String(); msg != "" {
			return fmt.Errorf("docker load: %w (%s)", deployWait, msg)
		}
		return fmt.Errorf("docker load: %w", deployWait)
	}
	return nil
}
