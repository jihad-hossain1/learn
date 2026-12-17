# Lesson 1.2: Installation & Setup

> **Level:** Beginner · **Time:** about 45 minutes · **Needs:** Lesson 1.1, a Linux machine (these steps are written for Fedora)

## What you'll learn

1. Three ways to run PostgreSQL, and which one to choose
2. Running PostgreSQL 18 with Docker or Podman, plus a reusable `compose.yaml`
3. Installing it natively on Fedora with `dnf` (the alternative)
4. Installing the `psql` client and connecting for the first time
5. Connection parameters, connection strings and saved passwords
6. Creating ShopNest's first role and database
7. GUI clients (pgAdmin, DBeaver, VS Code)
8. Fixing the most common setup errors

---

## 1. The ShopNest problem

Before you can design a single table, ShopNest needs a database server. The team wants:

- The **same PostgreSQL version** on every developer's laptop, so "works on my machine" stops happening
- A server that's **easy to reset** after you break things while learning
- Data that **survives restarts**
- A dedicated **app user** instead of doing everything as the superuser

---

## 2. Choosing how to run PostgreSQL

| Option | Good | Not so good | Use it for |
|--------|------|-------------|------------|
| **A. Docker or Podman container** ⭐ | Any version in one command, isolated, easy to delete and recreate | Needs Docker or Podman, plus some container basics | **Learning and development (this guide)** |
| **B. Native install (`dnf`)** | Runs like a normal system service, no container layer | One version at a time, more steps to reset | A dev machine where you don't want containers |
| **C. Managed cloud** (Supabase, Neon, AWS RDS) | Nothing to install, backups done for you | Needs internet, limited free tiers, less control | Later, for deployments |

**This guide uses Option A** with **PostgreSQL 18**. All the SQL works the same with Option B.

---

## 3. Option A: PostgreSQL in a container (recommended)

### 3.1 Docker or Podman?

Fedora ships with **Podman**, which works as a drop-in replacement for Docker. Check what you have:

```bash
docker --version   # Docker
podman --version   # Podman (installed by default on Fedora)
```

If you have neither:

```bash
sudo dnf install -y podman podman-compose
```

> In this lesson, wherever you see `docker`, you can type `podman` instead. The commands are the same.

### 3.2 Quick start: a single command

```bash
docker run -d \
  --name pg \
  -e POSTGRES_PASSWORD=postgres \
  -p 5432:5432 \
  -v pgdata:/var/lib/postgresql \
  postgres:18
```

| Part | Meaning |
|------|---------|
| `-d` | Run in the background |
| `--name pg` | Name the container `pg` |
| `-e POSTGRES_PASSWORD=...` | Set the superuser (`postgres`) password. **Required.** |
| `-p 5432:5432` | Map port 5432 on your machine to port 5432 in the container |
| `-v pgdata:/var/lib/postgresql` | Store data in a named volume so it **survives** container removal |
| `postgres:18` | The official image, major version 18 |

> ⚠️ **A change in PostgreSQL 18:** the image now expects the volume to be mounted at `/var/lib/postgresql`, not `/var/lib/postgresql/data` as in version 17 and earlier. Older tutorials use the old path. Use the path shown above.

Check that it's running:

```bash
docker ps                 # STATUS should say "Up"
docker logs pg | tail -5  # look for: "database system is ready to accept connections"
```

### 3.3 Better: a `compose.yaml` file

A single long command is easy to forget. Put the setup in a file instead. In your learning folder, create `compose.yaml`:

```yaml
services:
  db:
    image: postgres:18
    container_name: shopnest-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: postgres          # superuser name
      POSTGRES_PASSWORD: postgres      # dev only! never use this in production
      POSTGRES_DB: postgres            # default database
      TZ: UTC
    ports:
      - "5432:5432"
    volumes:
      - shopnest_pgdata:/var/lib/postgresql
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres"]
      interval: 5s
      timeout: 3s
      retries: 10

volumes:
  shopnest_pgdata:
```

> If you already started the `pg` container from section 3.2, remove it first (`docker rm -f pg`). Both containers want port 5432.

Commands you'll use every day:

```bash
docker compose up -d        # start (podman: podman-compose up -d)
docker compose ps           # status; wait for "healthy"
docker compose logs -f db   # follow the logs (Ctrl+C to stop following)
docker compose stop         # stop the server, keep the data
docker compose start        # start it again
docker compose down         # remove the container, KEEP the data (the volume stays)
docker compose down -v      # remove the container AND the data (full reset!)
```

> 💡 **Learning tip:** `down -v` followed by `up -d` gives you a brand-new database in seconds. Don't be afraid to break things.

### 3.4 Open `psql` inside the container

The image already includes `psql`:

```bash
docker exec -it shopnest-db psql -U postgres
```

You should see:

```
psql (18.x)
Type "help" for help.

postgres=#
```

You're in. The `#` in the prompt means you're a **superuser**. Ordinary users see `>`. Skip ahead to [section 5](#5-your-first-connection).

---

## 4. Option B: native install on Fedora

Skip this section if you used containers.

### 4.1 Install and start the server

```bash
# See which version Fedora provides
dnf info postgresql-server | grep -E "Version|Name"

# Install the server, the client and the extras
sudo dnf install -y postgresql-server postgresql-contrib

# Create the data directory (only once)
sudo postgresql-setup --initdb

# Start now, and start automatically on every boot
sudo systemctl enable --now postgresql
systemctl status postgresql      # should say "active (running)"
```

> Fedora's packages may be one or two major versions behind 18. That's fine for this guide. If you need the newest version, use the official PGDG repository from postgresql.org/download/linux/redhat, or just use a container.

### 4.2 The first login (peer authentication)

On a native install, the `postgres` database user has **no password**. Instead, PostgreSQL trusts the operating system user with the same name. This is called **peer** authentication:

```bash
sudo -iu postgres psql
```

Set a password so you can also log in over TCP:

```sql
ALTER USER postgres PASSWORD 'postgres';
```

### 4.3 Allow password logins over TCP

By default, Fedora only allows `ident` authentication for TCP connections, which rejects password logins from tools like DBeaver. Find the config file and edit it:

```bash
sudo -iu postgres psql -c "SHOW hba_file;"
# usually /var/lib/pgsql/data/pg_hba.conf
sudo nano /var/lib/pgsql/data/pg_hba.conf
```

Change the `host` lines from `ident` to `scram-sha-256`:

```
# TYPE  DATABASE  USER  ADDRESS        METHOD
local   all       all                  peer
host    all       all   127.0.0.1/32   scram-sha-256
host    all       all   ::1/128        scram-sha-256
```

Reload the config:

```bash
sudo systemctl reload postgresql
```

We'll study `pg_hba.conf` properly in Lesson 13.3. For now: **`peer`** = "trust the operating system user name", **`scram-sha-256`** = "ask for a password".

---

## 5. Your first connection

### 5.1 Install `psql` on your machine (recommended even if you use containers)

```bash
sudo dnf install -y postgresql    # the client only, no server
psql --version
```

Connecting from your own machine is how your app will connect, so practise it this way.

### 5.2 The connection parameters

Every client needs the same five things:

| Parameter | `psql` flag | Environment variable | Our value |
|-----------|-------------|---------------------|-----------|
| Host | `-h` | `PGHOST` | `localhost` |
| Port | `-p` | `PGPORT` | `5432` |
| User | `-U` | `PGUSER` | `postgres` |
| Database | `-d` | `PGDATABASE` | `postgres` |
| Password | (asked for) | `PGPASSWORD` | `postgres` |

Three equivalent ways to connect:

```bash
# 1. Flags
psql -h localhost -p 5432 -U postgres -d postgres

# 2. A connection URI (the format your Node.js app will use)
psql "postgresql://postgres:postgres@localhost:5432/postgres"
#             scheme://user:password@host:port/database

# 3. Environment variables
export PGHOST=localhost PGPORT=5432 PGUSER=postgres PGDATABASE=postgres
psql      # asks for the password
```

### 5.3 Your first queries

```sql
SELECT version();             -- which PostgreSQL version?
SELECT current_user;          -- who am I?
SELECT current_database();    -- where am I?
SELECT now();                 -- server time (timestamptz)
SHOW server_version;
SHOW data_directory;          -- where the files live (Lesson 1.1's $PGDATA)
SHOW port;
```

Things to know about the prompt:
- Every SQL statement **ends with `;`**. Without it, `psql` waits and the prompt changes to `postgres-#`. Type `;` and press Enter.
- Exit with `\q` or Ctrl+D.
- You'll learn all the `\` commands in Lesson 1.3.

---

## 6. ShopNest setup: an app role and a database

**Rule:** never let your application connect as `postgres`. The superuser can do *anything*, including drop every database. Create a dedicated role instead.

Connect as the superuser and run:

```sql
-- 1. A login role for the ShopNest app
CREATE ROLE shopnest_app WITH LOGIN PASSWORD 'shopnest_dev_pw';

-- 2. A development database owned by that role
CREATE DATABASE shopnest_dev OWNER shopnest_app;

-- 3. Check
\du          -- list roles
\l           -- list databases; shopnest_dev should show owner shopnest_app
```

Now connect **as the app role**:

```bash
psql "postgresql://shopnest_app:shopnest_dev_pw@localhost:5432/shopnest_dev"
```

The prompt now ends in `>`, not `#`, because you're no longer a superuser. 👍

### 6.1 A smoke test

Make sure the role can create, write, read and drop objects:

```sql
CREATE TABLE hello (
    id         int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    message    text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO hello (message) VALUES ('ShopNest is alive!');

SELECT * FROM hello;
--  id |      message       |          created_at
-- ----+--------------------+-------------------------------
--   1 | ShopNest is alive! | 2026-12-17 06:00:00.123+00

DROP TABLE hello;
```

If all four statements succeeded, your setup is complete.

### 6.2 Save the password with `~/.pgpass` (optional, but handy)

So you don't have to type the password every time:

```bash
echo "localhost:5432:shopnest_dev:shopnest_app:shopnest_dev_pw" >> ~/.pgpass
chmod 600 ~/.pgpass       # required! psql ignores the file if others can read it
psql -h localhost -U shopnest_app -d shopnest_dev   # no password prompt
```

Format: `host:port:database:user:password`. Use `*` as a wildcard in any field.

---

## 7. GUI clients (optional)

`psql` is the main tool in this guide, because it's always available, it's what interviewers expect, and it's what you'll have on a production server. A GUI is still nice for browsing data.

| Tool | Install on Fedora | Notes |
|------|-------------------|-------|
| **DBeaver Community** | `flatpak install flathub io.dbeaver.DBeaverCommunity` | Works with many databases, good data editor and ER diagrams |
| **pgAdmin 4** | `flatpak install flathub org.pgadmin.pgadmin4`, or run it in a container | The official PostgreSQL GUI |
| **VS Code** | The "PostgreSQL" extension by Microsoft, or SQLTools | Write queries next to your code |

The connection settings are the same in every tool: host `localhost`, port `5432`, database `shopnest_dev`, user `shopnest_app`, password `shopnest_dev_pw`.

---

## 8. Troubleshooting

| Error | Cause | Fix |
|-------|-------|-----|
| `connection refused ... port 5432` | The server isn't running, or the port isn't mapped | `docker compose ps` / `systemctl status postgresql`. Check `-p 5432:5432`. |
| `bind: address already in use` (when starting the container) | Something else is already using port 5432, often a native PostgreSQL | `sudo ss -ltnp \| grep 5432`, then stop the other one, or map a different port: `"5433:5432"` and connect with `-p 5433` |
| `password authentication failed for user "..."` | Wrong password, **or** the volume was created earlier with a different password | `POSTGRES_PASSWORD` only applies when the volume is **first** created. For a dev setup, reset with `docker compose down -v`. |
| `Peer authentication failed for user "postgres"` | Native install: your Linux user isn't `postgres` | Use `sudo -iu postgres psql`, or connect over TCP with `-h localhost` |
| `Ident authentication failed` | Native install: `pg_hba.conf` still says `ident` | Follow section 4.3 |
| `database "shopnest_app" does not exist` | You didn't pass `-d`, so `psql` used a database named after the user | Add `-d shopnest_dev` |
| `role "jihad" does not exist` | You didn't pass `-U`, so `psql` used your Linux user name | Add `-U postgres` or `-U shopnest_app` |
| `permission denied` on a bind-mounted folder (Podman) | SELinux labels on Fedora | Use a named volume (as shown above), or add `:Z` to the bind mount: `./data:/var/lib/postgresql:Z` |
| The container keeps restarting with an error about the data directory | An old data volume from PostgreSQL 17 or earlier | Use a new volume name, or `down -v` (dev only) |

Two habits that solve most problems:

```bash
docker compose logs db --tail 50      # container: read the server log
journalctl -u postgresql -n 50        # native: read the server log
pg_isready -h localhost -p 5432       # "accepting connections"?
```

---

## 9. Common mistakes

| ❌ Mistake | ✅ Do this instead |
|-----------|-------------------|
| Running the app as `postgres` | Use a dedicated role (`shopnest_app`) |
| Running a container without `-v` | You lose all data when the container is removed. Always use a volume. |
| Changing `POSTGRES_PASSWORD` and expecting it to apply | It only applies when the volume is first created. Use `ALTER USER ... PASSWORD`, or reset the volume. |
| Using `postgres:latest` | Pin the version (`postgres:18`) so upgrades happen on purpose |
| Committing real passwords to Git | Dev passwords are fine locally. Use `.env` files or secrets for anything real. |
| Mixing up `psql` (the client) and `postgres` (the server) | `psql` connects *to* the server. They're separate programs. |

---

## 10. Exercises

**Q1.** Start PostgreSQL with your `compose.yaml` and show the server version **without** opening an interactive `psql` session. (Hint: `psql -c`.)

**Q2.** Write the connection URI for user `shopnest_app`, password `shopnest_dev_pw`, host `localhost`, port `5433`, database `shopnest_test`.

**Q3.** Create a second database, `shopnest_test`, also owned by `shopnest_app`. Then list all databases with one command run from your terminal.

**Q4.** Prove that your data survives a container restart. Create a table with one row, run `docker compose down` (**without** `-v`), then `up -d`, and query the row again. Then explain what would happen with `down -v`.

**Q5.** As `shopnest_app`, try `CREATE DATABASE hack;`. What happens, and why is that a good thing?

**Q6.** You run `psql` with no flags and get `FATAL: role "jihad" does not exist`. Explain why, and give two different fixes.

---

### Solutions

<details>
<summary>Click to show</summary>

**A1.**
```bash
docker compose up -d
psql "postgresql://postgres:postgres@localhost:5432/postgres" -c "SELECT version();"
# or, inside the container:
docker exec -it shopnest-db psql -U postgres -c "SHOW server_version;"
```

**A2.**
```
postgresql://shopnest_app:shopnest_dev_pw@localhost:5433/shopnest_test
```

**A3.**
```bash
psql -h localhost -U postgres -c "CREATE DATABASE shopnest_test OWNER shopnest_app;"
psql -h localhost -U postgres -l        # -l lists databases and exits
```

**A4.**
```bash
psql -h localhost -U shopnest_app -d shopnest_dev \
  -c "CREATE TABLE persist_test(x int); INSERT INTO persist_test VALUES (42);"
docker compose down
docker compose up -d
psql -h localhost -U shopnest_app -d shopnest_dev -c "SELECT * FROM persist_test;"   # 42 ✅
```
The data lives in the **named volume** `shopnest_pgdata`, not inside the container. `down` removes only the container. `down -v` also deletes the volume, so the table and the data are gone, and the server starts from scratch, empty, using the env passwords again.

**A5.**
```
ERROR:  permission denied to create database
```
`shopnest_app` doesn't have the `CREATEDB` privilege. That's the **principle of least privilege**: if the app is ever compromised, for example through SQL injection, the attacker can only do what the app role is allowed to do.

**A6.** Without `-U`, `psql` uses your **Linux user name** (`jihad`) as the database role, and no role with that name exists.
Fix 1: pass the user, `psql -U postgres -h localhost`.
Fix 2: set `export PGUSER=postgres` (and `PGHOST=localhost`) in your shell.
(Fix 3: create a role named `jihad`: `CREATE ROLE jihad LOGIN SUPERUSER;`. This is fine for a local dev machine.)

</details>

---

## Summary

- **Containers** are the easiest way to learn: you get a pinned version (`postgres:18`), reset with `down -v`, and keep data in a **named volume**.
- PostgreSQL 18 images mount the volume at **`/var/lib/postgresql`**.
- On a **native Fedora install**, you use `postgresql-setup --initdb` and `systemctl`, and `pg_hba.conf` decides `peer`, `ident` or password authentication.
- Every client needs **host, port, user, database and password**, given as flags, a URI or `PG*` environment variables.
- ShopNest now has a **least-privilege app role** (`shopnest_app`) and its own **database** (`shopnest_dev`).

**Next:** [Lesson 1.3: psql Essentials](3_psql_essentials.md). You'll learn the backslash commands that make `psql` fast to work in.
