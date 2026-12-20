# Running tests

`flock test` runs a Laravel project's tests on a database that only this run uses. Test runs in other [worktrees](worktrees.md), in other terminals or by other coding agents never share it, so they can't break each other's runs, for example with `migrate:fresh` on the same database at the same time. This holds for the PostgreSQL, MySQL and MariaDB servers Flock runs; tests on SQLite, on another server, or on MySQL or MariaDB through `DB_SOCKET` run as they are, on the database they name, so runs of those can still collide (see [Which database server](#which-database-server)).

```bash
cd ~/Code/acme
flock test
flock test --parallel
flock test --filter=CheckoutTest
```

It runs the tests with the PHP version the project uses: `vendor/bin/pest`, or `php artisan test` in a Laravel project without Pest (it runs PHPUnit, and `--parallel` with ParaTest), else `vendor/bin/phpunit`. Every argument goes to the tests, except `--keep` (see below), which has to come first. `flock test` exits with the tests' exit code.

Flock has to be running, with the database server the tests use started.

## The run's database

Before the tests start, Flock creates an empty database named after the tests' database, with `_testing` added when the name doesn't end with it, then `_p` and the process number: `acme_testing` gives `acme_testing_p48213`. When that name is taken, for example by a database kept with `--keep`, a few random characters are added. Flock hands the name to the tests in `DB_DATABASE`. Tests that use `RefreshDatabase` or `DatabaseMigrations` run the migrations on it, like on any test database.

With `--parallel`, Laravel makes a database for each process from that name (`acme_testing_p48213_test_1`, `acme_testing_p48213_test_2`, …), so those are the run's too.

When the tests are over, passed, failed or stopped with <kbd>Ctrl</kbd>+<kbd>C</kbd>, Flock drops the run's databases. <kbd>Ctrl</kbd>+<kbd>C</kbd> while Flock is still making the database stops the run before the tests start, and drops it too; when it stopped the server's answer about a database it was making, the next run drops that one. When a run can't clean up, for example because it was killed, the next `flock test` on the same database server drops its databases, once its tests have ended. On Windows, where the tests can't keep the run's lock, it may drop them while tests left running by a killed `flock test` still use them. Flock only ever drops databases it made for a run.

To look into a failure, keep the databases:

```bash
flock test --keep --filter=CheckoutTest
```

Flock then says which database it kept. It's yours from then on: drop it and the databases of its parallel processes yourself, with your database client, or with `dropdb acme_testing_p48213` for PostgreSQL.

## Which database server

`flock test` finds the database the tests use the way Laravel does: `DB_CONNECTION`, `DB_HOST`, `DB_PORT`, `DB_DATABASE`, `DB_SOCKET`, `DB_URL` and `DATABASE_URL` (Laravel 11's URL and the one before) from the environment, then from `phpunit.xml` (or `phpunit.xml.dist`, or the configuration you give with `-c` or `--configuration`), then from `.env.<APP_ENV>` (`.env.testing` when `APP_ENV` is `testing`), else `.env`, with their `${…}` references resolved. A URL's driver, host, port and database, then its query's (`?database=…`), win over the other settings, as in Laravel, and Flock puts the run's database in each URL that is set: one the app doesn't read changes nothing. When `DB_URL` and `DATABASE_URL` point to different servers, `flock test` stops with an error, since it can't tell which one the tests use: unset the one `config/database.php` doesn't read. The same goes for a URL that leads away from the Flock server `DB_CONNECTION`, `DB_HOST` and `DB_PORT` name, as a `DATABASE_URL` left from before Laravel 11 may: unset it if the app doesn't read it.

- **PostgreSQL, MySQL and MariaDB that Flock runs:** the run gets its own database there.
- **SQLite, a server Flock doesn't run** (in Docker, on another machine), **or MySQL and MariaDB through `DB_SOCKET`:** the tests run as they are, on the database they name.

The projects need no change: an environment variable wins over a `<env name="DB_DATABASE" …/>` in `phpunit.xml`, `force="true"` included, because Laravel reads `$_SERVER` first. A `<server name="DB_DATABASE" …/>` wins over it, so then `flock test` stops with an error instead of running the tests on the shared database: use `<env>` instead. The same goes for a `DB_URL` in `<server>`.

When Laravel's configuration is cached (`bootstrap/cache/config.php`), the tests read the database from it and not from the environment, so `flock test` stops with an error too: run `php artisan config:clear` first.
