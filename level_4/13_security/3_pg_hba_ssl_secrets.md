# Lesson 13.3: pg_hba.conf, SSL & Secrets

> **Level:** Production · **Time:** about 75 minutes · **Needs:** Lessons 1.2 (Docker, `compose.yaml`, `~/.pgpass`), 1.4 (roles), 13.1 (`shopnest_web`, `shopnest_jobs`, `shopnest_admin`, `report_user`)

## What you'll learn

1. The **four gates** a connection passes before roles and RLS even matter: the network, `pg_hba.conf`, authentication, and TLS
2. Why a Docker-published port is open to the whole network, and how `listen_addresses` narrows it
3. **TLS**: what an eavesdropper sees without it, turning it on, and why only **`sslmode=verify-full`** stops an impostor server
4. **`pg_hba.conf`**: its columns, **first match wins**, reloading without locking yourself out, and the ShopNest rules: each role only from its own hosts, TLS only
5. **Client certificates**: the jobs host logs in with no password at all
6. **Passwords**: SCRAM vs MD5 (deprecated in PostgreSQL 18), passwords leaking into logs, expiry and rotation
7. **Secrets**: where passwords and keys should live, and the places they leak from (`docker inspect`, process environments, Git)

> 🔄 This lesson adds three files to `ops/`: **`ops/tls/make_certs.sh`** (section 4.2), **`ops/pg_hba.conf`** (section 5.5) and **`ops/security.sql`** (section 9). It also changes **`compose.yaml`** (section 9). There's no migration: nothing in the schema changes.
>
> 🧪 Sections 2–8 use a **separate lab container** on its own Docker network, so you can lock things down (and lock yourself out) without touching your dev database. All output is from PostgreSQL 18.7 in Docker.

---

## 1. The ShopNest problem

Before ShopNest signs its first enterprise seller, the seller's security team runs an audit. Their findings:

1. **Port 5432 is reachable from the office Wi-Fi, and from the internet** on the staging box. `compose.yaml` publishes it as `"5432:5432"`.
2. `pg_hba.conf` is the Docker default: **any IP address**, any user, any database, as long as the password is right. Inside the container, **any local user connects as `postgres` with no password**.
3. **No TLS.** Queries and results, including customer emails and addresses, cross the network in plain text.
4. `compose.yaml` and a `.env` file in Git contain `POSTGRES_PASSWORD=postgres` and a full `DATABASE_URL` with `shopnest_web`'s password.
5. An analyst account created years ago still has an **MD5** password hash.

Lesson 13.1 decided **what each role may do**, and Lesson 13.2 decided **which rows** it sees. All of that assumes the right person is on the other end of the connection. This lesson decides **who can connect at all, from where, and how they prove who they are**.

---

## 2. Four gates

```
 client ──► ① network ──► ② pg_hba.conf ──► ③ authentication ──► ④ roles, grants, RLS
           listen_addresses   which line matches?   SCRAM / cert / peer     (Lessons 13.1, 13.2)
           firewall, ports    (type, db, user, IP)
                └──────────── ⑤ TLS wraps everything after the first packet ─────────────┘
```

| Gate | Question | Configured in |
|---|---|---|
| ① Network | Can the packet reach PostgreSQL at all? | `listen_addresses`, firewall, Docker port publishing |
| ② `pg_hba.conf` | Is *this* user, from *this* address, to *this* database, allowed, and with which method? | `pg_hba.conf` |
| ③ Authentication | Is the user who they claim to be? | The method from gate ②, plus `pg_authid` (passwords) or certificates |
| ⑤ TLS | Can anyone read or change the traffic? Is the server the real one? | `ssl = on` on the server, **`sslmode` on the client** |

Each gate catches what the others miss. A leaked password (③) is useless from an address that gate ② rejects. A permissive `pg_hba.conf` (②) is less dangerous if gate ① keeps strangers off the network.

### 2.1 Lab setup

A disposable server at a fixed address on a private Docker network, so `pg_hba.conf` rules can be tested against real client IPs:

```bash
mkdir -p lab133/client      # run everything in this lesson from the folder that contains lab133/
docker network create --subnet 10.13.3.0/24 lab133net
docker run -d --name lab133 --network lab133net --ip 10.13.3.5 \
       -e POSTGRES_PASSWORD=postgres -p 55433:5432 postgres:18
```

The lab's network plan. In production these would be your VPC subnets:

| Address | What |
|---|---|
| `10.13.3.5` | The database server (`db.shopnest.internal`) |
| `10.13.3.16/28` (`.16`–`.31`) | API servers, connect as `shopnest_web` |
| `10.13.3.36` | The jobs host, `shopnest_jobs` |
| `10.13.3.40` | Deploy/CI host, runs migrations as `shopnest_app` |
| `10.13.3.64/26` (`.64`–`.127`) | Staff VPN: analysts and DBAs |
| `10.13.3.200` | "Somewhere else" on the network: a laptop on the office Wi-Fi, a compromised container |

Create the roles from Lesson 13.1 with **lab-only** passwords (if you completed 13.1, you can run `ops/roles.sql` with `-v web_pw=…` instead):

```bash
docker exec -i lab133 psql -U postgres -v ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE shopnest_app  LOGIN PASSWORD 'app_pw';
CREATE DATABASE shopnest_dev OWNER shopnest_app;
CREATE ROLE shopnest_web  LOGIN PASSWORD 'web_pw';
CREATE ROLE shopnest_jobs LOGIN PASSWORD 'jobs_pw';
CREATE ROLE shopnest_readonly NOLOGIN;
CREATE ROLE report_user   LOGIN PASSWORD 'report_pw' CONNECTION LIMIT 3 IN ROLE shopnest_readonly;
CREATE ROLE shopnest_admin NOLOGIN;
CREATE ROLE dba_rahim     LOGIN PASSWORD 'rahim_pw' IN ROLE shopnest_admin;
GRANT shopnest_app TO shopnest_admin WITH INHERIT FALSE, SET TRUE;
GRANT shopnest_readonly TO shopnest_admin;          -- as in 13.1: admins read like analysts
\c shopnest_dev shopnest_app
CREATE SCHEMA shop;
CREATE TABLE shop.customers (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, email text, full_name text);
INSERT INTO shop.customers (email, full_name) VALUES ('nadia@mail.com', 'Nadia Rahman'), ('tanvir@mail.com', 'Tanvir Ahmed');
GRANT USAGE ON SCHEMA shop TO shopnest_web, shopnest_readonly;
GRANT SELECT ON shop.customers TO shopnest_web, shopnest_readonly;
SQL
```

And a shell helper that runs `psql` **as if from another machine**: a throwaway client container with the IP you choose. It also copies client keys to `/keys` with mode `0600`, which section 5.6 needs:

```bash
# from <client-ip> "<connection string>" [psql options…]
from() {
  ip=$1; shift
  docker run --rm -i --network lab133net --ip "$ip" \
    --add-host db.shopnest.internal:10.13.3.5 \
    -v "$PWD/lab133/client:/client:ro,Z" postgres:18 \
    sh -c 'mkdir -p /keys; cp /client/*.key /keys/ 2>/dev/null; chmod 600 /keys/* 2>/dev/null; exec psql "$@"' psql "$@"
}

from 10.13.3.200 "host=10.13.3.5 dbname=shopnest_dev user=report_user password=report_pw" \
     -Atc "SELECT inet_client_addr(), current_user"
```

```
10.13.3.200/32|report_user
```

The `,Z` on the volume relabels it for SELinux (Fedora). Drop it on other systems.

---

## 3. Gate ①: who can reach the port?

### 3.1 Docker publishes to everyone

On the host:

```bash
ss -ltn | grep 55433
```

```
LISTEN 0      4096         0.0.0.0:55433      0.0.0.0:*
LISTEN 0      4096            [::]:55433         [::]:*
```

`0.0.0.0` means **every network interface**: Wi-Fi, Ethernet, VPN. `-p 55433:5432` (and `"5432:5432"` in the dev `compose.yaml`) publishes the port to the whole network. Worse, Docker writes its **own** firewall rules for published ports, so a port can be reachable even when `firewalld` or `ufw` don't list it as open. Anyone on the same café Wi-Fi as your laptop can try passwords against your dev database.

For a database that only your machine should reach, bind the published port to loopback:

```yaml
    ports:
      - "127.0.0.1:5432:5432"     # reachable from this machine only
```

### 3.2 `listen_addresses`

Inside the server, `listen_addresses` decides which of the machine's own addresses PostgreSQL accepts TCP connections on:

```sql
SELECT name, setting, context FROM pg_settings
WHERE  name IN ('listen_addresses', 'port', 'ssl', 'password_encryption', 'ssl_min_protocol_version')
ORDER  BY name;
```

```
           name           |    setting    |  context
--------------------------+---------------+------------
 listen_addresses         | *             | postmaster
 password_encryption      | scram-sha-256 | user
 port                     | 5432          | postmaster
 ssl                      | off           | sighup
 ssl_min_protocol_version | TLSv1.2       | sighup
```

The Docker image sets `*` (all addresses). On a real server with a public and a private network card, listen **only on the private address**:

```sql
ALTER SYSTEM SET listen_addresses = '10.13.3.5';
SELECT pg_reload_conf();
SELECT name, setting, pending_restart FROM pg_settings WHERE name = 'listen_addresses';
```

```
       name       | setting | pending_restart
------------------+---------+-----------------
 listen_addresses | *       | t
```

```
LOG:  parameter "listen_addresses" cannot be changed without restarting the server
```

`context = postmaster` means **restart required**. A reload doesn't apply it. After `docker restart lab133`:

```
LISTEN 0      200        10.13.3.5:5432       0.0.0.0:*
```

| Setting | Listens on | Use |
|---|---|---|
| `localhost` (the default outside Docker) | Loopback only | App and database on the same machine |
| `'10.13.3.5'` | One private address | A dedicated database server |
| `'*'` | Everything | Containers (Docker controls exposure), or never |

Local connections through the Unix socket (`psql` on the database host, with no `-h`) don't use TCP, so they keep working whatever `listen_addresses` says.

Gate ① is coarse: it's about addresses, not users. A cloud security group or firewall that lets only the app subnet and the VPN reach port 5432 belongs here too. The fine-grained rules are gate ②, but TLS comes first, because ShopNest's `pg_hba.conf` will require it.

---

## 4. TLS: encrypting the connection

### 4.1 What's on the wire today

Watch the lab's network traffic (the `netshoot` image has `tcpdump`; `--net container:lab133` shares the server's network):

```bash
docker run -d --name sniff --net container:lab133 nicolaka/netshoot tcpdump -i eth0 -A -s0 -l 'tcp port 5432'
from 10.13.3.17 "host=10.13.3.5 dbname=shopnest_dev user=shopnest_web password=web_pw" \
     -Atc "SELECT email, full_name FROM shop.customers"
docker logs sniff | strings -n 5 | grep -aE "user|SCRAM|select|mail|r="
docker rm -f sniff
```

```
....user.shopnest_web.database.shopnest_dev.application_name.psql..
SCRAM-SHA-256..
...SCRAM-SHA-256.... n,,n=,r=MyW/VM6YcMsAwLEMxDjxhCQv
...r=MyW/VM6YcMsAwLEMxDjxhCQvxjXXzXh+uY349CCZG+lNOCty,s=ZC55Uiww6tT3NYaJ5FrkCQ==,i=4096
...c=biws,r=MyW/VM6YcMsAwLEMxDjxhCQvxjXXzXh+uY349CCZG+lNOCty,p=NLzrnB3GRErQfAVdTtVIVKLkhKM5EAwjhq3Nnp1SK0E=
...0select email, full_name from shop.customers.
...email...@......full_name...@...D...(......nadia@mail.com....Nadia RahmanD...)......tanvir@mail.com....Tanvir Ahmed
```

Two things to notice:

- **The password `web_pw` is not there.** SCRAM is a challenge–response protocol: the client proves it knows the password using random nonces (`r=…`) and a salt (`s=…`), and sends a proof (`p=…`) that is useless for the next login. That's gate ③ doing its job.
- **Everything else is.** The user name, the database, the query, and every row of the result: customer emails and names, in plain text, to anyone who can see the packets (a shared Wi-Fi, a compromised router, a cloud network tap).

### 4.2 Certificates

TLS needs a **server certificate**: a public key plus the server's name, signed by a **certificate authority (CA)** the clients trust. Inside a private network, run your own small CA. Create `ops/tls/make_certs.sh`:

```bash
#!/usr/bin/env bash
# ops/tls/make_certs.sh: a private CA, a server certificate and a client certificate (Lesson 13.3).
# Usage: ops/tls/make_certs.sh <out-dir>
# Private keys (*.key) must never be committed: keep <out-dir> out of Git.
set -euo pipefail
out=${1:?usage: make_certs.sh <out-dir>}
mkdir -p "$out" && cd "$out"
ec=(-newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes)

# 1. The CA: signs everything else. Its key belongs offline / in a vault.
openssl req -new -x509 -days 3650 "${ec[@]}" -keyout ca.key -out ca.crt \
        -subj "/CN=ShopNest Internal CA" 2>/dev/null

# 2. Server certificate: the names clients will connect to go in subjectAltName.
openssl req -new "${ec[@]}" -keyout server.key -out server.csr -subj "/CN=db.shopnest.internal" 2>/dev/null
openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 825 -out server.crt \
        -extfile <(printf "subjectAltName=DNS:db.shopnest.internal,IP:10.13.3.5\nextendedKeyUsage=serverAuth\n") 2>/dev/null

# 3. Client certificate for the jobs host: CN = the PostgreSQL role it logs in as (section 5.6).
openssl req -new "${ec[@]}" -keyout jobs.key -out jobs.csr -subj "/CN=shopnest_jobs" 2>/dev/null
openssl x509 -req -in jobs.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 365 -out jobs.crt \
        -extfile <(printf "extendedKeyUsage=clientAuth\n") 2>/dev/null

rm -f ./*.csr
chmod 600 ./*.key
openssl x509 -in server.crt -noout -subject -issuer -ext subjectAltName
```

```bash
chmod +x ops/tls/make_certs.sh
ops/tls/make_certs.sh lab133/tls
```

```
subject=CN=db.shopnest.internal
issuer=CN=ShopNest Internal CA
X509v3 Subject Alternative Name:
    DNS:db.shopnest.internal, IP Address:10.13.3.5
```

| File | Who has it | Secret? |
|---|---|---|
| `ca.crt` | Every client, and the server (to check client certificates) | No |
| `ca.key` | Nobody online. Whoever holds it can impersonate your database | **Yes, the most sensitive file here** |
| `server.crt` / `server.key` | The database server | `.key` yes |
| `jobs.crt` / `jobs.key` | The jobs host | `.key` yes |

The **subjectAltName** (SAN) is what clients check against the host name they connected to. Put in every name and IP that clients use. If you use a managed database (RDS, Cloud SQL, Azure), the provider gives you its CA bundle instead and you skip this script.

### 4.3 Turning it on

Copy the server files into the data directory, owned by `postgres` and private:

```bash
D=/var/lib/postgresql/18/docker
docker cp lab133/tls/server.crt lab133:$D/server.crt
docker cp lab133/tls/server.key lab133:$D/server.key
docker cp lab133/tls/ca.crt     lab133:$D/root.crt
docker exec lab133 sh -c "chown postgres:postgres $D/server.* $D/root.crt && chmod 600 $D/server.key"
cp lab133/tls/ca.crt lab133/client/
```

```sql
ALTER SYSTEM SET ssl = on;                              -- uses server.crt / server.key by default
ALTER SYSTEM SET ssl_ca_file = 'root.crt';              -- CA for client certificates (section 5.6)
ALTER SYSTEM SET ssl_min_protocol_version = 'TLSv1.3';
SELECT pg_reload_conf();
```

`ssl` is a `sighup` setting: **a reload is enough**, no restart. The same goes for replacing an expiring certificate later: overwrite the files, reload, and new connections get the new certificate while existing ones carry on.

Check from a client. `pg_stat_ssl` shows the TLS state of every connection:

```bash
from 10.13.3.17 "host=10.13.3.5 dbname=shopnest_dev user=shopnest_web password=web_pw" \
     -c "SELECT pid, ssl, version, cipher, bits FROM pg_stat_ssl WHERE pid = pg_backend_pid()"
```

```
 pid | ssl | version |         cipher         | bits
-----+-----+---------+------------------------+------
 128 | t   | TLSv1.3 | TLS_AES_256_GCM_SHA384 |  256
```

The same sniff as in 4.1, now with TLS:

```bash
docker run -d --name sniff --net container:lab133 nicolaka/netshoot tcpdump -i eth0 -A -s0 -l 'tcp port 5432'
from 10.13.3.17 "host=10.13.3.5 dbname=shopnest_dev user=shopnest_web password=web_pw sslmode=verify-full sslrootcert=/client/ca.crt" \
     -Atc "SELECT email, full_name FROM shop.customers"
docker logs sniff | grep -acE 'mail.com|select|shopnest_web|SCRAM'
docker rm -f sniff
```

```
0
```

No query, no rows, not even the user name.

If the key file's permissions are wrong, PostgreSQL refuses it, and on a reload **keeps the old TLS configuration**:

```
LOG:  private key file "server.key" has group or world access
DETAIL:  File must have permissions u=rw (0600) or less if owned by the database user, or permissions u=rw,g=r (0640) or less if owned by root.
LOG:  SSL configuration was not reloaded
```

(On a fresh start with a bad key, the server doesn't start at all.)

### 4.4 `sslmode`: the client decides

The server *offering* TLS doesn't mean clients *use* it, or check who they're talking to. That's the client's `sslmode`:

| `sslmode` | Encrypts? | Checks the certificate is signed by your CA? | Checks the host name? | Protects against |
|---|---|---|---|---|
| `disable` | No | | | Nothing |
| `allow` | Only if the server insists | | | Nothing |
| `prefer` (**libpq default**) | If the server offers it | No | No | Passive sniffing, if nobody interferes |
| `require` | Yes, or fail | No | No | Passive sniffing |
| `verify-ca` | Yes | **Yes** | No | Sniffing, and impostors without a cert from your CA |
| `verify-full` | Yes | **Yes** | **Yes** | Sniffing and impostors. **Use this.** |

With `verify-full`, the client needs your CA certificate, given as `sslrootcert` (or as `~/.postgresql/root.crt`):

```bash
docker run --rm --network lab133net --ip 10.13.3.17 \
  --add-host db.shopnest.internal:10.13.3.5 --add-host shopnest-db.internal:10.13.3.5 \
  -v "$PWD/lab133/client:/client:ro,Z" postgres:18 sh -c '
  psql "host=db.shopnest.internal dbname=shopnest_dev user=shopnest_web password=web_pw sslmode=verify-full sslrootcert=/client/ca.crt" -Atc "SELECT 1"
  psql "host=shopnest-db.internal dbname=shopnest_dev user=shopnest_web password=web_pw sslmode=verify-full sslrootcert=/client/ca.crt" -Atc "SELECT 1"
  psql "host=db.shopnest.internal dbname=shopnest_dev user=shopnest_web password=web_pw sslmode=verify-full" -Atc "SELECT 1"
  psql "host=db.shopnest.internal dbname=shopnest_dev user=shopnest_web password=web_pw sslmode=verify-full sslrootcert=system" -Atc "SELECT 1"'
```

```
1
psql: error: connection to server at "shopnest-db.internal" (10.13.3.5), port 5432 failed: server certificate for "db.shopnest.internal" (and 1 other name) does not match host name "shopnest-db.internal"
psql: error: connection to server at "db.shopnest.internal" (10.13.3.5), port 5432 failed: root certificate file "/root/.postgresql/root.crt" does not exist
Either provide the file, use the system's trusted roots with sslrootcert=system, or change sslmode to disable server certificate verification.
psql: error: connection to server at "db.shopnest.internal" (10.13.3.5), port 5432 failed: SSL error: certificate verify failed
```

1. The right name and the right CA: connected.
2. Same server, same IP, but a **name that isn't in the certificate**: refused. That's the host-name check.
3. No CA given: `verify-full` refuses rather than guessing.
4. `sslrootcert=system` trusts the operating system's public CAs (the ones that sign websites). Right for a database with a publicly-signed certificate, wrong for a private CA like ShopNest's.

### 4.5 Why `require` isn't enough: an impostor server

Someone who can redirect `db.shopnest.internal` (a poisoned DNS entry, an ARP-spoofing machine on the same network, a wrong entry in a config file) runs their own PostgreSQL at `10.13.3.6`. It has TLS with a self-signed certificate, and it accepts any user with `trust`:

```bash
docker run -d --name lab133fake --network lab133net --ip 10.13.3.6 \
       -e POSTGRES_HOST_AUTH_METHOD=trust postgres:18 -c ssl=on \
       -c ssl_cert_file=/etc/ssl/certs/ssl-cert-snakeoil.pem -c ssl_key_file=/etc/ssl/private/ssl-cert-snakeoil.key
docker exec lab133fake psql -U postgres -c "CREATE ROLE shopnest_web LOGIN" \
       -c "CREATE DATABASE shopnest_dev OWNER shopnest_web" -c "ALTER SYSTEM SET log_statement = 'all'" -c "SELECT pg_reload_conf()"
docker exec lab133fake psql -U postgres -d shopnest_dev -c "CREATE SCHEMA shop AUTHORIZATION shopnest_web"
```

The API, configured with `sslmode=require`, connects to "`db.shopnest.internal`", which now resolves to the impostor:

```bash
docker run --rm -i --network lab133net --ip 10.13.3.17 --add-host db.shopnest.internal:10.13.3.6 postgres:18 \
  psql "host=db.shopnest.internal dbname=shopnest_dev user=shopnest_web password=web_pw sslmode=require" <<'SQL'
SELECT inet_server_addr(), ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid();
CREATE TABLE IF NOT EXISTS shop.customers (email text, full_name text, phone text);
INSERT INTO shop.customers (email, full_name, phone) VALUES ('rumana@mail.com', 'Rumana Islam', '+8801711000000');
SQL
```

```
 inet_server_addr | ssl
------------------+-----
 10.13.3.6        | t
(1 row)

CREATE TABLE
INSERT 0 1
```

`ssl = t`. The connection is encrypted, **to the attacker**. Their log:

```
LOG:  statement: INSERT INTO shop.customers (email, full_name, phone) VALUES ('rumana@mail.com', 'Rumana Islam', '+8801711000000');
```

Every sign-up, order and address the API writes now goes to the impostor, and the API sees no errors. `require` only means "encrypted"; it doesn't check **who** is on the other end. The same connection with `verify-full`:

```
psql: error: connection to server at "db.shopnest.internal" (10.13.3.6), port 5432 failed: SSL error: certificate verify failed
```

The impostor can't present a certificate signed by ShopNest's CA for `db.shopnest.internal`, because it doesn't have `ca.key`. **That's why `ca.key` is the most sensitive file in section 4.2.**

### 4.6 Two more client-side locks

Notice the impostor never asked for a password. It used `trust`, so the client happily skipped authentication. Two libpq options refuse that:

```bash
… sslmode=require require_auth=scram-sha-256 …
```

```
psql: error: connection to server at "db.shopnest.internal" (10.13.3.6), port 5432 failed: authentication method requirement "scram-sha-256" failed: server did not complete authentication
```

```bash
… sslmode=require channel_binding=require …
```

```
psql: error: connection to server at "db.shopnest.internal" (10.13.3.6), port 5432 failed: channel binding required, but server authenticated client without channel binding
```

| Option (libpq) | Effect |
|---|---|
| `require_auth=scram-sha-256` (PG 16+) | Fail unless the server **actually** authenticates the client with SCRAM. Blocks downgrades to `trust` or cleartext `password` |
| `channel_binding=require` | SCRAM must be bound to the TLS session's server certificate, so the server proves it knows the SCRAM secret over **this** connection |

Both work only with password (SCRAM) logins. Neither replaces `verify-full`, but they're cheap extra locks: an attacker who somehow got a trusted certificate still can't pretend to authenticate you.

### 4.7 Protocol version and direct TLS

`ssl_min_protocol_version = 'TLSv1.3'` (set in 4.3) refuses older clients:

```bash
from 10.13.3.17 "… sslmode=verify-full sslrootcert=/client/ca.crt ssl_max_protocol_version=TLSv1.2" -Atc "SELECT 1"
```

```
psql: error: connection to server at "10.13.3.5", port 5432 failed: SSL error: tlsv1 alert protocol version
This may indicate that the server does not support any SSL protocol version between TLSv1.2 and TLSv1.2.
```

The default, TLS 1.2, is still safe. Raise it to 1.3 when all your clients support it (libpq, node-postgres on a current Node.js, and JDBC all do).

Normally a PostgreSQL client first sends a plain "do you speak TLS?" message and then starts TLS. PostgreSQL 17+ clients can skip that round-trip with **`sslnegotiation=direct`** and start TLS immediately. That saves a little latency and lets standard TLS proxies and load balancers handle the connection:

```bash
from 10.13.3.17 "… sslmode=verify-full sslrootcert=/client/ca.crt sslnegotiation=direct" \
     -Atc "SELECT version FROM pg_stat_ssl WHERE pid = pg_backend_pid()"
```

```
TLSv1.3
```

Clean up the impostor: `docker rm -f lab133fake`.

---

## 5. Gate ②: `pg_hba.conf`

TLS protects the connection. Now decide **who may connect at all**.

### 5.1 The file

`pg_hba.conf` ("host-based authentication") is in the data directory (`SHOW hba_file;`). Each line is a rule:

```
# TYPE    DATABASE       USER           ADDRESS          METHOD          [OPTIONS]
hostssl   shopnest_dev   shopnest_web   10.13.3.16/28    scram-sha-256
```

| Column | Values |
|---|---|
| **TYPE** | `local` (Unix socket), `host` (TCP, with or without TLS), **`hostssl`** (TCP **with TLS only**), `hostnossl` (TCP without TLS only) |
| **DATABASE** | A name, `all`, `sameuser`, a comma list, `@file`, or `/regex` (PG 16+) |
| **USER** | A role name, `all`, **`+group`** (any member of the role `group`), a comma list, `@file`, or `/regex` |
| **ADDRESS** | `10.13.3.16/28` (CIDR), `all`, a host name, `samehost`, `samenet`. Not used for `local` |
| **METHOD** | See below |

| Method | Means | Use it? |
|---|---|---|
| `trust` | Let them in with no check at all | **Never** outside a throwaway laptop setup |
| `reject` | Refuse | Yes, for explicit denies and the final catch-all |
| `scram-sha-256` | Password, with the challenge–response from 4.1 | **Yes**, the default for people and apps |
| `md5` | Password; accepts SCRAM-stored passwords too, but allows MD5 hashes | No: MD5 is deprecated (section 6) |
| `password` | Password sent **in clear text** | No |
| `peer` | Unix socket only: the OS user name must equal the role name | Yes, for `postgres` on the server itself |
| `cert` | A TLS client certificate whose CN is the role name. **No password** | Yes, for machines (section 5.6) |
| `ldap`, `radius`, `gss`, `pam`, `oauth` (PG 18) | Delegate to an external identity system | When your company has one |

The rule that matters most: **PostgreSQL reads the lines top to bottom and uses the first one that matches type, database, user and address.** It never looks further, even if that line's authentication then fails.

### 5.2 What the Docker image ships

```bash
docker exec lab133 sh -c 'grep -v "^#" $PGDATA/pg_hba.conf | grep -v "^$"'
```

```
local   all             all                                     trust
host    all             all             127.0.0.1/32            trust
host    all             all             ::1/128                 trust
local   replication     all                                     trust
host    replication     all             127.0.0.1/32            trust
host    replication     all             ::1/128                 trust
host all all all scram-sha-256
```

- `local … trust`: any process in the container (any OS user) can connect as **any role, including `postgres`, with no password**. A web shell in a container that shares the volume, or a mistaken `docker exec`, is a superuser.
- `host all all all scram-sha-256`: any role, any database, from **anywhere**, TLS or not. The password is the only gate.

Fine for a laptop. Finding #2 in the audit.

### 5.3 First match wins: a real mistake

A first attempt at "all staff on the network may connect, except `report_user`". Save it as `hba_wrong.conf`:

```
local    all           all                                 trust
hostssl  shopnest_dev  all           10.13.3.0/24          scram-sha-256
hostssl  shopnest_dev  report_user   10.13.3.0/24          reject
```

Copy it in and reload:

```bash
docker cp hba_wrong.conf lab133:/var/lib/postgresql/18/docker/pg_hba.conf
docker exec lab133 psql -U postgres -c "SELECT pg_reload_conf()"
from 10.13.3.200 "host=10.13.3.5 dbname=shopnest_dev user=report_user password=report_pw sslmode=require" \
     -Atc "SELECT 'report_user got in from ' || inet_client_addr()"
```

```
report_user got in from 10.13.3.200/32
```

Line 2 matches `report_user` first (`all` includes everyone), so line 3 is never reached. **Specific rules go first, broad rules after them, and the final catch-all last.**

### 5.4 Reload safely: `pg_hba_file_rules`

Edits take effect on reload (`SELECT pg_reload_conf()`, `pg_ctl reload`, or `systemctl reload postgresql`), not on save. A typo could lock everyone out, so check the file **before** reloading. The `pg_hba_file_rules` view parses the file **as it is on disk right now**. Copy this version (note the typo on line 3) over `pg_hba.conf`, but **don't reload yet**:

```
local    all           all                                 trust
hostssl  shopnest_dev  report_user   10.13.3.0/24          reject
hostssl  shopnest_dev  all           10.13.3.0/24          scram-sha265
```

```sql
SELECT rule_number, line_number, user_name, auth_method, error FROM pg_hba_file_rules;
```

```
 rule_number | line_number |   user_name   | auth_method |                    error
-------------+-------------+---------------+-------------+----------------------------------------------
           1 |           1 | {all}         | trust       |
           2 |           2 | {report_user} | reject      |
             |           3 |               |             | invalid authentication method "scram-sha265"
```

If you reload anyway, the server log says:

```
LOG:  received SIGHUP, reloading configuration files
LOG:  invalid authentication method "scram-sha265"
CONTEXT:  line 3 of configuration file "/var/lib/postgresql/18/docker/pg_hba.conf"
LOG:  /var/lib/postgresql/18/docker/pg_hba.conf was not reloaded
```

PostgreSQL **keeps the old rules** when the new file has errors. That's safe, but silent: `report_user` still gets in from `10.13.3.200` (the old wrong rules from 5.3), and nothing told the person who saved the file. The workflow:

```sql
-- 1. edit pg_hba.conf
-- 2. check: must return 0 rows
SELECT line_number, error FROM pg_hba_file_rules WHERE error IS NOT NULL;
-- 3. apply
SELECT pg_reload_conf();
-- 4. test a new connection from ANOTHER terminal before you close this one
```

Step 4 matters: your current session stays connected whatever the new rules say, so it's your way back in if they're wrong.

### 5.5 ShopNest's rules

Create `ops/pg_hba.conf`:

```
# ops/pg_hba.conf: ShopNest production access rules (Lesson 13.3)
# First matching line wins. Specific rules first, the catch-all rejects last.
#
# Network: app servers 10.13.3.16/28, jobs host 10.13.3.36, deploy/CI host 10.13.3.40,
#          staff VPN 10.13.3.64/26. Everything else is denied.

# TYPE    DATABASE       USER                ADDRESS            METHOD

# Superuser: only from a shell on the database host, as the OS user "postgres".
local     all            postgres                                peer
local     all            all                                     reject

# Applications: TLS + SCRAM, each role only from its own hosts.
hostssl   shopnest_dev   shopnest_web        10.13.3.16/28      scram-sha-256
hostssl   shopnest_dev   shopnest_jobs       10.13.3.36/32      cert
hostssl   shopnest_dev   shopnest_app        10.13.3.40/32      scram-sha-256

# People: over the VPN only. "+role" means "any member of this role" (directly or indirectly).
# Admins first: they are also members of shopnest_readonly (Lesson 13.1), and the first match wins.
hostssl   shopnest_dev   +shopnest_admin     10.13.3.64/26      scram-sha-256
hostssl   shopnest_dev   +shopnest_readonly  10.13.3.64/26      scram-sha-256

# Everything else, including any non-TLS connection: refuse, and say so in the log.
host      all            all                 0.0.0.0/0          reject
host      all            all                 ::/0               reject
```

Install it, check it, reload:

```bash
docker cp ops/pg_hba.conf lab133:/var/lib/postgresql/18/docker/pg_hba.conf
docker exec lab133 psql -U postgres \
  -c "SELECT rule_number AS rule, line_number AS line, type, database, user_name, address, netmask, auth_method, error FROM pg_hba_file_rules" \
  -c "SELECT pg_reload_conf()"
```

```
 rule | line |  type   |    database    |      user_name       |  address   |     netmask     |  auth_method  | error
------+------+---------+----------------+----------------------+------------+-----------------+---------------+-------
    1 |   10 | local   | {all}          | {postgres}           |            |                 | peer          |
    2 |   11 | local   | {all}          | {all}                |            |                 | reject        |
    3 |   14 | hostssl | {shopnest_dev} | {shopnest_web}       | 10.13.3.16 | 255.255.255.240 | scram-sha-256 |
    4 |   15 | hostssl | {shopnest_dev} | {shopnest_jobs}      | 10.13.3.36 | 255.255.255.255 | cert          |
    5 |   16 | hostssl | {shopnest_dev} | {shopnest_app}       | 10.13.3.40 | 255.255.255.255 | scram-sha-256 |
    6 |   20 | hostssl | {shopnest_dev} | {+shopnest_admin}    | 10.13.3.64 | 255.255.255.192 | scram-sha-256 |
    7 |   21 | hostssl | {shopnest_dev} | {+shopnest_readonly} | 10.13.3.64 | 255.255.255.192 | scram-sha-256 |
    8 |   24 | host    | {all}          | {all}                | 0.0.0.0    | 0.0.0.0         | reject        |
    9 |   25 | host    | {all}          | {all}                | ::         | ::              | reject        |
```

The design, line by line:

- **`postgres` only via `peer`.** The superuser can't log in over the network at all, whatever its password. To administer, you SSH to the database host and run `sudo -u postgres psql`. Every other role is refused on the socket.
- **One line per application role, from its own addresses.** A stolen `shopnest_web` password is useless from a laptop on the office Wi-Fi.
- **`hostssl` everywhere.** A connection without TLS can't match any `hostssl` line, falls through to the catch-all, and is refused.
- **Groups for people.** `+shopnest_readonly` covers `report_user` and every future analyst you add to the group (Lesson 13.1). There's no need to edit this file per person.
- **Admins above analysts.** `+group` matches **indirect** members too, and `shopnest_admin` is a member of `shopnest_readonly`. With the analysts' line first, `dba_rahim` matched it (`pg_hba.conf:19` in the connection log), so anything stricter on the admins' line, like the client certificate in exercise 1, would never apply. With the admins first, the log shows `dba_rahim` on line 20 and `report_user` on line 21.
- **Only `shopnest_dev`.** Not `postgres`, not `template1`, not a database someone created to test.
- **An explicit `reject` at the end.** Without it, unmatched connections are refused anyway, but with "no pg_hba.conf entry". With it, the file says out loud that everything else is denied, and any line someone appends *below* it is visibly dead.

### 5.6 Testing every rule

Run each case from the client address it describes. `S` holds the TLS settings every app should use:

```bash
S="host=10.13.3.5 dbname=shopnest_dev sslmode=verify-full sslrootcert=/client/ca.crt"
from 10.13.3.17  "$S user=shopnest_web password=web_pw" -Atc "SELECT current_user, inet_client_addr()"
from 10.13.3.200 "$S user=shopnest_web password=web_pw" -Atc "SELECT 1"
# … and so on for each row of the table below
```

| From | As | Result |
|---|---|---|
| API server `.17` | `shopnest_web` | ✅ `shopnest_web\|10.13.3.17` |
| Somewhere else `.200` | `shopnest_web` | ❌ `pg_hba.conf rejects connection for host "10.13.3.200", user "shopnest_web", database "shopnest_dev", SSL encryption` |
| API server `.17` | `shopnest_web`, `dbname=postgres` | ❌ `… rejects connection for host "10.13.3.17", user "shopnest_web", database "postgres", SSL encryption` |
| API server `.17` | `shopnest_web`, wrong password | ❌ `password authentication failed for user "shopnest_web"` |
| API server `.17` | `shopnest_web`, `sslmode=disable` | ❌ `… rejects connection for host "10.13.3.17", user "shopnest_web", database "shopnest_dev", no encryption` |
| VPN `.70` | `report_user` | ✅ via `+shopnest_readonly` |
| API server `.17` | `report_user` | ❌ `… rejects connection for host "10.13.3.17", user "report_user" …` |
| VPN `.70` | `dba_rahim` | ✅ via `+shopnest_admin` |
| Deploy host `.40` | `shopnest_app` | ✅ |
| VPN `.70` | `shopnest_app` | ❌ `… rejects connection for host "10.13.3.70", user "shopnest_app" …` |
| VPN `.70` | `postgres` | ❌ `… rejects connection for host "10.13.3.70", user "postgres", database "postgres" …` |
| API server `.17` | `nobody` (doesn't exist) | ❌ `… rejects connection for host "10.13.3.17", user "nobody" …` |

Look at the last row: with this file, a role that **doesn't exist** gets the same "rejects connection" as a real role from the wrong host. An attacker can't use the error message to find valid role names. (Where a password line does match, PostgreSQL runs a fake SCRAM exchange for unknown roles, so the answer is the same `password authentication failed` either way.)

And inside the database container:

```bash
docker exec lab133 psql -U postgres -c "SELECT 1"
```

```
psql: error: connection to server on socket "/var/run/postgresql/.s.PGSQL.5432" failed: FATAL:  Peer authentication failed for user "postgres"
```

`docker exec` runs as the OS user `root`, and `peer` requires the OS user name to equal the role name. Use `docker exec -u postgres lab133 psql` from now on. Any other role on the socket:

```
FATAL:  pg_hba.conf rejects connection for host "[local]", user "shopnest_app", database "shopnest_dev", no encryption
```

> ⚠️ **Check your CIDR ranges.** The first version of this lab put the jobs host at `10.13.3.30`, but `10.13.3.16/28` covers `.16`–`.31`, so the jobs host matched the **API servers'** line: `shopnest_web` could log in from the jobs host. An overlap like that never shows up as an error. Write the range out (`.16`–`.31`) next to every subnet in the file's header comment, and test each role from each host as in the table above.

### 5.7 Client certificates: no password at all

Line 15 lets `shopnest_jobs` in with **`cert`**: the client presents a certificate signed by ShopNest's CA (`ssl_ca_file = 'root.crt'`, section 4.3), and its **CN must equal the role name**. `make_certs.sh` already made `jobs.crt` with `CN=shopnest_jobs`:

```bash
cp lab133/tls/jobs.crt lab133/tls/jobs.key lab133/client/
from 10.13.3.36 "$S user=shopnest_jobs sslcert=/client/jobs.crt sslkey=/keys/jobs.key" \
     -c "SELECT current_user, ssl, client_dn FROM pg_stat_ssl WHERE pid = pg_backend_pid()"
```

```
 current_user  | ssl |     client_dn
---------------+-----+-------------------
 shopnest_jobs | t   | /CN=shopnest_jobs
```

| Attempt | Result |
|---|---|
| Jobs host, password only, no certificate | ❌ `connection requires a valid client certificate` |
| Jobs host, as `shopnest_jobs` with a certificate for `CN=shopnest_web` | ❌ `certificate authentication failed for user "shopnest_jobs"` |
| Attacker `.200`, **with** the real `jobs.crt` and `jobs.key` | ❌ `pg_hba.conf rejects connection for host "10.13.3.200" …` |
| Jobs host, as `shopnest_web` with a password | ❌ rejected: line 14 covers `.16`–`.31` only |

There's no password to leak from the jobs host's configuration, Git, or logs. The secret is the private key file, and libpq refuses to use it if others can read it:

```
private key file "/client/jobs.key" has group or world access; file must have permissions u=rw (0600) or less if owned by the current user, or permissions u=rw,g=r (0640) or less if owned by root
```

That's why the `from` helper copies keys to `/keys` with mode `0600`.

To require **both** a password and a certificate (for humans, say), add `clientcert=verify-full` to a `scram-sha-256` line:

```
hostssl   shopnest_dev   +shopnest_admin     10.13.3.64/26      scram-sha-256  clientcert=verify-full
```

Then a DBA needs their password **and** their laptop's certificate (CN = their role name). See exercise 1.

### 5.8 Reading the log when someone can't connect

A failed login tells the **client** very little on purpose. The **server log** says which line matched:

```
FATAL:  password authentication failed for user "shopnest_web"
DETAIL:  Connection matched file "/var/lib/postgresql/18/docker/pg_hba.conf" line 14: "hostssl   shopnest_dev   shopnest_web        10.13.3.16/28      scram-sha-256"
```

| Client error | Meaning |
|---|---|
| `no pg_hba.conf entry for host …` | No line matched (and there's no catch-all) |
| `pg_hba.conf rejects connection for host …` | A `reject` line matched first. Check the address, the database name and TLS (`no encryption` vs `SSL encryption` at the end) |
| `password authentication failed for user …` | A line matched; the password is wrong, expired, or not a SCRAM hash (see the `DETAIL` in the server log) |
| `Peer authentication failed for user …` | The OS user isn't the role name |
| `connection requires a valid client certificate` | The line needs a certificate and none was sent |

PostgreSQL 18 also changed **`log_connections`** from on/off into a list of stages:

```sql
ALTER SYSTEM SET log_connections = 'authentication,authorization';
SELECT pg_reload_conf();
```

```
LOG:  connection authenticated: identity="shopnest_web" method=scram-sha-256 (/var/lib/postgresql/18/docker/pg_hba.conf:14)
LOG:  connection authorized: user=shopnest_web database=shopnest_dev application_name=psql SSL enabled (protocol=TLSv1.3, cipher=TLS_AES_256_GCM_SHA384, bits=256)
```

One line says **who** authenticated, **how**, and **which `pg_hba.conf` line** let them in; the next confirms TLS. `'all'` adds `receipt` (the client's address and port) and `setup_durations`:

```
LOG:  connection received: host=10.13.3.17 port=40648
…
LOG:  connection ready: setup total=11.222 ms, fork=0.407 ms, authentication=4.125 ms
```

For a security log, `authentication,authorization` is the useful pair. A sudden burst of `password authentication failed` from one address is someone guessing passwords. Lesson 15.3 turns these log lines into alerts.

---

## 6. Gate ③: passwords

### 6.1 SCRAM, and MD5 on its way out

`password_encryption = scram-sha-256` (the default since PG 14) controls how **new** passwords are stored. Older roles may still have MD5 hashes, from an old cluster, a `pg_dumpall` restore, or a tool that set `password_encryption = 'md5'`. PostgreSQL 18 now warns about it:

```sql
SET password_encryption = 'md5';
ALTER ROLE report_user PASSWORD 'report_pw';
```

```
WARNING:  setting an MD5-encrypted password
DETAIL:  MD5 password support is deprecated and will be removed in a future release of PostgreSQL.
HINT:  Refer to the PostgreSQL documentation for details about migrating to another password type.
```

Find them (`pg_authid` needs a superuser; `pg_roles` hides the column):

```sql
SELECT rolname, left(rolpassword, 14) AS hash_start FROM pg_authid WHERE rolcanlogin ORDER BY 1;
```

```
    rolname    |   hash_start
---------------+----------------
 dba_rahim     | SCRAM-SHA-256$
 postgres      | SCRAM-SHA-256$
 report_user   | md57f9f960a04a
 shopnest_app  | SCRAM-SHA-256$
 shopnest_jobs | SCRAM-SHA-256$
 shopnest_web  | SCRAM-SHA-256$
```

Our `pg_hba.conf` says `scram-sha-256`, so the MD5 user is locked out, with a clear reason in the server log:

```
FATAL:  password authentication failed for user "report_user"
DETAIL:  User "report_user" does not have a valid SCRAM secret.
	Connection matched file "/var/lib/postgresql/18/docker/pg_hba.conf" line 21: "hostssl   shopnest_dev   +shopnest_readonly  10.13.3.64/26      scram-sha-256"
```

A hash can't be converted: PostgreSQL never had the plain password. The fix is to **set the password again** with `password_encryption = scram-sha-256`:

```sql
RESET password_encryption;
\password report_user
``` That's audit finding #5. Before you switch `pg_hba.conf` lines from `md5` to `scram-sha-256` on an old server, run the query above and reset every MD5 role first. (An `md5` line accepts both kinds of hash, which is why old servers keep working unnoticed.)

### 6.2 Passwords leak into logs

Lesson 13.1 mentioned this. Here it is. With `log_statement = 'ddl'`, a common setting for auditing schema changes:

```sql
ALTER SYSTEM SET log_statement = 'ddl';
SELECT pg_reload_conf();
ALTER ROLE shopnest_web PASSWORD 'Web-2026-Dec-rotated!';
```

The server log:

```
LOG:  statement: ALTER ROLE shopnest_web PASSWORD 'Web-2026-Dec-rotated!'
```

The new password is now in the log files, the log shipper, and whatever log search tool your team uses, readable by everyone who can read logs. Also in your `~/.psql_history`. psql's `\password` hashes the password **on the client** and sends only the SCRAM secret:

```
postgres=# \password shopnest_web
Enter new password for user "shopnest_web":
Enter it again:
```

```
LOG:  statement: ALTER USER "shopnest_web" PASSWORD 'SCRAM-SHA-256$4096:8sbrOP1uRqLxnbxM2KLGSw==$v+helRGeC3FvpcjhmeT/zgGASTAhdTngLsWwoRHX7HU=:ZoUx1e57…'
```

(In the lab, set it back to `web_pw` the same way, since the other examples use it.)

A SCRAM secret in a log is much less dangerous: it can't be used to log in directly, though an attacker could still try to brute-force a weak password offline from it. Strong, random passwords for application roles make that pointless. The same applies to `ops/roles.sql` from 13.1: it passes passwords as psql variables, which keeps them out of Git, but the `CREATE ROLE` still sends them in plain text. Run it with `log_statement` at `none` or `mod`, or set the passwords afterwards with `\password`.

### 6.3 Expiry and rotation

`VALID UNTIL` puts an expiry date on a **password** (not on the role):

```sql
ALTER ROLE report_user VALID UNTIL '2026-12-01';
```

```
FATAL:  password authentication failed for user "report_user"
DETAIL:  User "report_user" has an expired password.
```

Undo it with `ALTER ROLE report_user VALID UNTIL 'infinity';`. Useful for contractors and temporary access. Don't use it on application roles: an expired `shopnest_web` password takes the whole API down at midnight.

**Rotation.** Passwords are checked only when a connection **starts**. An open session survives a password change:

```
-- a session opened as shopnest_web, then the password changed while it was connected:
           msg           | current_user
-------------------------+--------------
 old session still works | shopnest_web
```

New connections with the old password fail at once. A role has **one** password, so rotating `shopnest_web` for six API servers goes:

1. Put the new password in the secret store (section 7).
2. `\password shopnest_web` on the database.
3. Restart or reload the API servers one by one. Their existing pooled connections keep working until then; new connections from not-yet-updated servers fail and retry.

If even step 3's short window of failed new connections is too much, keep **two login roles** with the same grants (`shopnest_web_a`, `shopnest_web_b`, both members of a `NOLOGIN` group that holds the privileges), and switch the apps from one to the other. Rotate the idle one each time. Certificates (section 5.7) avoid passwords entirely and rotate by issuing a new certificate before the old one expires.

---

## 7. Secrets: where passwords and keys live

### 7.1 Where they leak

| Place | Who can see it | Example |
|---|---|---|
| **Git** | Everyone with repo access, forever (rewriting history doesn't reach existing clones and forks) | `compose.yaml`, `.env`, `DATABASE_URL` in a config file |
| **Container environment** | Anyone who can run `docker inspect` | see below |
| **Process environment** | Root, and the same OS user, via `/proc/<pid>/environ` | `PGPASSWORD=…` |
| **Command line** | **Every user** on the machine (`ps aux`) | `psql "password=…"`, `-e POSTGRES_PASSWORD=…` |
| **Logs and shell history** | Whoever reads logs | `ALTER ROLE … PASSWORD 'x'` (6.2), a crash dump with the connection string |
| **Error trackers** | Your whole team, and a third-party service | An unhandled exception that prints the config object |

Two quick checks on the lab:

```bash
docker inspect lab133 --format '{{range .Config.Env}}{{println .}}{{end}}' | grep PASSWORD
```

```
POSTGRES_PASSWORD=postgres
```

The superuser password, available to anyone who can talk to the Docker daemon. And a client that uses `PGPASSWORD`:

```bash
tr '\0' '\n' < /proc/$(pgrep -x psql)/environ | grep PGPASS
```

```
PGPASSWORD=web_pw
```

### 7.2 Better places

**Files with tight permissions.** libpq reads **`~/.pgpass`** (`host:port:database:user:password`) and **`pg_service.conf`**, which holds everything *except* the password under a short name:

```ini
# ~/.pg_service.conf (or $PGSERVICEFILE)
[shopnest_web]
host=db.shopnest.internal
port=5432
dbname=shopnest_dev
user=shopnest_web
sslmode=verify-full
sslrootcert=/etc/shopnest/ca.crt
require_auth=scram-sha-256
```

```
# ~/.pgpass (or $PGPASSFILE), mode 0600
db.shopnest.internal:5432:shopnest_dev:shopnest_web:web_pw
```

```bash
psql service=shopnest_web -Atc "SELECT current_user, ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()"
```

```
shopnest_web|t
```

The service file is safe to commit (it contains no secret), and every tool that uses libpq picks up the correct TLS settings from it. The password file is not, and libpq **ignores** it if others can read it:

```
WARNING: password file "/tmp/pgpass" has group or world access; permissions should be u=rw (0600) or less
Password for user shopnest_web:
```

**Docker secrets instead of environment variables.** The official image reads any `POSTGRES_*` variable from a file if you add `_FILE`:

```bash
docker run -d -e POSTGRES_PASSWORD_FILE=/run/secrets/pg_pw -v ./pgpw.txt:/run/secrets/pg_pw:ro postgres:18
docker inspect … | grep PASSWORD
```

```
POSTGRES_PASSWORD_FILE=/run/secrets/pg_pw
```

`docker inspect` now shows a path, not the password.

**A secret manager in production.** HashiCorp Vault, AWS Secrets Manager, GCP Secret Manager, Azure Key Vault, or Kubernetes Secrets (with encryption at rest). The application fetches the password at startup (or the platform mounts it as a file), access is logged, and rotation (6.3) is one update in one place. Some managers can create **short-lived database users** on demand (Vault's database engine), so there's no long-lived password at all.

### 7.3 The Node.js side

Lesson 13.2's pool reads `process.env.DATABASE_URL`. Keep that, but make TLS explicit and load the CA:

```js
// db.js (API server, connects as shopnest_web)
import fs from 'node:fs';
import pg from 'pg';

export const pool = new pg.Pool({
  connectionString: process.env.DATABASE_URL,   // postgresql://shopnest_web@db.shopnest.internal:5432/shopnest_dev
  password: fs.readFileSync('/run/secrets/shopnest_web_pw', 'utf8').trim(),
  ssl: { ca: fs.readFileSync('/etc/shopnest/ca.crt', 'utf8') },   // verifies the CA AND the host name
});
```

Tested with `pg` 8.23.1:

| Configuration | Result |
|---|---|
| No `ssl` option at all | ❌ `pg_hba.conf rejects connection … no encryption`: **node-postgres doesn't use TLS by default** (libpq's default is `prefer`) |
| `ssl: { ca }` | ✅ TLSv1.3, verified |
| `ssl: { ca }`, host name not in the certificate | ❌ `ERR_TLS_CERT_ALTNAME_INVALID` |
| `ssl: true` against the impostor | ❌ `DEPTH_ZERO_SELF_SIGNED_CERT` |
| `ssl: { rejectUnauthorized: false }` against the impostor | ✅ **connected to the attacker**. This is node-postgres's `sslmode=require` |
| `?sslmode=require` in the URL | Treated as `verify-full` today, with a warning: *"In the next major version (pg v9.0.0), these modes will adopt standard libpq semantics, which have weaker security guarantees"* |

So: pass `ssl: { ca }` (or write `sslmode=verify-full` in the URL), and search your code for `rejectUnauthorized: false`. It's usually copied from a Stack Overflow answer to make a certificate error go away.

---

## 8. Putting it together

| Audit finding | Fix | Section |
|---|---|---|
| Port open to every network | `127.0.0.1:` in dev; `listen_addresses` = private IP and a firewall in prod | 3 |
| Default `pg_hba.conf` | `ops/pg_hba.conf`: `hostssl`, one line per role, per subnet, `postgres` only via `peer`, a final `reject` | 5 |
| No TLS | Server certificate from a private CA, `ssl = on`, TLS 1.3, clients on `verify-full` | 4 |
| Passwords in Git and `docker inspect` | Secret files (`_FILE`, `/run/secrets`), `pg_service.conf` + `.pgpass`, a secret manager | 7 |
| MD5 password | Reset with SCRAM, check `pg_authid` | 6.1 |

---

## 9. Apply it to ShopNest

### 9.1 `ops/security.sql`

The server settings, run once as `postgres` (like `ops/roles.sql`):

```sql
-- ops/security.sql
-- Server-level security settings for ShopNest (Lesson 13.3). Run as a superuser:
--   psql -U postgres -d postgres -v ON_ERROR_STOP=1 -f ops/security.sql
-- Needs server.crt, server.key (0600) and root.crt in the data directory first (ops/tls/make_certs.sh).

ALTER SYSTEM SET ssl = on;
ALTER SYSTEM SET ssl_ca_file = 'root.crt';                 -- CA for client certificates (cert auth)
ALTER SYSTEM SET ssl_min_protocol_version = 'TLSv1.3';
ALTER SYSTEM SET password_encryption = 'scram-sha-256';    -- the default; make it explicit
ALTER SYSTEM SET log_connections = 'authentication,authorization';   -- PG 18 syntax

-- On a dedicated server, listen on the private address only (needs a RESTART, not a reload):
-- ALTER SYSTEM SET listen_addresses = '10.13.3.5';

SELECT pg_reload_conf();

-- Any login role still on an MD5 hash? Reset its password with \password.
SELECT rolname FROM pg_authid WHERE rolcanlogin AND rolpassword LIKE 'md5%';
```

### 9.2 The dev `compose.yaml`

Your laptop doesn't need `hostssl` and client certificates, but it should stop publishing the database to every network and stop keeping the password in a tracked file:

```yaml
services:
  db:
    image: postgres:18
    container_name: shopnest-db
    restart: unless-stopped
    environment:
      POSTGRES_USER: postgres
      POSTGRES_PASSWORD_FILE: /run/secrets/pg_superuser_pw   # was POSTGRES_PASSWORD: postgres
      POSTGRES_DB: postgres
      TZ: UTC
    secrets:
      - pg_superuser_pw
    ports:
      - "127.0.0.1:5432:5432"                                # was "5432:5432"
    volumes:
      - shopnest_pgdata:/var/lib/postgresql
    command:                                                 # unchanged, from Lesson 10.5
      - -c
      - shared_preload_libraries=pg_stat_statements
      - -c
      - pg_stat_statements.track=all
      - -c
      - track_io_timing=on
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres"]
      interval: 5s
      timeout: 3s
      retries: 10

secrets:
  pg_superuser_pw:
    file: ./secrets/pg_superuser_pw.txt

volumes:
  shopnest_pgdata:
```

And keep secrets and keys out of Git (`.gitignore`):

```
secrets/
.env
*.key
lab133/
```

```bash
mkdir -p secrets && openssl rand -base64 24 > secrets/pg_superuser_pw.txt && chmod 600 secrets/pg_superuser_pw.txt
```

`POSTGRES_PASSWORD_FILE` applies only when the volume is **first** created (Lesson 1.2), so an existing dev database keeps its old superuser password. Change that one with `\password postgres`. Then `docker compose up -d` to apply the port change.

If the old password was ever committed, **rotate it**. Deleting it from the latest commit doesn't remove it from history, or from anyone's clone.

### 9.3 Clean up the lab

```bash
docker rm -f lab133 lab133fake sniff 2>/dev/null
docker network rm lab133net
rm -rf lab133/     # contains private keys
```

---

## 10. Common mistakes

| Mistake | Symptom | Fix |
|---|---|---|
| `"5432:5432"` in `compose.yaml` | The database is reachable from the whole Wi-Fi, past `firewalld`/`ufw` | `"127.0.0.1:5432:5432"` |
| A broad line above a specific one in `pg_hba.conf` | The `reject` (or the stricter method) never applies | Specific first, broad after, `reject` catch-all last |
| Reloading without checking `pg_hba_file_rules` | The server silently keeps the **old** rules, or you lock yourself out | Check `error IS NOT NULL` → reload → test from a second terminal |
| Overlapping CIDR ranges | One host matches another host's line | Write each range out; test each role from each host |
| A `+group` line above a stricter line for a group nested inside it | Admins match the analysts' line and skip the admin-only requirement | Most-privileged group first; check `log_connections` for which line matched |
| `host` instead of `hostssl` | Clients with `sslmode=disable`/`prefer` connect in plain text | `hostssl` for every TCP line, `reject` for the rest |
| `sslmode=require` (or `rejectUnauthorized: false`) | Encrypted to whoever answers, including an impostor | `verify-full` + `sslrootcert` (`ssl: { ca }` in Node) |
| Assuming node-postgres uses TLS by default | Plain-text connections (or rejected ones, with `hostssl`) | Always pass `ssl` |
| `trust` for `local` connections | Any process on the host or container is superuser | `peer` for `postgres`, `reject` for the rest |
| `ALTER ROLE … PASSWORD 'plain'` with `log_statement = 'ddl'` | The password is in the logs and shell history | `\password` |
| Leftover MD5 hashes | Locked out after switching to `scram-sha-256`, or weak hashes on `md5` lines | Find them in `pg_authid`; reset with SCRAM |
| `VALID UNTIL` on an application role | The API goes down on the expiry date | Rotate application passwords; expire people's passwords |
| Passwords in env vars / `-e` / Git | Visible in `docker inspect`, `/proc`, `ps`, history | `_FILE` secrets, `.pgpass` (0600), a secret manager |
| Key file readable by others | Server: `SSL configuration was not reloaded`; client: refuses to connect | `chmod 600` (or 0640 owned by root) |

---

## 11. Exercises

**Q1.** ShopNest wants DBAs to need **both** their password and a certificate from their own laptop. Change `ops/pg_hba.conf` and issue a certificate for `dba_rahim`. What happens if Rahim connects with only a password? With `jobs.crt`?

**Q2.** A teammate says "the catch-all `reject` lines are pointless: unmatched connections are refused anyway". Delete them, reload, and connect as `shopnest_web` from `10.13.3.200`. What's different? Give two reasons to keep them.

**Q3.** The API's config has `sslmode=require` and the team says "we use TLS, we're fine". Explain in two sentences what attack still works, then give the connection-string settings that fix it, including one that also stops a `trust` downgrade.

**Q4.** Write one audit query, run as a superuser, that lists every login role with: `'no password'`, `'MD5: reset it'` or `'scram'`; its `VALID UNTIL`; and its connection limit.

**Q5.** The server certificate expires in 30 days. Describe how to renew it **without downtime**, and how to check the new certificate's expiry date from your laptop **without logging in**.

**Q6.** ShopNest adds a **read replica** at `10.13.3.6` that streams WAL from the primary as the role `shopnest_replicator` (Lesson 14.3). Write the `pg_hba.conf` line for the primary. (Hint: replication connections match the special database name `replication`, not `all`.)

---

### Solutions

<details>
<summary>Click to show solutions</summary>

**A1.** Add `clientcert=verify-full` to the admins' line:

```
hostssl   shopnest_dev   +shopnest_admin     10.13.3.64/26      scram-sha-256  clientcert=verify-full
```

Issue a certificate with `CN=dba_rahim` from the same CA (the same `openssl req` / `openssl x509` commands as for `jobs` in `make_certs.sh`). Check with `pg_hba_file_rules`, then reload. Results:

| Rahim connects with | Result |
|---|---|
| Password only | ❌ `connection requires a valid client certificate` |
| Password + `rahim.crt` | ✅ `dba_rahim` |
| Password + `jobs.crt` (CN=shopnest_jobs) | ❌ `password authentication failed for user "dba_rahim"` (the client side says "password", the server log shows the line that matched) |

`report_user` is unaffected: it isn't an admin, so it skips line 20 and matches line 21 (`+shopnest_readonly`) with a password alone. This works only because the admins' line comes **first**. Rahim is also a member of `shopnest_readonly`, so with the analysts' line on top he'd match it and log in without a certificate (section 5.5).

**A2.** The error changes from `pg_hba.conf rejects connection for host "10.13.3.200" …` to:

```
FATAL:  no pg_hba.conf entry for host "10.13.3.200", user "shopnest_web", database "shopnest_dev", SSL encryption
```

The outcome is the same. Reasons to keep them: (1) they state the intent: "everything else is denied" is a decision, not an accident; (2) anyone who appends a broad line to the end of the file finds it never matches, instead of silently opening access. Some teams also want the explicit "rejects" in logs to tell a deliberate deny from a missing rule.

**A3.** `require` encrypts but doesn't check the server's certificate or name, so anyone who can redirect `db.shopnest.internal` (DNS, ARP spoofing, a wrong config) can run their own server, accept the connection, and receive every query and row the API sends. The fix:

```
sslmode=verify-full sslrootcert=/etc/shopnest/ca.crt require_auth=scram-sha-256
```

`verify-full` checks the CA and the host name; `require_auth=scram-sha-256` refuses a server that skips authentication (`trust`) or asks for a cleartext password. In node-postgres: `ssl: { ca }`.

**A4.**

```sql
SELECT rolname,
       CASE WHEN rolpassword IS NULL      THEN 'no password'
            WHEN rolpassword LIKE 'md5%'  THEN 'MD5: reset it'
            ELSE 'scram' END              AS password,
       rolvaliduntil,
       rolconnlimit
FROM   pg_authid
WHERE  rolcanlogin
ORDER  BY 1;
```

```
    rolname    | password | rolvaliduntil | rolconnlimit
---------------+----------+---------------+--------------
 dba_rahim     | scram    |               |           -1
 postgres      | scram    |               |           -1
 report_user   | scram    | infinity      |            3
 …
```

`'no password'` isn't automatically bad: `shopnest_jobs` could have none, since it logs in with a certificate. But a role with no password on a `scram-sha-256` line can't log in, so it's worth knowing which is which.

**A5.** Issue a new `server.crt` (same SANs) signed by the same CA, copy it and its key over the old files (key mode `0600`), and `SELECT pg_reload_conf()`. `ssl` settings are `sighup`: new connections get the new certificate, existing ones continue. Check the server log for `SSL configuration was not reloaded`. If it's there, the old certificate is still in use. To check the expiry date from outside:

```bash
openssl s_client -starttls postgres -connect db.shopnest.internal:5432 </dev/null 2>/dev/null \
  | openssl x509 -noout -subject -enddate
```

```
subject=CN=db.shopnest.internal
notAfter=Mar 21 15:18:59 2029 GMT
```

Put that check in monitoring (Lesson 15.3), alerting 30 days before `notAfter`, so expiry never surprises you.

**A6.**

```
hostssl   replication    shopnest_replicator 10.13.3.6/32       scram-sha-256
```

Above the catch-all. `all` in the DATABASE column does **not** match replication connections; only `replication` does. (The Docker default file has separate `replication` lines for exactly this reason.) Use a certificate (`cert`) instead of a password if you'd rather not store a password on the replica.

</details>

---

## Summary

- A connection passes **four gates** before roles and RLS apply: the **network** (`listen_addresses`, firewall, Docker port publishing), **`pg_hba.conf`**, **authentication**, and **TLS** around all of it.
- Docker's `"5432:5432"` listens on **every interface**, past `firewalld`/`ufw`. Use `"127.0.0.1:5432:5432"` in dev. `listen_addresses` needs a **restart**.
- Without TLS, a sniffer saw **every query and row**. SCRAM hid only the password. With TLS: nothing readable.
- **`sslmode=require` encrypted the API's traffic to an impostor server**, which logged a customer's details. Only **`verify-full`** (CA + host name) stopped it. Add `require_auth=scram-sha-256` or `channel_binding=require`. node-postgres needs an explicit `ssl: { ca }`.
- **`pg_hba.conf`: first match wins.** Specific lines first, `reject` last; check `pg_hba_file_rules` before every reload (a bad file is **silently not loaded**). ShopNest: `hostssl` only, one line per role from its own subnet, `postgres` only via `peer`, analysts and admins as `+groups` over the VPN.
- **Client certificates** (`cert`) let `shopnest_jobs` log in with no password; CN = role name, key mode `0600`.
- PostgreSQL 18 **deprecates MD5**: find MD5 hashes in `pg_authid` and reset them. `log_connections` now takes a list (`authentication,authorization`).
- **Passwords leak** through `log_statement` (use `\password`), `docker inspect`, `/proc/*/environ`, `ps` and Git. Use `_FILE` secrets, `pg_service.conf` + `.pgpass` (0600), or a secret manager, and rotate anything that was ever committed.

**Next:** [Lesson 13.4: SQL Injection Prevention](4_sql_injection_prevention.md). Every gate in this lesson checks *who* connects. SQL injection gets in through the front door: the API's own trusted connection, sending SQL the attacker wrote. You'll attack an unsafe ShopNest endpoint five ways, then close it with parameterized queries.
