package backup

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

// AppVolumeArchivePath returns the remote tar.gz path for an application volume backup.
func AppVolumeArchivePath(appID, filename string) string {
	if !SafeFilename(appID) || !SafeFilename(filename) {
		return "/data/dockfin/backups/applications/invalid/invalid"
	}
	return "/data/dockfin/backups/applications/" + appID + "/" + filename
}

// DefaultAppBackupFilename builds a timestamped archive name.
func DefaultAppBackupFilename(appID string) string {
	short := appID
	if len(short) > 8 {
		short = short[:8]
	}
	now := time.Now().UTC()
	return fmt.Sprintf("app-%s-%s-%d.tar.gz", short, now.Format("20060102-150405"), now.UnixNano()%1_000_000)
}

// TarHostPaths creates a gzipped tar of one or more host directories/files on the remote server.
func TarHostPaths(client *ssh.Client, outPath string, paths []string) error {
	if len(paths) == 0 {
		return fmt.Errorf("no paths to archive")
	}
	dir := filepath.ToSlash(filepath.Dir(outPath))
	if !underBackupsDir(dir) || !safeDumpLeaf(filepathBase(outPath)) {
		return fmt.Errorf("invalid archive path")
	}
	var rel []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		p = strings.TrimPrefix(p, "/")
		if p == "" {
			continue
		}
		// A ".." segment would let a volume name escape its own directory
		// and pack another tenant's (or the host's) files into this backup.
		for _, seg := range strings.Split(p, "/") {
			if seg == ".." {
				return fmt.Errorf("invalid archive source path")
			}
		}
		rel = append(rel, shellQuote(p))
	}
	if len(rel) == 0 {
		return fmt.Errorf("no paths to archive")
	}
	cmd := fmt.Sprintf(
		`umask 077 && mkdir -p %s && tar czf %s -C / %s && chmod 600 %s`,
		shellQuote(dir),
		shellQuote(outPath),
		strings.Join(rel, " "),
		shellQuote(outPath),
	)
	_, errOut, err := sshx.Run(client, cmd)
	if err != nil {
		return fmt.Errorf("tar: %v %s", err, errOut)
	}
	return encryptRemoteInPlace(client, outPath, aadVolumeBackup)
}

// TarNamedDockerVolume archives a named Docker volume via a temporary alpine container.
func tarNamedDockerVolumeCmd(volumeName, outPath string) (string, error) {
	// A volume name containing "/" or ":" turns -v into an arbitrary host
	// bind mount (e.g. volumeName="/etc" would archive the host /etc).
	if !validDockerVolumeName(volumeName) {
		return "", fmt.Errorf("invalid volume name")
	}
	dir := filepath.ToSlash(filepath.Dir(outPath))
	base := filepath.Base(outPath)
	if !underBackupsDir(dir) || !safeDumpLeaf(base) {
		return "", fmt.Errorf("invalid archive path")
	}
	return fmt.Sprintf(
		`umask 077 && mkdir -p %s && docker run --rm -v %s:/data:ro -v %s:/backup alpine:3.21 tar czf /backup/%s -C /data . && chmod 600 %s`,
		shellQuote(dir),
		shellQuote(volumeName),
		shellQuote(dir),
		shellQuote(base),
		shellQuote(outPath),
	), nil
}

func validDockerVolumeName(name string) bool {
	if name == "" || len(name) > 255 {
		return false
	}
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '.' || r == '-'
		if !ok || (i == 0 && (r == '.' || r == '-')) {
			return false
		}
	}
	return !strings.Contains(name, "..")
}

func TarNamedDockerVolume(client *ssh.Client, volumeName, outPath string) error {
	cmd, err := tarNamedDockerVolumeCmd(volumeName, outPath)
	if err != nil {
		return err
	}
	_, errOut, err := sshx.Run(client, cmd)
	if err != nil {
		return fmt.Errorf("volume tar: %v %s", err, errOut)
	}
	return encryptRemoteInPlace(client, outPath, aadVolumeBackup)
}

func untarHostPathsCmd(archivePath string) string {
	q := shellQuote(archivePath)
	// Refuse absolute/".." entries and link/device/fifo entries before
	// extracting onto the host root: a symlink entry (a -> /etc) followed
	// by a file entry (a/passwd) would otherwise escape the volume paths
	// even though every entry name looks safe.
	return fmt.Sprintf(
		`test -f %s && tar tzf %s >/dev/null && ! tar tzf %s | grep -Eq '(^/|(^|/)\.\.(/|$))' && ! tar tzvf %s | grep -Eq '^[lhcbp]' && tar xzf %s -C /`,
		q, q, q, q, q)
}

// UntarHostPaths extracts a gzipped tar created by TarHostPaths onto the remote host (/).
func UntarHostPaths(client *ssh.Client, archivePath string) error {
	archivePath = strings.TrimSpace(archivePath)
	if archivePath == "" {
		return fmt.Errorf("archive path required")
	}
	if !underBackupsDir(filepathDir(archivePath)) || !safeDumpLeaf(filepathBase(archivePath)) {
		return fmt.Errorf("invalid archive path")
	}
	plainPath, cleanup, err := decryptRemoteForRestore(client, archivePath, aadVolumeBackup)
	if err != nil {
		return err
	}
	defer cleanup()
	cmd := untarHostPathsCmd(plainPath)
	_, errOut, err := sshx.Run(client, cmd)
	if err != nil {
		return fmt.Errorf("untar: %v %s", err, errOut)
	}
	return nil
}

// ListDockerImages returns image refs matching prefix (e.g. dockfin/{uuid}).
func ListDockerImages(client *ssh.Client, prefix string) ([]string, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return nil, fmt.Errorf("prefix required")
	}
	if strings.HasPrefix(prefix, "-") {
		return nil, fmt.Errorf("invalid image prefix")
	}
	cmd := fmt.Sprintf(
		`docker images --format '{{.Repository}}:{{.Tag}}' %s 2>/dev/null | head -n 50`,
		shellQuote(prefix),
	)
	out, _, err := sshx.Run(client, cmd)
	if err != nil {
		return nil, err
	}
	var images []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasSuffix(line, ":<none>") {
			continue
		}
		images = append(images, line)
	}
	return images, nil
}

// EnforceAppBackupRetention keeps the newest keepCount archives under
// /data/dockfin/backups/applications/{appID}/.
func EnforceAppBackupRetention(client *ssh.Client, appID string, keepCount int) error {
	if keepCount <= 0 || client == nil || appID == "" {
		return nil
	}
	if !SafeFilename(appID) {
		return fmt.Errorf("invalid application id")
	}
	dir := "/data/dockfin/backups/applications/" + appID
	cmd := fmt.Sprintf(
		`cd %s 2>/dev/null && ls -1t app-*.tar.gz 2>/dev/null | tail -n +%d | xargs -r rm -f`,
		shellQuote(dir), keepCount+1,
	)
	_, _, err := sshx.Run(client, cmd)
	return err
}

// FilterExistingPaths returns only remote paths that exist (file or directory).
func FilterExistingPaths(client *ssh.Client, paths []string) []string {
	var out []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, _, err := sshx.RunArgs(client, "test", "-e", p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// ServiceVolumeArchivePath returns the remote tar.gz path for a one-click service backup.
func ServiceVolumeArchivePath(serviceID, filename string) string {
	if !SafeFilename(serviceID) || !SafeFilename(filename) {
		return "/data/dockfin/backups/services/invalid/invalid"
	}
	return "/data/dockfin/backups/services/" + serviceID + "/" + filename
}

// DefaultServiceBackupFilename builds a timestamped archive name.
func DefaultServiceBackupFilename(serviceID string) string {
	short := serviceID
	if len(short) > 8 {
		short = short[:8]
	}
	now := time.Now().UTC()
	return fmt.Sprintf("svc-%s-%s-%d.tar.gz", short, now.Format("20060102-150405"), now.UnixNano()%1_000_000)
}

// EnforceServiceBackupRetention keeps the newest keepCount archives under
// /data/dockfin/backups/services/{serviceID}/.
func EnforceServiceBackupRetention(client *ssh.Client, serviceID string, keepCount int) error {
	if keepCount <= 0 || client == nil || serviceID == "" {
		return nil
	}
	if !SafeFilename(serviceID) {
		return fmt.Errorf("invalid service id")
	}
	dir := "/data/dockfin/backups/services/" + serviceID
	cmd := fmt.Sprintf(
		`cd %s 2>/dev/null && ls -1t svc-*.tar.gz 2>/dev/null | tail -n +%d | xargs -r rm -f`,
		shellQuote(dir), keepCount+1,
	)
	_, _, err := sshx.Run(client, cmd)
	return err
}
