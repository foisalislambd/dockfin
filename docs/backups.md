# Backups

Back up three things: databases, volumes (uploads), and Dockfin itself.

## Database backups

Database → **Backups**:

- **Run backup now** — immediate dump to `/data/dockfin/backups` on the server.
- **Scheduled backups** — cron schedule, retention (how many to keep), and
  optional S3 destinations. Add S3 under **Storages** first; a schedule can
  copy to several S3 destinations.
- **Restore** — from backup history, with confirmation.
- **Import** — bring a dump from elsewhere. See
  [Database import and restore](database-import-restore.md).

A backup that only lives on the same server does not survive losing the
server. Send scheduled backups to S3 (or another off-server target).

## Application and service volume backups

Applications and services have volume/dir backups in their **Backups**
section: run now, schedule, restore (untar over the volume), and copy to S3.
Use these for uploads volumes. Back up the database and the uploads volume
on the same schedule so they match after a restore.

## Instance backup (Dockfin itself)

**Settings → Backup** exports the control plane (projects, resources, env
vars, settings). Restore asks you to type `RESTORE`.

Also keep `/data/dockfin/.env` from the install server somewhere encrypted
and off-server: it holds `DOCKFIN_MASTER_KEY`, without which stored secrets
cannot be decrypted. See [PRODUCTION.md](PRODUCTION.md).

## Test your restore

A backup you have never restored is a guess. Restore into a throwaway
database/resource once, check the data, then delete it.
