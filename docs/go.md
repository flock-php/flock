# Go

Flock serves [Laravel for Go](https://laravel.com/go/docs) apps next to your PHP, Node.js and Rust sites, and brings what they need: the Go toolchain and the `laravel` command.

## Creating an app

```bash
cd ~/Code            # a parked folder
laravel new my-app --go
```

The `laravel` command comes with Flock, which keeps it at the newest release, and it makes PHP and [Rust](rust.md) apps too. If you installed Laravel's installer with Composer before, your shell runs whichever `laravel` comes first on your PATH. `flock go list` says when that is the old one: put Flock's `bin` folder, which it names, ahead of it.

Go itself is a large download, so Flock gets it the first time a Go app needs it: `laravel new` downloads it while it makes the app, from Flock's signed package list. The app is then at `http://my-app.test`.

Go builds by itself: it needs no C compiler.

## How an app is served

A project whose `go.mod` requires `go.laravel.com` is a Go app: in a project folder it's served as one right away.

Flock runs the app's development processes for you. The first visit to `http://my-app.test` starts `laravel dev` in the project: the web server, a queue worker and Vite. A Go app is compiled before it starts, which can take a minute or two the first time: the page that shows meanwhile says which package is being compiled and how far the build is, and switches to the app once it answers. Later starts only build what changed. Changes to the code rebuild and restart the server, and changes to the frontend hot-reload.

![The page a Go app shows while it compiles](screenshot:go-compiling)

If the code doesn't compile, the page shows the compiler's error until you fix it: save, and the app is built again.

![The page a Go app shows when it doesn't compile](screenshot:go-build-failed)

The server gets a port of its own (`SERVER_PORT`), the same one every time while it's free, and the site's address as its `APP_URL`, so nothing in the project's `.env` needs to name either. After 30 minutes without visits it stops again, until the next one.

:::app
In **Settings → Sites**, a Go app's **Type** is **Go**. Its **Dev server** section shows whether it runs, with **Start**, **Stop** and **Restart**, and its output below.
:::

:::cli
```bash
flock type go            # serve the current project as a Go app
flock logs my-app        # the output of laravel dev
```
:::

If Go is missing when a Go app is first served, Flock installs it in the background, and the site says so until it is there.

A Go app can be [shared](sharing.md#rust-and-go-apps) at a public address like any other site.

## The database

A new app uses PostgreSQL, in a database named `laravel`. With Flock's [PostgreSQL](postgres.md) running:

```bash
laravel migrate          # offers to create the database when it isn't there
```

## HTTPS

A [secured](https.md) site needs nothing in the project: Flock gives the app its `https://` address as `APP_URL`, so the app knows it is served over HTTPS.

Flock's web server sits in front of the app, so the app sees every request coming from your own machine. To have it read the forwarded headers instead, trust Flock's web server in `bootstrap/app.go`:

```go
Middleware: func(m *laravel.Middleware, cfg *config.Config) {
    m.Proxies = []string{"127.0.0.1"}
    // ...
},
```

## Go and the Laravel CLI

Flock has one version of each, the newest release, with `go` and `gofmt` on your PATH.

```bash
flock go install         # install them, or update to the newest
flock go list            # what the commands run
```

Flock updates the Laravel CLI by itself when a new release is out. Go stays at the version it was installed with until you run `flock go install`. An app whose `go.mod` asks for a newer Go still builds: Go downloads that version for it.

An editor that asks where Go is (its `GOROOT`) can be given the `go/current` folder in [Flock's data folder](configuration.md): it is always the Go Flock installed, whatever its version.

If you have Go already, Flock uses yours and installs only the Laravel CLI.

## Windows: Smart App Control

Smart App Control only runs programs that are signed or that Microsoft's reputation service already knows, and every app you compile is neither. What that means, and what to do about it, is the same as for [Rust apps](rust.md#windows-smart-app-control).
