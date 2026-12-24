package backup

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

// S3Creds holds decrypted S3 connection details.
type S3Creds struct {
	Endpoint  string
	Bucket    string
	Region    string
	AccessKey string
	SecretKey string
	PathStyle bool
}

// UploadRemoteToS3 uploads a dump already on the remote host to S3 via minio/mc.
func s3UploadCmd(remotePath, objectKey string, c S3Creds) (string, error) {
	if c.Endpoint == "" || c.Bucket == "" || c.AccessKey == "" || c.SecretKey == "" {
		return "", fmt.Errorf("incomplete s3 credentials")
	}
	// A bucket or key containing "/" or ".." would redirect the upload to a
	// different bucket/prefix than the one recorded for this backup.
	if strings.ContainsAny(c.Bucket, "/\\") || strings.Contains(c.Bucket, "..") {
		return "", fmt.Errorf("invalid s3 bucket")
	}
	objectKey = strings.TrimPrefix(objectKey, "/")
	if objectKey == "" {
		return "", fmt.Errorf("invalid s3 object key")
	}
	for _, seg := range strings.Split(objectKey, "/") {
		if seg == ".." || seg == "" {
			return "", fmt.Errorf("invalid s3 object key")
		}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
	scheme := "https"
	rest := endpoint
	lower := strings.ToLower(endpoint)
	if strings.HasPrefix(lower, "http://") {
		scheme = "http"
		rest = endpoint[len("http://"):]
	} else if strings.HasPrefix(lower, "https://") {
		rest = endpoint[len("https://"):]
	}
	// Embedded userinfo, query, or whitespace would corrupt the MC_HOST URL
	// (and could point credentials at a different host than configured).
	if rest == "" || strings.ContainsAny(rest, "@?# \t\r\n\\") {
		return "", fmt.Errorf("invalid s3 endpoint")
	}
	mcHost := fmt.Sprintf("%s://%s:%s@%s", scheme, url.PathEscape(c.AccessKey), url.PathEscape(c.SecretKey), rest)
	// remotePath must stay under the mounted backup root; a ".." segment
	// would upload files from outside it (e.g. the mc container's /etc).
	rel := strings.TrimPrefix(remotePath, "/data/dockfin/backups/")
	if rel == remotePath || rel == "" {
		return "", fmt.Errorf("backup path outside backup directory")
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." || seg == "" {
			return "", fmt.Errorf("invalid backup path")
		}
	}
	return fmt.Sprintf(
		`docker run --rm -v /data/dockfin/backups:/backups:ro -e MC_HOST_dockfin=%s minio/mc:RELEASE.2024-11-17T19-35-25Z cp /backups/%s dockfin/%s/%s`,
		shellQuote(mcHost), shellQuote(rel), shellQuote(c.Bucket), shellQuote(objectKey),
	), nil
}

func UploadRemoteToS3(client *ssh.Client, remotePath, objectKey string, c S3Creds) error {
	// Replicas must only ever hold ciphertext. A plaintext file here is
	// a legacy backup or an encryption failure; refuse rather than
	// silently shipping tenant data to object storage in the clear.
	if EncryptionEnabled() {
		enc, err := remoteIsEncrypted(client, remotePath)
		if err != nil {
			return fmt.Errorf("check backup encryption before s3 upload: %w", err)
		}
		if !enc {
			return fmt.Errorf("refusing to upload unencrypted backup to s3; re-run the backup so it is encrypted")
		}
	}
	cmd, err := s3UploadCmd(remotePath, objectKey, c)
	if err != nil {
		return err
	}
	_, errOut, err := sshx.Run(client, cmd)
	if err != nil {
		return fmt.Errorf("s3 upload: %v %s", err, errOut)
	}
	return nil
}

var s3CredentialRE = regexp.MustCompile(`://[^/\s]*@`)

// RedactS3Message removes embedded S3 credentials from an upload error.
func RedactS3Message(msg string) string {
	msg = s3CredentialRE.ReplaceAllString(msg, "://")
	msg = strings.TrimSpace(msg)
	if len(msg) > 500 {
		msg = strings.ToValidUTF8(msg[:500], "")
	}
	return msg
}

// s3DownloadCmd builds the mc command that copies an object back onto
// the remote host. Validation mirrors s3UploadCmd: the destination must
// stay under the backup root and the object key must not traverse.
func s3DownloadCmd(objectKey, remotePath string, c S3Creds) (string, error) {
	// Reuse the upload validation by building its command first; the
	// checks (bucket, key, endpoint, path) are identical.
	if _, err := s3UploadCmd(remotePath, objectKey, c); err != nil {
		return "", err
	}
	rel := strings.TrimPrefix(remotePath, "/data/dockfin/backups/")
	dir := filepathDir(remotePath)
	endpoint := strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
	scheme := "https"
	rest := endpoint
	lower := strings.ToLower(endpoint)
	if strings.HasPrefix(lower, "http://") {
		scheme = "http"
		rest = endpoint[len("http://"):]
	} else if strings.HasPrefix(lower, "https://") {
		rest = endpoint[len("https://"):]
	}
	mcHost := fmt.Sprintf("%s://%s:%s@%s", scheme, url.PathEscape(c.AccessKey), url.PathEscape(c.SecretKey), rest)
	// Download to a temp name in the same directory and rename, so a
	// failed/partial download never clobbers a good local backup and
	// the restored file is 0600 from the moment it lands.
	tmpRel := rel + ".s3-dl-tmp"
	return fmt.Sprintf(
		`umask 077 && mkdir -p %s && rm -f %s && docker run --rm -v /data/dockfin/backups:/backups -e MC_HOST_dockfin=%s minio/mc:RELEASE.2024-11-17T19-35-25Z cp dockfin/%s/%s /backups/%s && chmod 600 %s && mv -f %s %s`,
		shellQuote(dir), shellQuote(remotePath+".s3-dl-tmp"), shellQuote(mcHost), shellQuote(c.Bucket), shellQuote(strings.TrimPrefix(objectKey, "/")),
		shellQuote(tmpRel), shellQuote(remotePath+".s3-dl-tmp"), shellQuote(remotePath+".s3-dl-tmp"), shellQuote(remotePath),
	), nil
}

// DownloadRemoteFromS3 copies a backup object from S3 onto the remote
// host at remotePath (under /data/dockfin/backups). The downloaded
// file is whatever was uploaded — normally Dockfin-encrypted; the
// restore paths decrypt and authenticate it before use.
func DownloadRemoteFromS3(client *ssh.Client, objectKey, remotePath string, c S3Creds) error {
	if client == nil {
		return fmt.Errorf("ssh client is nil")
	}
	cmd, err := s3DownloadCmd(objectKey, remotePath, c)
	if err != nil {
		return err
	}
	if _, errOut, err := sshx.Run(client, cmd); err != nil {
		remoteRemove(client, remotePath+".s3-dl-tmp")
		return fmt.Errorf("s3 download: %v %s", err, RedactS3Message(errOut))
	}
	return nil
}
