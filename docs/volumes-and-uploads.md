# Volumes and uploads

Container filesystems are disposable: a redeploy replaces the container and
everything written outside a volume is gone. User uploads, generated files,
and database data must live on a volume.

## Applications and databases

**Persistent Storage** → add a mount:

- **Name** — e.g. `uploads`
- **Mount path** — where the app expects it, e.g. `/app/uploads`
- **Host path** — leave empty to store it in the resource's own directory on
  the server, or set an absolute host path for a bind mount.
- **File mount** — mount a single file (config, certificate) with editable
  content instead of a directory.

Mounts apply on the next deploy/start. Removing a mount asks for
confirmation; files already on the host are **not** deleted, the container
just loses the path.

Typical uploads setup:

```text
Name: uploads   Mount path: /app/uploads   Host path: (empty)
```

Point the app at that directory (`UPLOAD_DIR=/app/uploads`) and serve files
through the app or its API domain.

## Compose stacks and services

Volumes come from the Compose file and are listed read-only in
**Persistent Storage**. Declare named volumes and mount them where needed:

```yaml
services:
  api:
    volumes:
      - uploads:/app/uploads
  worker:
    volumes:
      - uploads:/app/uploads   # same volume, shared files
volumes:
  uploads:
```

To change mounts, edit the Compose file (**General**) and redeploy. A volume
shared by API and worker is the standard shape for upload + processing
(OCR, thumbnails, exports).

## Moving existing uploads in

Copy files into the volume from the server:

```bash
ssh root@SERVER_IP
docker volume ls | grep uploads
# find the mountpoint, then copy and fix ownership
docker volume inspect <volume-name> --format '{{.Mountpoint}}'
rsync -av ./uploads/ root@SERVER_IP:<mountpoint>/
```

Or copy through a running container:

```bash
docker cp ./uploads/. <container>:/app/uploads/
```

Check ownership afterwards — files must be readable by the user the app runs
as (`docker exec <container> ls -la /app/uploads`).

## Backups

Volumes are only safe with backups. Application/service volume backups and
database backups: [Backups](backups.md). For uploads that must survive
anything, prefer S3-compatible object storage in the app itself and keep the
volume as a cache.
