Files in this directory are mounted as Docker secrets into the one-shot `migrate` job only.
Create them on the server (they are git-ignored); `chmod 700 secrets; chmod 644 secrets/*`
(the directory permission is the access control; the container user is non-root).

- `migrate_database_url`  one line, the OWNER/migrator DSN, e.g.
  `postgres://livento_migrator:PASSWORD@DB_HOST:5432/livento?sslmode=verify-full&sslrootcert=/run/secrets/db_ca_pem`
- `db-ca.pem`             CA certificate (PEM) of the DB server; an empty file is fine when not needed.
