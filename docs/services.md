# Databases & services

Flock installs databases, caches, search engines and object storage as native processes. They start in the background with Flock and shut down cleanly. Every build is downloaded from Flock's signed package list and checked before it is installed — nothing is compiled on your machine.

## Available services

| Service | Category | Port | Versions |
| --- | --- | --- | --- |
| PostgreSQL | Database | 5432 | 18, 17, 16, 15, 14 |
| MySQL | Database | 3306 | 9.7, 8.4, 8.0 |
| MariaDB | Database | 3306 | 12.3, 11.8, 11.4, 10.11 |
| MongoDB | Database | 27017 | 9.0, 8.0, 7.0 |
| Valkey | Cache & queue | 6379 | 9.1 |
| Redis | Cache & queue | 6379 | 8.10, 8.4, 7.4, 7.2 (macOS only; on Windows and Linux use Valkey) |
| RabbitMQ | Cache & queue | 5672 | 4.4 |
| Meilisearch | Search | 7700 | 1.x |
| Typesense | Search | 8108 | 30, 29 (macOS and Linux) |
| RustFS | Storage | 9000 | 1.x |

PostgreSQL has its own section. See [PostgreSQL](postgres.md).

## Installing and removing

Without a version, Flock installs the newest one. A different port lets two services that normally share one run side by side, for example MySQL and MariaDB: when you install MariaDB while MySQL already uses 3306, Flock suggests 3307. Uninstalling keeps your data unless you ask for it to be deleted.

Installing another version of a service you already have doesn't switch to it: the current one keeps running until you switch. When you uninstall the active version, the newest other installed version takes over.

:::app
Open **Settings…** from the Flock panel and go to **Services**. Switch the filter from **Installed** to **All** to see every service, and select one. Pick a **Version** and **Port**, then click the install button, for example **Install MySQL 8.4.x** (it shows the exact release; on Linux, it's **Install**).

![Installing a service in Settings → Services](screenshot:settings-services-install)

Once a service is installed:

- **Start** and **Stop** it from its row.
- **Switch…** to another version, or **Update to …** the installed one, from its detail.
- Change its port with **Change…** next to **Port** in the detail (macOS and Linux), or the **Port…** button on its row (Windows).
- Remove it from the **⋯** menu: **Uninstall MySQL 8.4…** on macOS (**Uninstall…** on Linux), which asks whether to keep the data (**Uninstall, Keep Data** or **Uninstall and Delete Data**), or **Uninstall…** on Windows, where you tick **Also delete its data** to remove it.
- The service footer shows **Last checked** and **Check for Updates**. When several installed lines have updates, choose **Install all updates (N)** and confirm the listed lines and versions.
  Catalog service lines update one at a time. A failed or canceled line stops the batch, and the job card keeps its retry, dismiss, cancel, and log controls when those actions apply.
:::

:::cli
```bash
flock services                         # list services and their state
flock services install postgres
flock services install mysql 8.4
flock services install valkey
flock services install mariadb 11.8 --port 3307
flock services update mysql
flock services use mysql 8.0           # switch to another installed version
flock services list mysql              # versions, updates and data sizes
flock services create-db mysql acme
flock services uninstall mysql
flock services uninstall mysql --delete-data
```

`create-db` works for PostgreSQL, MySQL and MariaDB while the service is running. `--port` doesn't apply to PostgreSQL.
:::

## MySQL and MariaDB settings

To match a server setting your production database uses, such as `sql_mode` or `max_allowed_packet`, add it to `my.cnf` in the version's data directory, for example `services/mysql/data/8.4/my.cnf` in [Flock's data directory](configuration.md). Flock creates the file the first time it starts the server, never overwrites it, and ignores every other `my.cnf` on your machine.

```ini
[mysqld]
sql_mode = STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO
max_allowed_packet = 256M
```

MySQL and MariaDB don't share every setting, and the server doesn't start when the file names one it doesn't know. For example, MySQL's full-text n-gram parser settings are MySQL only:

```ini
# MySQL only
[mysqld]
ngram_token_size = 3
innodb_ft_enable_stopword = 0
```

Restart Flock (`flock restart`) to apply a change. Each version has its own data directory, so it has its own file. Flock sets the port, socket, bind address and directories itself, so those are ignored in the file.

On MySQL, `SET PERSIST` also keeps a setting across restarts, in `mysqld-auto.cnf` next to `my.cnf`. MySQL doesn't persist the settings Flock manages. If one of them is added to that file by hand, Flock doesn't start the server, and names the file and setting to remove.

## Connecting from Laravel

:::app
Each service's detail in **Settings → Services** shows its **Environment Variables**, with a copy button, and its connection URL. If [TablePlus](https://tableplus.com) is installed, **Open** connects to the service in it.
:::

These are the defaults:

### PostgreSQL

User `postgres`, no password. See [PostgreSQL](postgres.md) for databases and versions.

```bash
DB_CONNECTION=pgsql
DB_HOST=127.0.0.1
DB_PORT=5432
DB_DATABASE=laravel
DB_USERNAME=postgres
DB_PASSWORD=
```

### MySQL / MariaDB

User `root`, no password. MariaDB uses `DB_CONNECTION=mariadb`.

```bash
DB_CONNECTION=mysql
DB_HOST=127.0.0.1
DB_PORT=3306
DB_DATABASE=laravel
DB_USERNAME=root
DB_PASSWORD=
```

### MongoDB

Uses the [mongodb/laravel-mongodb](https://github.com/mongodb/laravel-mongodb) package and PHP's `mongodb` extension.

```bash
DB_CONNECTION=mongodb
MONGODB_URI=mongodb://127.0.0.1:27017
MONGODB_DATABASE=laravel
```

### Redis / Valkey

```bash
REDIS_CLIENT=phpredis
REDIS_HOST=127.0.0.1
REDIS_PASSWORD=null
REDIS_PORT=6379
```

`redis-cli` and `valkey-cli` are on your PATH. `redis-cli` talks to Redis when it is installed, else to Valkey. When neither is installed, it offers to install Valkey and start it.

### RabbitMQ

The settings of the [vladimir-yuldashev/laravel-queue-rabbitmq](https://github.com/vyuldashev/laravel-queue-rabbitmq) queue driver. The user `guest` can only log in from your own machine.

```bash
QUEUE_CONNECTION=rabbitmq
RABBITMQ_HOST=127.0.0.1
RABBITMQ_PORT=5672
RABBITMQ_USER=guest
RABBITMQ_PASSWORD=guest
RABBITMQ_VHOST=/
```

RabbitMQ includes a management UI in the browser, 10000 above its port (http://127.0.0.1:15672, user `guest`, password `guest`). It also uses two more ports on your machine for its own command-line tools, 20000 and 20001 above its port (25672 and 25673). Your own settings go in `rabbitmq.conf` in its data folder; Flock sets the addresses and ports itself.

### Meilisearch

No API key is needed locally.

```bash
SCOUT_DRIVER=meilisearch
MEILISEARCH_HOST=http://127.0.0.1:7700
MEILISEARCH_KEY=
```

### Typesense

```bash
SCOUT_DRIVER=typesense
TYPESENSE_HOST=127.0.0.1
TYPESENSE_PORT=8108
TYPESENSE_PROTOCOL=http
TYPESENSE_API_KEY=flock
```

### RustFS (S3-compatible storage)

Flock serves RustFS over HTTPS at `rustfs.test`, and its web console at `https://rustfs-console.test/rustfs/console/`. Create a bucket named `laravel` in the console.

```bash
FILESYSTEM_DISK=s3
AWS_ACCESS_KEY_ID=rustfsadmin
AWS_SECRET_ACCESS_KEY=rustfsadmin
AWS_DEFAULT_REGION=us-east-1
AWS_BUCKET=laravel
AWS_ENDPOINT=https://rustfs.test
AWS_URL=https://rustfs.test/laravel
AWS_USE_PATH_STYLE_ENDPOINT=true
```

Over HTTPS, a page on `https://` can upload straight to a presigned URL, as Livewire and Filament file uploads do. Safari blocks requests from an HTTPS page to `http://127.0.0.1` as mixed content. Uploads from the browser also need a CORS rule on the bucket that allows your site's origin, as on S3.

The API still answers on `127.0.0.1` at RustFS's port, 9000 by default, and the console on the next port, 9001 by default. `flock services` and the service's detail in Settings show the port you installed it with.

A site or proxy named `rustfs` or `rustfs-console` keeps its name, and Flock shows a warning. The settings Flock suggests then use `127.0.0.1` for that name. With the default ports, that's `http://127.0.0.1:9000` for the API, or `http://127.0.0.1:9001/rustfs/console/` for the console. Until the web server starts (for example, while another program holds the HTTPS port), the suggested settings use `127.0.0.1` for both.

## Valkey or Redis?

Valkey is the open-source Redis: the same commands, and Laravel's Redis settings work with it unchanged. Flock offers it on every platform. Redis itself is available on macOS only.
