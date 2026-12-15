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
