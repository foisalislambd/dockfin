# Database import and restore

Databases have a **Backups** tab with backup history, scheduled backups,
restore, and import.

## Import a dump (small files)

Database → **Backups → Import backup**: choose the file, optionally tick
**Restore immediately**, and import. Accepted today:

- PostgreSQL: `.sql` (psql) or custom-format `.dump` / `.backup` (pg_restore)
- MySQL / MariaDB: `.sql`

Panel uploads stream up to **2 GiB** (multipart). Imported files are stored under
`/data/dockfin/backups` on the server and appear in the backup history, where
they can be restored later.

## Import a large dump

For anything bigger, copy the dump to the server and restore it straight
into the database container. Find the container name first (database ID is in
the panel URL / details):

```bash
ssh root@SERVER_IP
docker ps --filter name=dockfin-db- --format '{{.Names}}'
```

PostgreSQL:

```bash
# from your machine
scp dump.sql root@SERVER_IP:/tmp/dump.sql

# on the server (replace names/user/db with yours)
docker exec -i dockfin-db-<database-uuid> \
  psql -U <user> -d <database> < /tmp/dump.sql

# custom-format dump instead:
docker exec -i dockfin-db-<database-uuid> \
  pg_restore -U <user> -d <database> --clean --if-exists < /tmp/dump.dump
```

MySQL / MariaDB:

```bash
docker exec -i dockfin-db-<database-uuid> \
  mysql -u <user> -p'<password>' <database> < /tmp/dump.sql
```

MongoDB:

```bash
docker exec -i dockfin-db-<database-uuid> \
  mongorestore --archive --drop < /tmp/dump.archive
```

Take a backup of the current database first (**Run backup now**) — a restore
overwrites live data. Delete the dump from `/tmp` afterwards; it contains
your data in plain text.

Creating a dump on the old server:

```bash
pg_dump -U <user> -d <database> > dump.sql
# or custom format (smaller, parallel restore):
pg_dump -Fc -U <user> -d <database> > dump.dump
mysqldump -u <user> -p <database> > dump.sql
mongodump --archive > dump.archive
```

## Restore a backup

In **Backup history**, click **Restore** on a finished backup and confirm.
The dump is restored into the running database. Scheduled backups and S3
copies are covered in [Backups](backups.md).

## Connection details for your app

Apps on the same server reach the database over the Docker network — use the
internal hostname shown in the database details, not a public domain. Only
publish a public port (**Configuration → Publish port**) when something
outside the server must connect, and protect it with a strong password and
firewall rules.
