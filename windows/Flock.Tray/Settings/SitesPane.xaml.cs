using Flock.Kit;
using Flock.Tray.Features.Sites;
using Flock.Tray.Infrastructure;
using Flock.Tray.ViewModels;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Controls;
namespace Flock.Tray.Settings;

/// <summary>
///     The sites in a list, and the selected one's details beside it, as in Services: its address,
///     domains and document root, its PHP and Node.js versions and what serves it (see
///     <see cref="SiteDetailViewModel" />). Each site runs on php-cgi or on FrankenPHP (classic, or
///     Laravel Octane's worker mode). Proxies (`flock proxy`) follow the sites in a group of their own.
///     The details are XAML views over view models; the pane runs their actions and dialogs.
/// </summary>
internal sealed partial class SitesPane : UserControl, ISettingsPane, ISiteDetailHost
{
    private readonly RuntimeService Model;
    private readonly SettingsWindow Window;
    private readonly Dictionary<string, Task> actions = [];
    private readonly DeepLinkCoordinator deepLinks;
    private readonly bool loaded;

    // Sites whose FrankenPHP (or dev server) restart is in flight.
    private readonly HashSet<string> restarting = [];
    private readonly SitesViewModel viewModel;
    private readonly SiteDetailViewModel siteDetail;
    private readonly WorktreeDetailViewModel worktreeDetail;
    private readonly ProxyDetailViewModel proxyDetail;
    // The output of the selected Node.js site's dev server, site's Reverb or proxy's command.
    private readonly OutputViewModel output;
    private bool active;
    private CancellationTokenSource? activeLifetime;
    private Task pendingSecure = Task.CompletedTask;
    private (string Path, string FallbackName)? pendingNewApp;

    public SitesPane(SettingsWindow window, RuntimeService model, DeepLinkCoordinator deepLinks)
    {
        Window = window;
        Model = model;
        viewModel = new SitesViewModel(model.Sites);
        output = new OutputViewModel(model.Sites, log => App.Current.OpenLog(new LogsViewModel.ServiceSource(log)));
        siteDetail = new SiteDetailViewModel(this, output);
        worktreeDetail = new WorktreeDetailViewModel(this, output);
        proxyDetail = new ProxyDetailViewModel(this, output);
        this.deepLinks = deepLinks;
        InitializeComponent();
        SiteDetails.DataContext = siteDetail;
        WorktreeDetails.DataContext = worktreeDetail;
        ProxyDetails.DataContext = proxyDetail;
        DataContext = viewModel;
        loaded = true;
        Model.Changed += StateChanged;
        viewModel.SelectionChanged += RefreshDetail;
        RefreshDetail();
    }

    public SitesPane(SettingsWindow window, RuntimeService model) : this(window, model, new DeepLinkCoordinator(model))
    {
    }

    public string Title => Strings.Settings_Pane_Sites;
    public string Subtitle => Strings.Sites_Subtitle;
    public UIElement Root => this;
    public bool ScrollsItself => true;

    public async Task ActivateAsync(CancellationToken hidden)
    {
        active = true;
        activeLifetime?.Dispose();
        activeLifetime = CancellationTokenSource.CreateLinkedTokenSource(hidden);
        ApplyStatus();
        RefreshDetail(); // the output reads again
        await HandlePendingSecureAsync(hidden);
    }

    public Task ReleaseAsync()
    {
        active = false;
        pendingNewApp = null;
        output.Stop();
        activeLifetime?.Cancel();
        Model.Changed -= StateChanged;
        viewModel.SelectionChanged -= RefreshDetail;
        return DrainAsync();
    }

    public void Hidden()
    {
        active = false;
        output.Stop();
        activeLifetime?.Cancel();
    }

    private void StateChanged()
    {
        ApplyStatus();
        if (active && Model.PendingSecure is not null && pendingSecure.IsCompleted)
        {
            pendingSecure = ObservePendingSecureAsync(activeLifetime?.Token ?? CancellationToken.None);
        }
    }

    private async Task ObservePendingSecureAsync(CancellationToken cancellationToken)
    {
        try
        {
            await HandlePendingSecureAsync(cancellationToken);
        }
        catch (OperationCanceledException) when (cancellationToken.IsCancellationRequested)
        {
        }
        catch (Exception error)
        {
            App.Log(error);
        }
    }

    private void Start(string resource, Func<Task> action, bool refreshAfter = true)
    {
        if (actions.TryGetValue(resource, out var running) && !running.IsCompleted)
        {
            return;
        }
        actions[resource] = ObserveActionAsync(resource, action, refreshAfter);
    }

    private async Task ObserveActionAsync(string resource, Func<Task> action, bool refreshAfter)
    {
        try
        {
            await action();
        }
        catch (OperationCanceledException) when (activeLifetime?.IsCancellationRequested == true)
        {
        }
        catch (Exception error)
        {
            App.Log(error);
        }
        finally
        {
            actions.Remove(resource);
            if (refreshAfter)
            {
                RefreshDetail();
            }
        }
    }

    private async Task UpdateSiteAsync(string site, SiteChange change, Func<Action?>? setDraft)
    {
        var rollback = setDraft?.Invoke();
        try
        {
            var outcome = await Model.Sites.UpdateAsync(site, change);
            if (outcome == OperationOutcome.Succeeded)
            {
                return;
            }
            rollback?.Invoke();
            if (outcome == OperationOutcome.Failed)
            {
                viewModel.Apply(Model.Status);
            }
            RefreshDetail();
        }
        catch
        {
            rollback?.Invoke();
            RefreshDetail();
            throw;
        }
    }

    private async Task DrainAsync()
    {
        var tasks = actions.Values.Append(pendingSecure).ToArray();
        if (tasks.Length > 0)
        {
            await Task.WhenAll(tasks);
        }
        activeLifetime?.Dispose();
        activeLifetime = null;
    }

    private async Task HandlePendingSecureAsync(CancellationToken hidden)
    {
        var resolution = await deepLinks.ConsumeSecureAsync(hidden);
        if (resolution is null)
        {
            return;
        }
        if (resolution.Site is { } site)
        {
            viewModel.Select(site);
        }
        if (resolution.Site is null)
        {
            await Ui.Inform(Window.XamlRoot, resolution.Title, resolution.Message);
            return;
        }
        if (await Window.Confirm(resolution.Title, resolution.Message, Strings.Sites_Secure))
        {
            await Model.Sites.UpdateAsync(resolution.Site, new SiteChange(Secured: true), hidden);
        }
    }

    /// <summary>Asks for a folder, then for the domain to serve it as (<see cref="AddSiteView"/>), and adds it.</summary>
    private async Task AddSiteAsync()
    {
        if (await Window.PickFolder() is not { } path)
        {
            return;
        }
        var folder = Path.GetFileName(Path.TrimEndingDirectorySeparator(path));
        var form = new AddSiteView(folder, Model.Status?.Dns.Tld is { Length: > 0 } tld ? tld : "test");
        var dialog = new ContentDialog
        {
            Title = Localization.Format(Strings.Sites_AddSiteTitle, folder),
            Content = form,
            PrimaryButtonText = Strings.Common_Add,
            CloseButtonText = Strings.Common_Cancel,
            DefaultButton = ContentDialogButton.Primary,
            XamlRoot = Window.XamlRoot,
        };
        if (await dialog.ShowAsync() == ContentDialogResult.Primary)
        {
            await Model.Sites.LinkAsync(path, form.Domain);
        }
    }

    private async Task RemoveSiteAsync(Status.Site site)
    {
        if (await Window.Confirm(Localization.Format(Strings.Common_RemoveQuestion, site.Name), Localization.Format(Strings.Sites_RemoveSiteDetails, site.Domain), Strings.Common_Remove, true))
        {
            await Model.Sites.UnlinkAsync(site.Name);
        }
    }

    internal void Select(string name)
    {
        var previous = viewModel.Selected;
        var previousProxy = viewModel.SelectedProxy;
        // Before the pane was shown (a notification opening it), its rows aren't there yet.
        viewModel.Apply(Model.Status);
        viewModel.Select(name);
        if (!ReferenceEquals(previous, viewModel.Selected) || !ReferenceEquals(previousProxy, viewModel.SelectedProxy))
        {
            DetailScroller.ChangeView(null, 0, null, true);
        }
    }

    private void ApplyStatus()
    {
        var selectedBefore = viewModel.Selected;
        var proxyBefore = viewModel.SelectedProxy;
        var changed = viewModel.Apply(Model.Status);
        if (pendingNewApp is { } pending && FindCreatedSite(Model.Status, pending.Path, pending.FallbackName) is { } created)
        {
            pendingNewApp = null;
            viewModel.Select(created.Name);
            if (!ReferenceEquals(selectedBefore, viewModel.Selected) || !ReferenceEquals(proxyBefore, viewModel.SelectedProxy))
            {
                DetailScroller.ChangeView(null, 0, null, true);
                return;
            }
        }
        if (changed && ReferenceEquals(selectedBefore, viewModel.Selected) && ReferenceEquals(proxyBefore, viewModel.SelectedProxy))
        {
            RefreshDetail();
        }
    }

    /// <summary>Shows the selection's details again, and reads the output they show (or stops reading).</summary>
    private void RefreshDetail()
    {
        if (ShowDetail() is { } shown)
        {
            output.Show(shown.Log, shown.Live && active);
        }
        else
        {
            output.Stop();
        }
    }

    /// <summary>Shows the selected site's, worktree's or proxy's details; the output they show, if any.</summary>
    private OutputSource? ShowDetail()
    {
        if (!loaded)
        {
            return null;
        }
        // A proxy: the site list has no selection, and the other way round.
        if (viewModel.SelectedProxy is { } proxy)
        {
            SiteList.SelectedItem = null;
            if (!ReferenceEquals(ProxyList.SelectedItem, proxy))
            {
                ProxyList.SelectedItem = proxy;
            }
            siteDetail.Hide();
            worktreeDetail.Hide();
            proxyDetail.Update(proxy.Snapshot);
            return proxyDetail.Output;
        }
        proxyDetail.Hide();
        // No sites: the pane shows its empty state instead (HasSites).
        if (viewModel.Selected is not { } row)
        {
            siteDetail.Hide();
            worktreeDetail.Hide();
            return null;
        }
        ProxyList.SelectedItem = null;
        if (!ReferenceEquals(SiteList.SelectedItem, row))
        {
            SiteList.SelectedItem = row;
        }
        if (row.Snapshot.IsWorktree)
        {
            siteDetail.Hide();
            worktreeDetail.Update(row.Snapshot, Model.Status);
            return worktreeDetail.Output;
        }
        worktreeDetail.Hide();
        siteDetail.Update(row.Snapshot, row, Model.Configuration.Current, Model.Status, restarting.Contains(row.Name), restartingReverb.Contains(row.Name));
        return siteDetail.Output;
    }

    private void AddSiteClicked(object sender, RoutedEventArgs args)
    {
        Start("add-site", AddSiteAsync, false);
    }

    private void NewAppClicked(object sender, RoutedEventArgs args)
    {
        Start("create-app", NewAppAsync, false);
    }

    /// <summary>Asks for a name, template and parent folder, then creates and links the project.</summary>
    private async Task NewAppAsync()
    {
        var token = activeLifetime?.Token ?? CancellationToken.None;
        List<AppTemplate> templates;
        try
        {
            templates = await Model.Sites.AppTemplatesAsync(token);
        }
        catch (OperationCanceledException) when (token.IsCancellationRequested)
        {
            return;
        }
        catch (Exception error)
        {
            if (token.IsCancellationRequested)
            {
                return;
            }
            App.Log(error);
            await new ContentDialog
            {
                Title = Strings.Sites_NewAppLoadError,
                Content = error.Message,
                CloseButtonText = Strings.Common_Ok,
                DefaultButton = ContentDialogButton.Close,
                XamlRoot = Window.XamlRoot
            }.ShowAsync();
            return;
        }
        if (token.IsCancellationRequested)
        {
            return;
        }
        if (templates.Count == 0)
        {
            await new ContentDialog
            {
                Title = Strings.Sites_NewAppLoadError,
                CloseButtonText = Strings.Common_Ok,
                DefaultButton = ContentDialogButton.Close,
                XamlRoot = Window.XamlRoot
            }.ShowAsync();
            return;
        }
        var tld = Model.Status?.Dns.Tld is { Length: > 0 } t ? t : "test";
        var hasRunningDb = Model.Status?.Extras.Any(s => s.Id is "mysql" or "mariadb" && s.Up) ?? false;

        var nameBox = new TextBox { Header = Strings.Sites_NewAppName, PlaceholderText = "my-app" };
        // The daemon lists its default first.
        var templateBox = new ComboBox
        {
            Header = Strings.Sites_NewAppTemplate,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            ItemsSource = templates.Select(tmpl => new ComboBoxItem { Content = tmpl.Name, Tag = tmpl }).ToList(),
            SelectedIndex = 0
        };

        // A toolchain that isn't installed yet is downloaded first, which takes minutes.
        var downloadsHint = Ui.Caption("");
        downloadsHint.Visibility = Visibility.Collapsed;

        var defaultFolder = Model.Configuration.Current?.Parked.FirstOrDefault()
            ?? Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
        var folderBox = new TextBox { Text = defaultFolder, Width = 280 };
        var browseButton = new Button { Content = Strings.Sites_NewAppBrowse };
        var folderGroup = Ui.Column(4, Ui.Text(Strings.Sites_NewAppFolder), Ui.Row(8, folderBox, browseButton));

        // Only a template that takes a database asks for its service.
        var dbServiceBox = new ComboBox
        {
            Header = Strings.Sites_NewAppDbService,
            HorizontalAlignment = HorizontalAlignment.Stretch,
            Visibility = Visibility.Collapsed,
            ItemsSource = new[]
            {
                new ComboBoxItem { Content = Strings.Sites_NewAppDbServiceAuto, Tag = "" },
                new ComboBoxItem { Content = "MySQL", Tag = "mysql" },
                new ComboBoxItem { Content = "MariaDB", Tag = "mariadb" }
            },
            SelectedIndex = 0
        };
        var dbHint = Ui.Caption(Strings.Sites_NewAppHintRequiresDb, Ui.Caution);
        dbHint.Visibility = Visibility.Collapsed;

        var securedCheck = new CheckBox { Content = Strings.Sites_NewAppHttps };
        var preview = Ui.Caption("");

        // What the creation does while it runs, and why it failed.
        var progressText = Ui.Text(Strings.Sites_NewAppCreating);
        var progressRow = Ui.Row(8, new ProgressRing { Width = 16, Height = 16, IsActive = true }, progressText);
        progressRow.Visibility = Visibility.Collapsed;
        var errorText = Ui.Text("", foreground: Ui.Caution, selectable: true);
        errorText.Visibility = Visibility.Collapsed;

        var form = Ui.Column(12, nameBox, templateBox, downloadsHint, folderGroup, dbServiceBox, dbHint, securedCheck, preview, progressRow, errorText);
        var scroller = new ScrollViewer
        {
            Content = form,
            VerticalScrollBarVisibility = ScrollBarVisibility.Auto,
            HorizontalScrollBarVisibility = ScrollBarVisibility.Disabled,
        };
        Ui.FitDialog(Window.XamlRoot, scroller);

        var dialog = new ContentDialog
        {
            Title = Strings.Sites_NewAppTitle,
            Content = scroller,
            PrimaryButtonText = Strings.Sites_NewAppCreate,
            CloseButtonText = Strings.Common_Cancel,
            DefaultButton = ContentDialogButton.Primary,
            IsPrimaryButtonEnabled = false,
            XamlRoot = Window.XamlRoot
        };

        var running = false;
        AppJob? created = null;

        AppTemplate SelectedTemplate() =>
            (templateBox.SelectedItem as ComboBoxItem)?.Tag as AppTemplate ?? templates[0];

        void SyncState()
        {
            var tmpl = SelectedTemplate();
            downloadsHint.Text = tmpl.Downloads.Length > 0 ? Localization.Format(Strings.Sites_NewAppDownloads, tmpl.Downloads) : "";
            downloadsHint.Visibility = tmpl.Downloads.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
            dbServiceBox.Visibility = tmpl.RequiresDb ? Visibility.Visible : Visibility.Collapsed;
            dbHint.Visibility = tmpl.RequiresDb && !hasRunningDb ? Visibility.Visible : Visibility.Collapsed;

            var rawName = nameBox.Text.Trim();
            var rawFolder = folderBox.Text.Trim();
            var slug = ValidateAppName(rawName);
            dialog.IsPrimaryButtonEnabled = !running && slug is not null && rawFolder.Length > 0;

            var scheme = securedCheck.IsChecked == true ? "https" : "http";
            preview.Text = slug is not null && rawFolder.Length > 0
                ? $"{Path.Combine(rawFolder, rawName)} → {scheme}://{slug}.{tld}"
                : Localization.Format(Strings.Sites_NewAppPreviewHint, scheme, tld);
        }

        // While the creation runs the form can't be changed, and says what the creation does.
        void SetRunning(bool value)
        {
            running = value;
            foreach (var control in new Control[] { nameBox, templateBox, folderBox, browseButton, dbServiceBox, securedCheck })
            {
                control.IsEnabled = !value;
            }
            progressRow.Visibility = value ? Visibility.Visible : Visibility.Collapsed;
            SyncState();
        }

        nameBox.TextChanged += (_, _) => SyncState();
        folderBox.TextChanged += (_, _) => SyncState();
        templateBox.SelectionChanged += (_, _) => SyncState();
        securedCheck.Checked += (_, _) => SyncState();
        securedCheck.Unchecked += (_, _) => SyncState();
        browseButton.Click += (_, _) => _ = PickFolderIntoAsync(folderBox);
        SyncState();

        using var creation = CancellationTokenSource.CreateLinkedTokenSource(token);
        // Create keeps the dialog open: the daemon creates the app while the dialog says which step it is at. A creation that fails says why
        // and leaves the form as it was, to try again.
        dialog.PrimaryButtonClick += async (_, click) =>
        {
            click.Cancel = true;
            var appName = nameBox.Text.Trim();
            var parentDir = folderBox.Text.Trim();
            if (running || ValidateAppName(appName) is null || parentDir.Length == 0)
            {
                return;
            }
            var selected = SelectedTemplate();
            var dbService = selected.RequiresDb && (dbServiceBox.SelectedItem as ComboBoxItem)?.Tag is string s && s.Length > 0 ? s : null;
            var secured = securedCheck.IsChecked == true;

            errorText.Visibility = Visibility.Collapsed;
            progressText.Text = Strings.Sites_NewAppCreating;
            SetRunning(true);
            // How long the creation has run is shown with its step, so that a long step is seen to go on.
            var began = System.Diagnostics.Stopwatch.StartNew();
            string? failure = null;
            try
            {
                var job = await Model.Sites.CreateAppAsync(appName, parentDir, selected.Key, dbService, secured,
                    progress: step => progressText.Text = AppStepText(step.Step, began.Elapsed), token: creation.Token);
                if (job.IsDone)
                {
                    created = job;
                }
                else
                {
                    failure = job.Error;
                }
            }
            catch (OperationCanceledException) when (creation.IsCancellationRequested)
            {
                // Cancelled with the dialog, which is closed.
                return;
            }
            catch (Exception error)
            {
                App.Log(error);
                failure = error.Message;
            }
            SetRunning(false);
            if (created is not null)
            {
                dialog.Hide();
                return;
            }
            errorText.Text = failure ?? "";
            errorText.Visibility = Visibility.Visible;
        };
        // Cancel, Escape and leaving the pane close the dialog: a creation that runs is cancelled in the daemon, which removes what it made.
        dialog.Closing += (_, _) =>
        {
            if (running)
            {
                creation.Cancel();
            }
        };

        pendingNewApp = null;
        SetNewAppBusy(true);
        try
        {
            await dialog.ShowAsync();
        }
        finally
        {
            SetNewAppBusy(false);
        }

        if (created is { } app)
        {
            if (FindCreatedSite(Model.Status, app.Path, app.Name) is { } site)
            {
                Select(site.Name);
            }
            else
            {
                // The status that has the new site is still on its way.
                pendingNewApp = (app.Path, app.Name);
            }
        }
    }

    /// <summary>A creation's step as the dialog shows it: the daemon's words, as a sentence that goes on, and how long the creation has run.</summary>
    internal static string AppStepText(string step, TimeSpan? elapsed = null)
    {
        var text = step.Length == 0 ? Strings.Sites_NewAppCreating : char.ToUpperInvariant(step[0]) + step[1..] + "…";
        return elapsed is { } time ? $"{text} {(int)time.TotalMinutes}:{time.Seconds:00}" : text;
    }

    private static Status.Site? FindCreatedSite(Status? status, string path, string fallbackName) =>
        status?.Sites.FirstOrDefault(site => string.Equals(site.Path, path, StringComparison.OrdinalIgnoreCase))
        ?? status?.Sites.FirstOrDefault(site => string.Equals(site.Name, fallbackName, StringComparison.OrdinalIgnoreCase));

    /// <summary>Hostname label matching <c>config.SiteName</c> on the daemon.</summary>
    internal static string AppSlug(string name)
    {
        var builder = new System.Text.StringBuilder(name.Length);
        foreach (var rune in name.ToLowerInvariant().EnumerateRunes())
        {
            var c = rune.Value is (>= 'a' and <= 'z') or (>= '0' and <= '9') or '-' ? (char)rune.Value : '-';
            builder.Append(c);
        }
        return builder.ToString().Trim('-');
    }

    /// <summary>Checks a project folder name against <c>apps.ValidateName</c> on the daemon and returns its hostname label.</summary>
    internal static string? ValidateAppName(string folder)
    {
        if (folder.Length == 0
            || folder is "." or ".."
            || HasInvalidAppNameChar(folder)
            || !string.Equals(folder.Trim(), folder, StringComparison.Ordinal)
            || folder.EndsWith('.')
            || IsReservedAppName(folder))
        {
            return null;
        }
        var slug = AppSlug(folder);
        return slug.Length is > 0 and <= 63 ? slug : null;
    }

    private static bool HasInvalidAppNameChar(string name)
    {
        foreach (var c in name)
        {
            if (c is '/' or '\\' or ':' or '*' or '?' or '"' or '<' or '>' or '|')
            {
                return true;
            }
        }
        return false;
    }

    private static bool IsReservedAppName(string name)
    {
        var dot = name.IndexOf('.', StringComparison.Ordinal);
        var stem = dot >= 0 ? name[..dot] : name;
        return stem.ToUpperInvariant() is "CON" or "PRN" or "AUX" or "NUL"
            or "COM1" or "COM2" or "COM3" or "COM4" or "COM5" or "COM6" or "COM7" or "COM8" or "COM9"
            or "LPT1" or "LPT2" or "LPT3" or "LPT4" or "LPT5" or "LPT6" or "LPT7" or "LPT8" or "LPT9";
    }

    private void SetNewAppBusy(bool busy)
    {
        NewAppButton.IsEnabled = !busy;
        EmptyNewAppButton.IsEnabled = !busy;
        NewAppProgress.IsActive = busy;
        NewAppProgress.Visibility = busy ? Visibility.Visible : Visibility.Collapsed;
        EmptyNewAppProgress.IsActive = busy;
        EmptyNewAppProgress.Visibility = busy ? Visibility.Visible : Visibility.Collapsed;
    }

    private async Task PickFolderIntoAsync(TextBox target)
    {
        try
        {
            if (await Window.PickFolder() is { } picked)
            {
                target.Text = picked;
            }
        }
        catch (Exception error)
        {
            App.Log(error);
        }
    }

    private void SiteSelectionChanged(object sender, SelectionChangedEventArgs args)
    {
        if (SiteList.SelectedItem is SiteRowViewModel row)
        {
            if (!ReferenceEquals(viewModel.Selected, row))
            {
                pendingNewApp = null;
            }
            Select(row.Name);
        }
    }

    private void ProxySelectionChanged(object sender, SelectionChangedEventArgs args)
    {
        if (ProxyList.SelectedItem is ProxyRowViewModel row)
        {
            if (!ReferenceEquals(viewModel.SelectedProxy, row))
            {
                pendingNewApp = null;
            }
            Select(row.Name);
        }
    }

    private void AddProxyClicked(object sender, RoutedEventArgs args)
    {
        Start("add-proxy", AddProxyAsync, false);
    }

    /// <summary>Asks for a name and an upstream, and serves &lt;name&gt;.test from it.</summary>
    private async Task AddProxyAsync()
    {
        var tld = Model.Status?.Dns.Tld is { Length: > 0 } t ? t : "test";
        var form = new AddProxyForm(Window.XamlRoot, tld, Window.PickFolder);
        var dialog = new ContentDialog
        {
            Title = Strings.Sites_AddProxyTitle,
            Content = form,
            PrimaryButtonText = Strings.Common_Add,
            CloseButtonText = Strings.Common_Cancel,
            DefaultButton = ContentDialogButton.Primary,
            XamlRoot = Window.XamlRoot
        };
        if (await dialog.ShowAsync() != ContentDialogResult.Primary)
        {
            return;
        }
        var proxyName = form.ProxyName;
        var proxyUpstream = form.Upstream;
        if (proxyName.Length == 0 || proxyUpstream.Length == 0)
        {
            return;
        }
        var change = form.CommandFields.Change;
        if (await Model.Sites.ProxyAsync(proxyName, proxyUpstream, change.Command is { Length: > 0 } ? change : null) == OperationOutcome.Succeeded)
        {
            Select(proxyName);
        }
    }

    private async Task ChangeUpstreamAsync(Status.Proxy proxy)
    {
        if (await Window.Ask(Localization.Format(Strings.Sites_ChangeUpstreamTitle, proxy.Name),
                Strings.Sites_ChangeUpstreamDetails,
                Strings.Sites_UpstreamPlaceholder, Strings.Sites_ChangeAction, proxy.UpstreamLabel) is { } upstream && upstream != proxy.UpstreamLabel)
        {
            await Model.Sites.ProxyAsync(proxy.Name, upstream);
        }
    }

    private async Task RemoveProxyAsync(Status.Proxy proxy)
    {
        if (await Window.Confirm(Localization.Format(Strings.Common_RemoveQuestion, proxy.Name), Localization.Format(Strings.Sites_RemoveProxyDetails, proxy.Domain, proxy.Upstream), Strings.Common_Remove, true))
        {
            await Model.Sites.RemoveProxyAsync(proxy.Name);
        }
    }

    private async Task Restart(string site)
    {
        restarting.Add(site);
        RefreshDetail();
        try
        {
            await Model.Sites.RestartAsync(site);
        }
        finally
        {
            restarting.Remove(site);
            RefreshDetail();
        }
    }

    /// <summary>Asks for a folder in the project and serves the site from it on this machine.</summary>
    private async Task ChooseRoot(Status.Site site)
    {
        if (await Window.PickFolder() is not { } folder)
        {
            return;
        }
        if (site.RootFor(folder) is not { } root)
        {
            await Ui.Inform(Window.XamlRoot, Strings.Sites_ChooseFolderInProject,
                Localization.Format(Strings.Sites_ChooseFolderInProjectDetails, folder, site.Path));
            return;
        }
        await Model.Sites.UpdateAsync(site.Name, new SiteChange(Root: root));
    }

    private async Task AddBoostGuideline(Status.Site site, bool missing)
    {
        var title = Localization.Format(missing ? Strings.Sites_BoostAddQuestion : Strings.Sites_BoostUpdateQuestion, site.Name);
        var details = Localization.Format(Strings.Sites_BoostDetails, site.Path);
        if (await Window.Confirm(title, details, missing ? Strings.Common_Add : Strings.Common_Update))
        {
            await Model.Sites.AddBoostGuidelineAsync(site.Name);
        }
    }

    /// <summary>
    ///     A site's PHP extensions: what composer.json and the locked packages require, what a Laravel
    ///     app's configuration shows it uses without requiring it, and whether Flock's PHP has each.
    ///     Adding one to composer.json is confirmed inline (only one dialog can be open at a time).
    /// </summary>
    private async Task ShowExtensions(Status.Site site)
    {
        var token = activeLifetime?.Token ?? CancellationToken.None;
        // Its own key: the dialog runs under "extensions:<site>" until it's closed.
        var extensions = new SiteExtensionsViewModel(Model.Sites, site, add => Start("extensions-add:" + site.Name, add), token);
        var dialog = new ContentDialog
        {
            Title = Localization.Format(Strings.Sites_ExtensionsTitle, site.Name),
            Content = new SiteExtensionsView(extensions),
            CloseButtonText = Strings.Common_Done,
            DefaultButton = ContentDialogButton.Close,
            XamlRoot = Window.XamlRoot
        };
        dialog.Resources["ContentDialogMaxWidth"] = 640.0;
        var load = extensions.LoadAsync();
        var shown = dialog.ShowAsync().AsTask();
        if (!await load)
        {
            dialog.Hide();
        }
        await shown;
    }

    internal async Task AddDomain(Status.Site site)
    {
        var dns = Model.Status?.Dns;
        var depth = dns?.MaxDepth ?? 4;
        var alias = $"{site.Name}-2.{dns?.Tld ?? "test"}";
        var details = dns is { Wildcard: true }
            ? Localization.Plural(Strings.ResourceManager, "Sites_AddDomainWildcard", depth, site.Domain, alias)
            : dns?.WildcardProblem is { Length: > 0 } p
                ? Localization.Format(Strings.Sites_AddDomainNoWildcardBecause, p, alias)
                : Localization.Format(Strings.Sites_AddDomainNoWildcard, alias);
        if (await Window.Ask(Localization.Format(Strings.Sites_AddDomainTitle, site.Name), details,
                Localization.Format(Strings.Sites_AddDomainPlaceholder, alias), Strings.Common_Add) is { } domain)
        {
            await Model.Sites.AddDomainAsync(site.Name, domain);
        }
    }

    private async Task RemoveDomain(Status.Site site, Status.SiteDomain domain)
    {
        if (await Window.Confirm(Localization.Format(Strings.Common_RemoveQuestion, domain.Host), Localization.Format(Strings.Sites_RemoveDomainDetails, domain.Host, site.Name), Strings.Common_Remove, true))
        {
            await Model.Sites.RemoveDomainAsync(site.Name, domain.Entry);
        }
    }

    private async Task Pin(Status.Site site, string tool, string version, string details)
    {
        var shown = tool == "root" ? SiteDetailViewModel.RootLabel(version) : version;
        var question = tool switch
        {
            "php" => Strings.Sites_PinPhpQuestion,
            "root" => Strings.Sites_PinRootQuestion,
            _ => Strings.Sites_PinNodeQuestion
        };
        if (await Window.Confirm(Localization.Format(question, shown, site.Name), details + " " + Strings.Sites_ChangesAfile, Strings.Sites_Pin))
        {
            await Model.Sites.PinAsync(site.Name, tool, version);
        }
    }

    private async Task Unpin(Status.Site site, string tool, string details)
    {
        var question = tool switch
        {
            "php" => Strings.Sites_UnpinPhpQuestion,
            "root" => Strings.Sites_UnpinRootQuestion,
            _ => Strings.Sites_UnpinNodeQuestion
        };
        if (await Window.Confirm(Localization.Format(question, site.Name), details + " " + Strings.Sites_ChangesFiles, Strings.Sites_Unpin))
        {
            await Model.Sites.UnpinAsync(site.Name, tool);
        }
    }

    // What the details ask of the pane (ISiteDetailHost).
    SitesService ISiteDetailHost.Sites => Model.Sites;
    void ISiteDetailHost.Start(string resource, Func<Task> action, bool refreshAfter) => Start(resource, action, refreshAfter);
    Task ISiteDetailHost.UpdateSiteAsync(string site, SiteChange change, Func<Action?>? draft) => UpdateSiteAsync(site, change, draft);
    void ISiteDetailHost.Post(Action action) => DispatcherQueue.TryEnqueue(() => action());
    void ISiteDetailHost.Open(Status.Site site) => Model.Open(site);
    void ISiteDetailHost.OpenUrl(string url) => Model.Open(url);
    void ISiteDetailHost.Reveal(string path) => Model.Reveal(path);
    void ISiteDetailHost.OpenLog(string log) => App.Current.OpenLog(new LogsViewModel.ServiceSource(log));
    void ISiteDetailHost.Copy(string text) => Ui.Copy(text);
    void ISiteDetailHost.Select(string name) => Select(name);
    Task ISiteDetailHost.RemoveSiteAsync(Status.Site site) => RemoveSiteAsync(site);
    Task ISiteDetailHost.ShowExtensionsAsync(Status.Site site) => ShowExtensions(site);
    Task ISiteDetailHost.PinAsync(Status.Site site, string tool, string version, string details) => Pin(site, tool, version, details);
    Task ISiteDetailHost.UnpinAsync(Status.Site site, string tool, string details) => Unpin(site, tool, details);
    Task ISiteDetailHost.AddDomainAsync(Status.Site site) => AddDomain(site);
    Task ISiteDetailHost.RemoveDomainAsync(Status.Site site, Status.SiteDomain domain) => RemoveDomain(site, domain);
    Task ISiteDetailHost.ChooseRootAsync(Status.Site site) => ChooseRoot(site);
    Task ISiteDetailHost.AddBoostGuidelineAsync(Status.Site site, bool missing) => AddBoostGuideline(site, missing);
    Task ISiteDetailHost.StartShareAsync(Status.Site site) => StartShare(site);
    Task ISiteDetailHost.CopyQrAsync(string data) => CopyQr(data);
    Task ISiteDetailHost.SaveQrAsync(string data, string site) => SaveQr(data, site);
    Task ISiteDetailHost.NewWorktreeAsync(Status.Site site) => NewWorktree(site);
    Task ISiteDetailHost.RestartAsync(string site) => Restart(site);
    Task ISiteDetailHost.RestartReverbAsync(string site) => RestartReverb(site);
    Task ISiteDetailHost.RemoveWorktreeAsync(Status.Site worktree) => RemoveWorktree(worktree);
    Task ISiteDetailHost.SwitchDatabaseAsync(Status.Site worktree, string mode) => SwitchDatabase(worktree, mode);
    Task ISiteDetailHost.SetUpWorktreeAsync(Status.Site worktree, bool again) => SetUpWorktree(worktree, again);
    Task ISiteDetailHost.ShowSetupLogAsync(Status.Site worktree) => ShowSetupLog(worktree);
    Task ISiteDetailHost.RemoveProxyAsync(Status.Proxy proxy) => RemoveProxyAsync(proxy);
    Task ISiteDetailHost.ChangeUpstreamAsync(Status.Proxy proxy) => ChangeUpstreamAsync(proxy);
    Task ISiteDetailHost.ChangeCommandAsync(Status.Proxy proxy) => ChangeCommandAsync(proxy);
}
