package backup

// Combined host-directory + named-Docker-volume archives.
//
// Archive layout (tar.gz, then encrypted at rest like every backup):
//
//	dockfin-backup.json        manifest {version, host_paths, volumes}
//	host/data/dockfin/...      copies of the resource's host directories
//	volumes/<volume-name>/...  contents of each named Docker volume,
//	                           copied via a helper container per volume
//
// Legacy archives (host paths relative to /, e.g.
// data/dockfin/services/<id>/...) and plain volume-content archives
// (files at the root, as produced by other tools) are also accepted on
// restore/import; see ValidateVolumeArchive for the classification and
// the traversal/link guards applied to every entry before anything is
// extracted.

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

const (
	// MaxImportBytes caps a single uploaded backup file (DB dump or
	// volume archive). Uploads stream, so this is a disk/abuse bound,
	// not a memory bound.
	MaxImportBytes = 2 << 30 // 2 GiB
	// MaxArchiveUncompressed caps the total uncompressed size of a
	// volume archive (zip-bomb guard on extraction).
	MaxArchiveUncompressed = 32 << 30 // 32 GiB
	maxArchiveEntries      = 500_000
	maxNamedVolumes        = 64
	archiveManifestName    = "dockfin-backup.json"
)

// ValidDockerVolumeName reports whether name is a safe named-volume name
// (no path separators or mount-spec metacharacters).
func ValidDockerVolumeName(name string) bool { return validDockerVolumeName(name) }

// ComposeVolumeCandidates returns the Docker volume names a compose
// document may create for project: top-level volumes (<project>_<key>)
// plus named service mounts. An explicit top-level `name:` is honoured
// only when it is already project-prefixed: callers pass the RAW,
// unsanitized compose alongside the prepared one, and PrepareCompose
// strips `name:`/`external:` precisely so a stack cannot mount another
// tenant's volume by its host-global name. Trusting a raw explicit name
// here would re-open that hole through backup (read the victim volume)
// and restore (clear+overwrite it). Names containing interpolation ($)
// are skipped — the label-based discovery in DiscoverNamedVolumes
// covers those once deployed.
func ComposeVolumeCandidates(project string, composeDocs ...string) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || strings.Contains(name, "$") || !validDockerVolumeName(name) {
			return
		}
		if _, dup := seen[name]; dup {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	for _, doc := range composeDocs {
		doc = strings.TrimSpace(doc)
		if doc == "" {
			continue
		}
		var root map[string]any
		if err := yaml.Unmarshal([]byte(doc), &root); err != nil {
			continue
		}
		if vols, ok := root["volumes"].(map[string]any); ok {
			for key, raw := range vols {
				explicit := ""
				if m, ok := raw.(map[string]any); ok {
					explicit, _ = m["name"].(string)
				}
				if explicit != "" && project != "" && strings.HasPrefix(explicit, project+"_") {
					add(explicit)
				} else if project != "" {
					add(project + "_" + key)
				}
			}
		}
		if svcs, ok := root["services"].(map[string]any); ok {
			for _, rawSvc := range svcs {
				svc, ok := rawSvc.(map[string]any)
				if !ok {
					continue
				}
				list, ok := svc["volumes"].([]any)
				if !ok {
					continue
				}
				for _, item := range list {
					switch v := item.(type) {
					case string:
						src, _, found := strings.Cut(v, ":")
						if !found {
							continue // anonymous volume
						}
						// Path-like sources are bind mounts.
						if strings.HasPrefix(src, "/") || strings.HasPrefix(src, ".") ||
							strings.HasPrefix(src, "~") || strings.ContainsAny(src, "/\\") {
							continue
						}
						if project != "" {
							add(project + "_" + src)
						}
					case map[string]any:
						typ, _ := v["type"].(string)
						src, _ := v["source"].(string)
						if (typ == "volume" || typ == "") && src != "" && project != "" {
							add(project + "_" + src)
						}
					}
				}
			}
		}
	}
	sort.Strings(out)
	if len(out) > maxNamedVolumes {
		out = out[:maxNamedVolumes]
	}
	return out
}

// DiscoverNamedVolumes lists the named Docker volumes belonging to a
// compose project on the remote host: volumes labelled with the project
// (what compose creates) plus compose-declared candidates that exist
// (external volumes carry no project label). A docker failure is an
// error, not an empty list — silently backing up without the volumes
// is the bug this exists to fix.
func DiscoverNamedVolumes(client *ssh.Client, project string, composeDocs ...string) ([]string, error) {
	if client == nil {
		return nil, fmt.Errorf("ssh client is nil")
	}
	if project == "" || strings.HasPrefix(project, "-") || !validDockerVolumeName(project) {
		return nil, fmt.Errorf("invalid compose project name")
	}
	labelled, err := dockerVolumeNames(client, "--filter", "label=com.docker.compose.project="+project)
	if err != nil {
		return nil, err
	}
	found := map[string]struct{}{}
	for _, n := range labelled {
		found[n] = struct{}{}
	}
	candidates := ComposeVolumeCandidates(project, composeDocs...)
	if len(candidates) > 0 {
		all, err := dockerVolumeNames(client)
		if err != nil {
			return nil, err
		}
		exists := map[string]struct{}{}
		for _, n := range all {
			exists[n] = struct{}{}
		}
		for _, c := range candidates {
			if _, ok := exists[c]; ok {
				found[c] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(found))
	for n := range found {
		if validDockerVolumeName(n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	if len(out) > maxNamedVolumes {
		return nil, fmt.Errorf("too many named volumes (%d, max %d)", len(out), maxNamedVolumes)
	}
	return out, nil
}

func dockerVolumeNames(client *ssh.Client, extra ...string) ([]string, error) {
	args := append([]string{"docker", "volume", "ls", "--format", "{{.Name}}"}, extra...)
	out, errOut, err := sshx.RunArgs(client, args...)
	if err != nil {
		return nil, fmt.Errorf("list docker volumes: %v %s", err, strings.TrimSpace(errOut))
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

type archiveManifest struct {
	Version   int      `json:"version"`
	CreatedAt string   `json:"created_at"`
	HostPaths []string `json:"host_paths,omitempty"`
	Volumes   []string `json:"volumes,omitempty"`
}

func createVolumeArchiveCmd(outPath string, hostPaths, volumeNames []string, manifest []byte) (string, error) {
	dir := filepathDir(outPath)
	if !underBackupsDir(dir) || !safeDumpLeaf(filepathBase(outPath)) {
		return "", fmt.Errorf("invalid archive path")
	}
	if len(hostPaths) == 0 && len(volumeNames) == 0 {
		return "", fmt.Errorf("nothing to archive: no host paths and no named volumes")
	}
	var b strings.Builder
	b.WriteString("set -eu; umask 077; ")
	fmt.Fprintf(&b, "mkdir -p %s; ", shellQuote(dir))
	fmt.Fprintf(&b, "stage=$(mktemp -d %s/.stage-XXXXXX); ", shellQuote(dir))
	// Always remove the staging copy (it holds plaintext tenant data)
	// and any partial archive, on success and on failure alike.
	fmt.Fprintf(&b, "tmp=$(mktemp %s/.archive-XXXXXX); trap 'rm -rf \"$stage\" \"$tmp\"' EXIT INT TERM; ", shellQuote(dir))
	b.WriteString("mkdir -p \"$stage/host\" \"$stage/volumes\"; ")
	for _, p := range hostPaths {
		if err := validArchiveHostPath(p); err != nil {
			return "", err
		}
		// Refuse a symlinked source root: cp -a would archive the link
		// target's tree under this resource's name.
		fmt.Fprintf(&b, "test -e %s; test ! -L %s; mkdir -p \"$stage/host\"%s; cp -a %s \"$stage/host\"%s; ",
			shellQuote(p), shellQuote(p), shellQuote(path.Dir(p)), shellQuote(p), shellQuote(p))
	}
	for _, vol := range volumeNames {
		if !validDockerVolumeName(vol) {
			return "", fmt.Errorf("invalid volume name %q", vol)
		}
		// Helper container per volume, read-only mount. The staging
		// volumes dir is the only writable mount.
		fmt.Fprintf(&b, "mkdir -p \"$stage/volumes\"/%s; docker run --rm -v %s:/data:ro -v \"$stage/volumes\":/out alpine:3.21 sh -c %s; ",
			shellQuote(vol), shellQuote(vol),
			shellQuote("cp -a /data/. /out/"+vol+"/"))
	}
	if len(manifest) > 0 {
		fmt.Fprintf(&b, "printf %%s %s > \"$stage/%s\"; ", shellQuote(string(manifest)), archiveManifestName)
	}
	parts := []string{archiveManifestName}
	if len(hostPaths) > 0 {
		parts = append(parts, "host")
	}
	if len(volumeNames) > 0 {
		parts = append(parts, "volumes")
	}
	fmt.Fprintf(&b, "tar czf \"$tmp\" -C \"$stage\" %s; chmod 600 \"$tmp\"; mv -f \"$tmp\" %s",
		strings.Join(parts, " "), shellQuote(outPath))
	return b.String(), nil
}

// validArchiveHostPath restricts host paths packed into / restored from
// an archive to Dockfin's own per-resource trees.
func validArchiveHostPath(p string) error {
	if p == "" || strings.Contains(p, "..") || strings.ContainsAny(p, "\x00\n\r") {
		return fmt.Errorf("invalid archive host path")
	}
	for _, prefix := range []string{"/data/dockfin/services/", "/data/dockfin/applications/"} {
		if strings.HasPrefix(p, prefix) && len(p) > len(prefix) {
			return nil
		}
	}
	return fmt.Errorf("archive host path %q is outside the resource trees", p)
}

// CreateVolumeArchive writes one tar.gz holding the given host paths
// and named-volume contents, then encrypts it at rest when configured.
func CreateVolumeArchive(client *ssh.Client, outPath string, hostPaths, volumeNames []string) error {
	manifest, _ := json.Marshal(archiveManifest{
		Version:   2,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		HostPaths: hostPaths,
		Volumes:   volumeNames,
	})
	cmd, err := createVolumeArchiveCmd(outPath, hostPaths, volumeNames, manifest)
	if err != nil {
		return err
	}
	if client == nil {
		return fmt.Errorf("ssh client is nil")
	}
	if _, errOut, err := sshx.Run(client, cmd); err != nil {
		return fmt.Errorf("volume archive: %v %s", err, strings.TrimSpace(errOut))
	}
	return encryptRemoteInPlace(client, outPath, aadVolumeBackup)
}

// ArchiveKind classifies a volume archive by its entry layout.
type ArchiveKind string

const (
	ArchiveDockfin ArchiveKind = "dockfin" // host/ + volumes/ + manifest
	ArchiveLegacy  ArchiveKind = "legacy"  // data/dockfin/... relative to /
	ArchivePlain   ArchiveKind = "plain"   // bare volume contents
)

// ArchiveInfo summarises a validated volume archive.
type ArchiveInfo struct {
	Kind         ArchiveKind
	HostPaths    []string // absolute host dirs the archive restores (dockfin/legacy)
	Volumes      []string // named volumes the archive restores (dockfin)
	Entries      int
	Uncompressed int64
}

// ValidateOptions bounds which targets an archive may restore into.
// Empty AllowedHostPrefixes/AllowedVolumes mean "classify and check
// entry safety only" (used while streaming an upload, before the
// target fields are parsed); restore always passes both.
type ValidateOptions struct {
	AllowedHostPrefixes []string // e.g. /data/dockfin/services/<id>
	AllowedVolumes      []string // discovered + compose-candidate names
	Project             string   // volumes named <project>_* are also allowed
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// ValidateVolumeArchive streams a tar.gz and checks every entry:
// no absolute/traversal names, no device/fifo/hardlink entries,
// symlinks only relative and staying inside their own subtree,
// entry-count and uncompressed-size caps, and (when opts are set)
// host paths / volume names restricted to this resource. It does not
// extract anything.
func ValidateVolumeArchive(r io.Reader, opts ValidateOptions) (*ArchiveInfo, error) {
	counter := &countingReader{r: r}
	gz, err := gzip.NewReader(counter)
	if err != nil {
		return nil, fmt.Errorf("not a gzip archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	info := &ArchiveInfo{}
	hostSeen := map[string]struct{}{}
	volSeen := map[string]struct{}{}
	sawDockfin, sawLegacy, sawPlain := false, false, false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read archive: %w", err)
		}
		info.Entries++
		if info.Entries > maxArchiveEntries {
			return nil, fmt.Errorf("archive has too many entries (max %d)", maxArchiveEntries)
		}
		name := hdr.Name
		if name == "" || strings.ContainsAny(name, "\x00\r\n\\") || strings.HasPrefix(name, "/") {
			return nil, fmt.Errorf("archive entry %q is not a safe relative path", name)
		}
		// Reject any ".." segment before cleaning: Clean would
		// silently resolve volumes/<vol>/../../etc/passwd to a plain
		// etc/passwd entry and reclassify the archive.
		for _, seg := range strings.Split(name, "/") {
			if seg == ".." {
				return nil, fmt.Errorf("archive entry %q escapes the archive root", name)
			}
		}
		clean := path.Clean(name)
		if clean == "." {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeDir:
		case tar.TypeSymlink:
			// A symlink may only point relative and stay inside its
			// own subtree; an absolute or .. target would let a later
			// entry write through it outside the restore target.
			link := hdr.Linkname
			if link == "" || strings.HasPrefix(link, "/") || strings.Contains(link, "\\") {
				return nil, fmt.Errorf("archive symlink %q has an unsafe target", name)
			}
			for _, seg := range strings.Split(link, "/") {
				if seg == ".." {
					return nil, fmt.Errorf("archive symlink %q escapes its directory", name)
				}
			}
		default:
			return nil, fmt.Errorf("archive entry %q has a forbidden type (link/device/fifo)", name)
		}
		if hdr.Size < 0 {
			return nil, fmt.Errorf("archive entry %q has a negative size", name)
		}
		info.Uncompressed += hdr.Size
		if info.Uncompressed > MaxArchiveUncompressed {
			return nil, fmt.Errorf("archive uncompressed size exceeds %d GiB", MaxArchiveUncompressed>>30)
		}
		// Drain the entry so a truncated/corrupt stream fails here,
		// not halfway through extraction.
		if _, err := io.CopyN(io.Discard, tr, hdr.Size+1); err != nil && err != io.EOF {
			return nil, fmt.Errorf("read archive entry %q: %w", name, err)
		}

		switch {
		case clean == archiveManifestName:
			sawDockfin = true
		case clean == "host" || strings.HasPrefix(clean, "host/"):
			sawDockfin = true
			abs := "/" + strings.TrimPrefix(clean, "host/")
			if clean != "host" {
				if err := checkAllowedHostPath(abs, opts); err != nil {
					return nil, err
				}
				if top := hostRestoreRoot(abs, opts); top != "" {
					hostSeen[top] = struct{}{}
				}
			}
		case clean == "volumes" || strings.HasPrefix(clean, "volumes/"):
			sawDockfin = true
			rest := strings.TrimPrefix(clean, "volumes/")
			if rest != clean && rest != "" {
				vol, _, _ := strings.Cut(rest, "/")
				if !validDockerVolumeName(vol) {
					return nil, fmt.Errorf("archive volume name %q is invalid", vol)
				}
				if err := checkAllowedVolume(vol, opts); err != nil {
					return nil, err
				}
				volSeen[vol] = struct{}{}
			}
		case clean == "data" || strings.HasPrefix(clean, "data/dockfin/"):
			sawLegacy = true
			abs := "/" + clean
			if strings.HasPrefix(clean, "data/dockfin/") {
				if err := checkAllowedHostPath(abs, opts); err != nil {
					return nil, err
				}
				if top := hostRestoreRoot(abs, opts); top != "" {
					hostSeen[top] = struct{}{}
				}
			}
		default:
			sawPlain = true
		}
	}
	if info.Entries == 0 {
		return nil, fmt.Errorf("archive is empty")
	}
	// Zip-bomb ratio guard (compressed bytes actually read).
	if counter.n > 0 && info.Uncompressed > (1<<30) && info.Uncompressed > counter.n*200 {
		return nil, fmt.Errorf("archive compression ratio is implausible (possible zip bomb)")
	}
	kinds := 0
	for _, saw := range []bool{sawDockfin, sawLegacy, sawPlain} {
		if saw {
			kinds++
		}
	}
	if kinds > 1 {
		return nil, fmt.Errorf("archive mixes Dockfin, legacy and plain layouts")
	}
	switch {
	case sawDockfin:
		info.Kind = ArchiveDockfin
	case sawLegacy:
		info.Kind = ArchiveLegacy
	default:
		info.Kind = ArchivePlain
	}
	for p := range hostSeen {
		info.HostPaths = append(info.HostPaths, p)
	}
	for v := range volSeen {
		info.Volumes = append(info.Volumes, v)
	}
	sort.Strings(info.HostPaths)
	sort.Strings(info.Volumes)
	return info, nil
}

func checkAllowedHostPath(abs string, opts ValidateOptions) error {
	if len(opts.AllowedHostPrefixes) == 0 {
		// Classification-only pass: still confine to Dockfin trees.
		if abs == "/data" || abs == "/data/dockfin" ||
			strings.HasPrefix(abs, "/data/dockfin/services/") ||
			strings.HasPrefix(abs, "/data/dockfin/applications/") {
			return nil
		}
		return fmt.Errorf("archive host path %q is outside the resource trees", abs)
	}
	for _, prefix := range opts.AllowedHostPrefixes {
		if abs == prefix || strings.HasPrefix(abs, prefix+"/") ||
			strings.HasPrefix(prefix, abs+"/") {
			return nil
		}
	}
	return fmt.Errorf("archive host path %q does not belong to this resource", abs)
}

// hostRestoreRoot returns the allowed prefix an entry belongs to (the
// directory that gets merge-restored), or "" for parent entries.
func hostRestoreRoot(abs string, opts ValidateOptions) string {
	for _, prefix := range opts.AllowedHostPrefixes {
		if abs == prefix || strings.HasPrefix(abs, prefix+"/") {
			return prefix
		}
	}
	if len(opts.AllowedHostPrefixes) == 0 {
		// data/dockfin/(services|applications)/<id>[/...]
		parts := strings.Split(abs, "/")
		if len(parts) >= 5 && parts[1] == "data" && parts[2] == "dockfin" &&
			(parts[3] == "services" || parts[3] == "applications") {
			return "/" + strings.Join(parts[1:5], "/")
		}
	}
	return ""
}

func checkAllowedVolume(vol string, opts ValidateOptions) error {
	if len(opts.AllowedVolumes) == 0 && opts.Project == "" {
		return nil // classification-only pass
	}
	for _, allowed := range opts.AllowedVolumes {
		if vol == allowed {
			return nil
		}
	}
	if opts.Project != "" && strings.HasPrefix(vol, opts.Project+"_") {
		return nil
	}
	return fmt.Errorf("archive volume %q does not belong to this resource", vol)
}

// ValidateRemoteVolumeArchive decrypts (when encrypted) and validates
// an archive already on the remote host, streaming it through the
// control plane in bounded memory. Nothing is extracted.
func ValidateRemoteVolumeArchive(client *ssh.Client, archivePath string, opts ValidateOptions) (*ArchiveInfo, error) {
	if client == nil {
		return nil, fmt.Errorf("ssh client is nil")
	}
	if !underBackupsDir(filepathDir(archivePath)) || !safeDumpLeaf(filepathBase(archivePath)) {
		return nil, fmt.Errorf("invalid archive path")
	}
	plainPath, cleanup, err := decryptRemoteForRestore(client, archivePath, aadVolumeBackup)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	return validateRemotePlain(client, plainPath, opts)
}

func validateRemotePlain(client *ssh.Client, plainPath string, opts ValidateOptions) (*ArchiveInfo, error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	stdout, err := sess.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var errBuf strings.Builder
	sess.Stderr = &errBuf
	if err := sess.Start("cat " + shellQuote(plainPath)); err != nil {
		return nil, err
	}
	info, verr := ValidateVolumeArchive(stdout, opts)
	// Drain so the remote cat can finish even when validation failed
	// early; the file is bounded by the backup dir it lives in.
	_, _ = io.Copy(io.Discard, stdout)
	werr := sess.Wait()
	if verr != nil {
		return nil, verr
	}
	if werr != nil {
		return nil, fmt.Errorf("read remote archive: %v %s", werr, strings.TrimSpace(errBuf.String()))
	}
	return info, nil
}

// RestoreOptions controls RestoreVolumeArchive.
type RestoreOptions struct {
	ValidateOptions
	// TargetVolume receives a plain (bare-contents) archive. Required
	// for plain archives; must be an allowed volume.
	TargetVolume string
}

func restoreVolumeArchiveCmd(plainPath string, info *ArchiveInfo, opts RestoreOptions) (string, error) {
	dir := filepathDir(plainPath)
	if !underBackupsDir(dir) || !safeDumpLeaf(filepathBase(plainPath)) {
		return "", fmt.Errorf("invalid archive path")
	}
	var b strings.Builder
	b.WriteString("set -eu; umask 077; ")
	fmt.Fprintf(&b, "stage=$(mktemp -d %s/.restore-XXXXXX); trap 'rm -rf \"$stage\"' EXIT INT TERM; ", shellQuote(dir))
	// Extract only into the empty staging dir. --no-same-permissions
	// keeps modes sane under umask; ownership is preserved (root) so
	// database volume files keep their uid/gid. Setuid/setgid/sticky
	// bits are stripped afterwards regardless.
	fmt.Fprintf(&b, "tar xzf %s -C \"$stage\" --no-same-permissions; ", shellQuote(plainPath))
	b.WriteString("find \"$stage\" -perm /7000 -exec chmod a-st {} + 2>/dev/null || true; ")

	restoreVolume := func(vol, srcRel string) error {
		if !validDockerVolumeName(vol) {
			return fmt.Errorf("invalid volume name %q", vol)
		}
		if err := checkAllowedVolume(vol, opts.ValidateOptions); err != nil {
			return err
		}
		// Create the volume if a disaster removed it, labelled so
		// future discovery/backups see it as this project's.
		if opts.Project != "" {
			fmt.Fprintf(&b, "docker volume create --label %s %s >/dev/null; ",
				shellQuote("com.docker.compose.project="+opts.Project), shellQuote(vol))
		}
		// Clear then copy: a true restore, not a merge. The helper
		// mounts only this volume (rw) and the staged contents (ro).
		inner := "rm -rf /data/* /data/.[!.]* /data/..?*; cp -a /src/. /data/"
		fmt.Fprintf(&b, "docker run --rm -v %s:/data -v \"$stage\"%s:/src:ro alpine:3.21 sh -c %s; ",
			shellQuote(vol), shellQuote(srcRel), shellQuote(inner))
		return nil
	}

	switch info.Kind {
	case ArchivePlain:
		if opts.TargetVolume == "" {
			return "", fmt.Errorf("plain volume archive requires a target volume")
		}
		if err := restoreVolume(opts.TargetVolume, ""); err != nil {
			return "", err
		}
	case ArchiveDockfin, ArchiveLegacy:
		for _, hostPath := range info.HostPaths {
			if err := validArchiveHostPath(hostPath); err != nil {
				return "", err
			}
			src := "$stage/host" + hostPath
			if info.Kind == ArchiveLegacy {
				src = "$stage" + hostPath
			}
			// Merge-restore host dirs (never delete-then-copy: a
			// partial archive must not wipe the compose file/.env).
			// Refuse a symlinked destination root.
			// Purge symlinks already in the destination first: a
			// planted link (uploads -> /etc) would otherwise make
			// the merge copy write through it outside the resource.
			fmt.Fprintf(&b, "if [ -d %s ]; then test ! -L %s; mkdir -p %s; find %s -type l -exec rm -f {} + 2>/dev/null || true; cp -a %s/. %s/; fi; ",
				`"`+src+`"`, shellQuote(hostPath), shellQuote(hostPath), shellQuote(hostPath),
				`"`+src+`"`, shellQuote(hostPath))
		}
		for _, vol := range info.Volumes {
			if err := restoreVolume(vol, "/volumes/"+vol); err != nil {
				return "", err
			}
		}
		if len(info.HostPaths) == 0 && len(info.Volumes) == 0 {
			return "", fmt.Errorf("archive contains nothing restorable for this resource")
		}
	default:
		return "", fmt.Errorf("unknown archive kind %q", info.Kind)
	}
	b.WriteString("true")
	return b.String(), nil
}

// RestoreVolumeArchive validates then restores an archive on the
// remote host. Callers stop the stack first (after their own
// validation pass, so a bad archive never causes downtime); this
// re-validates immediately before extraction.
func RestoreVolumeArchive(client *ssh.Client, archivePath string, opts RestoreOptions) (*ArchiveInfo, error) {
	if client == nil {
		return nil, fmt.Errorf("ssh client is nil")
	}
	if !underBackupsDir(filepathDir(archivePath)) || !safeDumpLeaf(filepathBase(archivePath)) {
		return nil, fmt.Errorf("invalid archive path")
	}
	plainPath, cleanup, err := decryptRemoteForRestore(client, archivePath, aadVolumeBackup)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	info, err := validateRemotePlain(client, plainPath, opts.ValidateOptions)
	if err != nil {
		return nil, err
	}
	cmd, err := restoreVolumeArchiveCmd(plainPath, info, opts)
	if err != nil {
		return nil, err
	}
	if _, errOut, err := sshx.Run(client, cmd); err != nil {
		return info, fmt.Errorf("restore volume archive: %v %s", err, strings.TrimSpace(errOut))
	}
	return info, nil
}
