//! Shared state of the main window and the other windows: the daemon's status, polled every two
//! seconds, and the actions on it (restart, settings). Windows subscribe to changes.

use std::cell::{Cell, RefCell};
use std::collections::HashSet;
use std::rc::Rc;
use std::time::{Duration, Instant};

use gtk::{gio, glib};

use crate::api::{Client, Error, SettingsChange, Status};
use crate::i18n::tr;
use crate::installation;
use crate::links::Link;
use crate::paths;

/// How often the daemon is asked for its status.
const POLL_INTERVAL: Duration = Duration::from_secs(2);
/// How long a daemon that should run may not answer before the app says so (is_down).
const DOWN_AFTER: Duration = Duration::from_secs(10);

#[derive(Default)]
pub struct AppModel {
    status: RefCell<Option<Status>>,
    /// Why the status couldn't be read (the daemon isn't running); replaced by every poll.
    error: RefCell<Option<String>>,
    /// The last failed user action (restart, a toggle). Polls leave it alone, so it stays until
    /// it is dismissed or the next action succeeds.
    action_error: RefCell<Option<String>>,
    needs_setup: Cell<bool>,
    restarting: Cell<bool>,
    /// Since when a daemon that should run hasn't answered (see is_down).
    unanswered_since: Cell<Option<Instant>>,
    /// The user is quitting: nothing starts Flock any more.
    quitting: Cell<bool>,
    /// What to do once the command that runs is done: the user's Quit, which must stop Flock.
    after_command: RefCell<Option<Box<dyn FnOnce()>>>,
    polling: Cell<bool>,
    /// A flock:// link the pane it opened asks about once its data is loaded.
    link: RefCell<Option<Link>>,
    listeners: RefCell<Vec<Rc<dyn Fn()>>>,
    /// Worktrees whose job a progress dialog follows, by folder: their failures aren't notified.
    followed_worktrees: RefCell<HashSet<String>>,
}

impl AppModel {
    pub fn new() -> Rc<Self> {
        let model = Rc::new(Self::default());
        model.needs_setup.set(installation::needs_setup());
        model
    }

    pub fn status(&self) -> Option<Status> {
        self.status.borrow().clone()
    }

    pub fn error(&self) -> Option<String> {
        self.error.borrow().clone()
    }

    pub fn action_error(&self) -> Option<String> {
        self.action_error.borrow().clone()
    }

    pub fn dismiss_error(&self) {
        self.action_error.replace(None);
        self.changed();
    }

    /// Flock isn't set up for this user yet, and the app can do it.
    pub fn needs_setup(&self) -> bool {
        self.needs_setup.get()
    }

    pub fn is_restarting(&self) -> bool {
        self.restarting.get()
    }

    /// The daemon doesn't answer because the user stopped Flock, not because something is wrong.
    pub fn is_off(&self) -> bool {
        self.status.borrow().is_none() && paths::stopped().exists()
    }

    /// Flock should run and doesn't: no answer for a while, though the user didn't stop it. Not at
    /// once: a daemon that starts (with the computer, beside the app) answers only after its first reload.
    pub fn is_down(&self) -> bool {
        self.unanswered_since.get().is_some_and(|since| since.elapsed() >= DOWN_AFTER)
    }

    /// Called with every poll that got no answer.
    fn unanswered(&self) {
        if self.needs_setup() || self.is_restarting() || paths::stopped().exists() {
            // Nothing is expected to answer; the wait starts when one is.
            self.unanswered_since.set(None);
        } else if self.unanswered_since.get().is_none() {
            self.unanswered_since.set(Some(Instant::now()));
        }
    }

    pub fn link(&self) -> Option<Link> {
        self.link.borrow().clone()
    }

    pub fn set_link(&self, link: Option<Link>) {
        self.link.replace(link);
    }

    pub fn follow_worktree(&self, path: &str) {
        self.followed_worktrees.borrow_mut().insert(path.to_owned());
    }

    pub fn unfollow_worktree(&self, path: &str) {
        self.followed_worktrees.borrow_mut().remove(path);
    }

    pub fn follows_worktree(&self, path: &str) -> bool {
        self.followed_worktrees.borrow().contains(path)
    }

    /// Calls f after every change, from now on.
    pub fn subscribe(&self, f: impl Fn() + 'static) {
        self.listeners.borrow_mut().push(Rc::new(f));
    }

    fn changed(&self) {
        // A listener may subscribe another one (a window opening), so not while iterating the list.
        let listeners = self.listeners.borrow().clone();
        for f in listeners {
            f();
        }
    }

    pub fn start_polling(self: &Rc<Self>) {
        self.refresh();
        let this = self.clone();
        glib::timeout_add_local(POLL_INTERVAL, move || {
            this.refresh();
            glib::ControlFlow::Continue
        });
    }

    /// Reads the status now.
    pub fn refresh(self: &Rc<Self>) {
        if self.polling.replace(true) {
            return;
        }
        let this = self.clone();
        glib::spawn_future_local(async move {
            let result = gio::spawn_blocking(|| Client.status()).await.expect("status request");
            this.polling.set(false);
            match result {
                Ok(status) => this.apply(status),
                Err(e) => {
                    this.status.replace(None);
                    this.error.replace(Some(e.to_string()));
                    this.unanswered();
                }
            }
            // `flock install` or `flock uninstall` in a terminal changes it while the app runs.
            this.needs_setup.set(installation::needs_setup());
            this.changed();
        });
    }

    fn apply(&self, status: Status) {
        self.status.replace(Some(status));
        self.error.replace(None);
        self.unanswered_since.set(None);
    }

    pub fn apply_status(&self, status: Status) {
        self.apply(status);
        self.changed();
    }

    /// Changes settings; on failure, report gets the error (the banner of the window that asked).
    pub fn change_settings(self: &Rc<Self>, change: SettingsChange, report: impl Fn(Option<String>) + 'static) {
        self.perform(move |client| client.update_settings(&change), report);
    }

    /// Runs a request that answers with the new status, from a background thread.
    pub fn perform(
        self: &Rc<Self>,
        f: impl FnOnce(Client) -> Result<Status, Error> + Send + 'static,
        report: impl Fn(Option<String>) + 'static,
    ) {
        let this = self.clone();
        glib::spawn_future_local(async move {
            match gio::spawn_blocking(move || f(Client)).await.expect("request") {
                Ok(status) => {
                    this.apply(status);
                    report(None);
                }
                Err(e) => report(Some(e.to_string())),
            }
            this.changed();
        });
    }

    /// Runs `flock restart`, which also starts a stopped daemon.
    pub fn restart(self: &Rc<Self>) {
        self.lifecycle("restart", |_| {});
    }

    /// Runs `flock start` after `stop`.
    pub fn start(self: &Rc<Self>) {
        self.lifecycle("start", |_| {});
    }

    /// Runs `flock stop`: the daemon and everything it runs stop until `start` or until the app is
    /// opened again (also at login, when it opens then).
    pub fn stop(self: &Rc<Self>) {
        self.lifecycle("stop", |_| {});
    }

    /// Stops Flock for the user's Quit, then calls done with why it could not be stopped (None when
    /// it was). A start or restart that runs finishes first: Quit must not leave Flock running.
    pub fn stop_then(self: &Rc<Self>, done: impl FnOnce(Option<String>) + 'static) {
        if self.restarting.get() {
            let this = self.clone();
            self.after_command.replace(Some(Box::new(move || this.stop_then(done))));
            return;
        }
        self.quitting.set(true);
        let this = self.clone();
        self.lifecycle("stop", move |error| {
            // The quit may be cancelled when Flock could not be stopped: it is used on.
            this.quitting.set(error.is_none());
            done(error);
        });
    }

    /// Opening the app starts Flock, also at login when it opens then ("Open Flock at login"): the
    /// daemon doesn't start by itself.
    pub fn start_on_launch(self: &Rc<Self>) {
        if self.needs_setup() {
            return;
        }
        let this = self.clone();
        glib::spawn_future_local(async move {
            let running = gio::spawn_blocking(|| Client.status().is_ok()).await.unwrap_or(false);
            if !running && !this.needs_setup() {
                this.start();
            }
        });
    }

    /// Runs one command at a time, like the Windows tray: one that comes while another runs is
    /// ignored. done gets the command's error, None when it succeeded or was ignored.
    fn lifecycle(self: &Rc<Self>, command: &'static str, done: impl FnOnce(Option<String>) + 'static) {
        // Once the user quits, only the stop runs: a start beside it would leave Flock running.
        if self.quitting.get() && command != "stop" {
            done(None);
            return;
        }
        if self.restarting.replace(true) {
            done(None);
            return;
        }
        self.changed();
        let this = self.clone();
        glib::spawn_future_local(async move {
            let out = gio::spawn_blocking(move || installation::run(&[command])).await.expect("flock command");
            this.restarting.set(false);
            let error = if out.ok { None } else { Some(out.text) };
            this.action_error.replace(error.clone());
            this.changed();
            this.refresh();
            done(error);
            if let Some(next) = this.after_command.take() {
                next();
            }
        });
    }

    /// Reports a failed action in the main window's banner.
    pub fn report(&self, error: Option<String>) {
        self.action_error.replace(error);
        self.changed();
    }

    /// "Running · v1.2", "Needs attention · v1.2", "Not running" or "Not set up".
    pub fn headline(&self) -> String {
        match (self.status.borrow().as_ref(), self.needs_setup()) {
            (_, true) => tr!("menu.status.not_set_up").to_owned(),
            (Some(s), _) if s.is_degraded() => tr!("app.needs_attention_version", version = display_version(&s.version)),
            (Some(s), _) => tr!("app.running_version", version = display_version(&s.version)),
            (None, _) if paths::stopped().exists() => tr!("menu.status.stopped").to_owned(),
            (None, _) => tr!("sites.proxy.not_running").to_owned(),
        }
    }
}

/// "v1.2" for a release; a dev build's "dev-<hash>" as it is.
fn display_version(version: &str) -> String {
    if version.starts_with(|c: char| c.is_ascii_digit()) { format!("v{version}") } else { version.to_owned() }
}
