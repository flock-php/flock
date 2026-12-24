using Flock.Kit;
using Flock.Tray.Features.Configuration;
using Flock.Tray.Features.Dumps;
using Flock.Tray.Features.FrankenPhp;
using Flock.Tray.Features.Mcp;
using Flock.Tray.Features.Mail;
using Flock.Tray.Features.Node;
using Flock.Tray.Features.Php;
using Flock.Tray.Features.Preferences;
using Flock.Tray.Features.Services;
using Flock.Tray.Features.Sites;
using Flock.Tray.Features.Update;
using Microsoft.Extensions.Logging.Abstractions;
using CatalogFeatureService = Flock.Tray.Features.Services.CatalogService;

namespace Flock.Tray.Infrastructure;

/// <summary>Owns daemon status, lifecycle actions, shell outcomes, and runtime intent.</summary>
public sealed class RuntimeService
{
    private readonly InstallationService installation;
    private readonly CliProcessRunner processRunner;
    private readonly StatusPollingService statusPolling;
    private readonly OperationRunner operations;
    private readonly IShellLauncher shell;
    private readonly OperationErrors operationErrors = new();
    private SecureLink? pendingSecure;
    private InstallLink? pendingInstall;

    public RuntimeService(FlockClient client, UpdateService updates, InstallationService installation, CliProcessRunner processRunner,
        StatusPollingService statusPolling, OperationRunner operations, MailService mail, PreferencesService preferences,
        ConfigurationService configuration, PhpService php, FrankenPhpService frankenPhp, NodeService node,
        ServicesService services, PostgresService postgres, CatalogFeatureService catalog, ServiceReleaseActions releaseActions, McpService mcp, DumpsService dumps,
        IUiDispatcher? dispatcher = null, SitesService? sites = null, TimeProvider? timeProvider = null, IShellLauncher? shell = null)
    {
        Client = client;
        UpdateService = updates;
        TimeProvider = timeProvider ?? TimeProvider.System;
        this.installation = installation;
        this.processRunner = processRunner;
        this.statusPolling = statusPolling;
        this.operations = operations;
        this.shell = shell ?? new ShellLauncher(NullLogger<ShellLauncher>.Instance);
        Mail = mail;
        Preferences = preferences;
        Configuration = configuration;
        Php = php;
        FrankenPhp = frankenPhp;
        Node = node;
        Services = services;
        Postgres = postgres;
        Catalog = catalog;
        ReleaseActions = releaseActions;
        Mcp = mcp;
        Dumps = dumps;
        Sites = sites ?? new SitesService(client, operations, dispatcher);
        Configuration.OnChange = RefreshAsync;
        Php.OnChange = RefreshSettingsAsync;
        FrankenPhp.OnChange = RefreshSettingsAsync;
        Node.OnChange = RefreshSettingsAsync;
        Sites.OnChange = RefreshSettingsAsync;
        Services.OnChange = RefreshAfterServicesMutationAsync;
        Postgres.OnChange = RefreshAfterServiceVersionMutationAsync;
        Catalog.OnChange = RefreshAfterServiceVersionMutationAsync;
        Sites.Changed += NotifyChanged;
        UpdateService.Changed += NotifyUpdateChanged;
        Dumps.OnCaptureChanged = RefreshAsync;
        statusPolling.StatusPublished = ApplyPublished;
        operations.RunningChanged += OperationRunningChanged;
    }

    public FlockClient Client { get; }
    public InstallationService Installation => installation;
    public IShellLauncher Shell => shell;
    public Status? Status { get; private set; }
    public string? Error { get; private set; }
    public string? ActionError { get; private set; }
    public string? RuntimeError { get; private set; }
    public bool IsRestarting { get; private set; }
    public bool NeedsSetup { get; set; }
    public InstallLink? PendingInstall
    {
        get => pendingInstall;
        set
        {
            if (pendingInstall == value)
            {
                return;
            }
            pendingInstall = value;
            NotifyChanged();
        }
    }
    public SecureLink? PendingSecure
    {
        get => pendingSecure;
        set
        {
            if (pendingSecure == value)
            {
                return;
            }
            pendingSecure = value;
            NotifyChanged();
        }
    }
    public bool IsUpdating { get; private set; }
    public string Headline => IsUpdating ? Strings.Menu_Status_Updating
        : NeedsSetup ? Strings.Menu_Status_NotSetUp
        : Status is { } status ? $"{(status.IsDegraded ? Strings.Menu_Status_NeedsAttention : Strings.Menu_Status_Running)} · v{status.Version}"
        : IsOff ? Strings.Menu_Status_Stopped
        : Strings.Menu_Status_NotRunning;
    public bool IsRunning => Status is not null;
    /// <summary>The daemon doesn't answer because the user stopped Flock, not because something is wrong.</summary>
    public bool IsOff => !IsRunning && File.Exists(FlockPaths.Stopped);

    /// <summary>
    /// Flock should run and doesn't: no answer for a while, though the user didn't stop it. Not at once:
    /// a daemon that starts (at sign-in, beside the app) answers only after its first reload.
    /// </summary>
    public bool IsDown { get; private set; }

    private static readonly TimeSpan DownAfter = TimeSpan.FromSeconds(10);
    private DateTimeOffset? unansweredSince;
    public bool IsDegraded => Status?.IsDegraded ?? false;
    public UpdateService UpdateService { get; }
    public TimeProvider TimeProvider { get; }
    public MailService Mail { get; }
    public DumpsService Dumps { get; }
    public PreferencesService Preferences { get; }
    public ConfigurationService Configuration { get; }
    public PhpService Php { get; }
    public FrankenPhpService FrankenPhp { get; }
    public NodeService Node { get; }
    public ServicesService Services { get; }
    public PostgresService Postgres { get; }
    public CatalogFeatureService Catalog { get; }
    public ServiceReleaseActions ReleaseActions { get; }
    public McpService Mcp { get; }
    public SitesService Sites { get; }
    public event Action? Changed;
    public event Action? UpdateChanged;

    public void NotifyChanged() => Changed?.Invoke();
    private void NotifyUpdateChanged() => UpdateChanged?.Invoke();

    public async Task UpdateInstallationAsync()
    {
        IsUpdating = true;
        NotifyChanged();
        var result = await installation.InstallAsync();
        IsUpdating = false;
        if (!result.Ok)
        {
            App.Log(new InvalidOperationException("flock install (update) failed:\n" + result.Output));
            Native.ShowError(Strings.Updates_CouldNotUpdate, Localization.Format(Strings.Updates_CouldNotUpdateDetails, result.Output));
        }
        NotifyChanged();
        await RefreshAsync();
    }

    public async Task RefreshAsync()
    {
        await statusPolling.RefreshAsync();
    }

    public async Task RefreshSetupAsync()
    {
        if (installation.IsInstalling || IsUpdating || !installation.CanSetUp)
        {
            return;
        }
        var needed = !await installation.IsSetUpAsync();
        if (needed != NeedsSetup && !installation.IsInstalling && !IsUpdating)
        {
            NeedsSetup = needed;
            NotifyChanged();
            // In the background: a start can take a while, and this runs as the panel opens.
            _ = StartAfterSetupAsync();
        }
    }

    public Task SetXdebugAsync(bool enabled) => Configuration.UpdateAsync(new SettingsChange(Xdebug: enabled));
    public Task SetXdebugBreakpointsAsync(bool enabled) => Configuration.UpdateAsync(new SettingsChange(XdebugBreakpoints: enabled));
    public Task<OperationOutcome> SetDumpsAsync(bool enabled) => Dumps.SetCaptureAsync(enabled);

    public void DismissError()
    {
        if (ActionError is null && RuntimeError is null)
        {
            return;
        }
        ActionError = null;
        RuntimeError = null;
        NotifyChanged();
    }

    // Once the user quits, only the stop runs: a start beside it would leave Flock running.
    public Task RestartAsync() => quitting ? Task.CompletedTask : RunLifecycleAsync("restart", Strings.App_CouldNotRestart);

    /// <summary>Starts the daemon after <see cref="StopAsync" />.</summary>
    public Task StartAsync() => quitting ? Task.CompletedTask : RunLifecycleAsync("start", Strings.App_CouldNotStart);

    /// <summary>Stops the daemon and everything it runs until <see cref="StartAsync" /> or until the app is opened again (also at sign-in, when it opens then).</summary>
    public Task StopAsync() => RunLifecycleAsync("stop", Strings.App_CouldNotStop);

    /// <summary>
    /// Opening the app starts Flock, also at sign-in when it opens then ("Open Flock at sign-in"): the
    /// daemon doesn't start by itself. An update's `flock install` leaves a stopped Flock stopped, so
    /// this waits for it.
    /// </summary>
    public async Task StartOnLaunchAsync()
    {
        while (IsUpdating)
        {
            await Task.Delay(TimeSpan.FromMilliseconds(500));
        }
        if (quitting)
        {
            return;
        }
        if (NeedsSetup)
        {
            // A daemon in WSL is installed in its distro: setup here only sets Windows up, so the
            // start waits for it (or for "Not now") instead of being dropped.
            startAfterSetup = installation.Backend.IsWsl;
            return;
        }
        await RefreshAsync();
        // Not once the user quits meanwhile: a start beside the quit's stop would leave Flock running.
        if (!IsRunning && !quitting)
        {
            await StartAsync();
        }
    }

    /// <summary>The user is quitting: nothing starts Flock any more.</summary>
    private bool quitting;

    /// <summary>
    /// The app exits, whichever way: closing its windows must not start Flock (closing a WSL
    /// daemon's setup does the start that waited for it).
    /// </summary>
    public void BeginExit() => quitting = true;

    /// <summary>The start at launch waits for a WSL daemon's setup.</summary>
    private bool startAfterSetup;

    /// <summary>
    /// Does the start at launch that waited for setup, once it is done or skipped; nothing when the
    /// launch didn't start Flock (an app-only relaunch keeps a stopped Flock stopped).
    /// </summary>
    public Task StartAfterSetupAsync()
    {
        if (!startAfterSetup || NeedsSetup)
        {
            return Task.CompletedTask;
        }
        startAfterSetup = false;
        return StartOnLaunchAsync();
    }

    /// <summary>
    /// Stops Flock for the user's Quit; the answer is why it could not be stopped, null when it was.
    /// A start or restart that runs finishes first: stopping beside it would be ignored.
    /// </summary>
    public async Task<string?> StopForQuitAsync()
    {
        quitting = true;
        // Also an update's `flock install`, which could start the daemon after the stop.
        while (operations.IsRunning("lifecycle") || IsUpdating)
        {
            await Task.Delay(TimeSpan.FromMilliseconds(100));
        }
        if (await RunLifecycleAsync("stop", Strings.App_CouldNotStop))
        {
            return null;
        }
        // The quit may be cancelled: Flock is used on.
        quitting = false;
        return ActionError ?? Localization.Format(Strings.App_CouldNotStop, CommandLine("stop"));
    }

    /// <summary>How a lifecycle command runs, for messages: flock.exe here, or `flk` through wsl.exe.</summary>
    private string CommandLine(string command)
    {
        var (fileName, arguments) = installation.Backend.Cli(command);
        return string.Join(' ', arguments.Prepend(fileName));
    }

    /// <summary>Whether the command ran and succeeded; one that comes while another runs is ignored.</summary>
    private async Task<bool> RunLifecycleAsync(string command, string error)
    {
        if (operations.IsRunning("lifecycle"))
        {
            return false;
        }
        IsRestarting = true;
        NotifyChanged();
        var outcome = await operations.RunMutationAsync("lifecycle", operationErrors, async token =>
        {
            var (fileName, arguments) = installation.Backend.Cli(command);
            var result = await processRunner.RunAsync(fileName, arguments, TimeSpan.FromMinutes(2), token);
            if (!result.Succeeded)
            {
                throw new FlockException(result.Output.Length == 0 ? Localization.Format(error, CommandLine(command)) : result.Output);
            }
        }, CancellationToken.None);
        ActionError = outcome switch
        {
            OperationOutcome.Failed => operationErrors.Action,
            OperationOutcome.Succeeded => null,
            _ => ActionError,
        };
        IsRestarting = false;
        NotifyChanged();
        if (outcome is OperationOutcome.Succeeded or OperationOutcome.Failed)
        {
            await RefreshAsync();
        }
        return outcome is OperationOutcome.Succeeded;
    }

    // Paths come from the daemon: Linux paths when it runs in WSL, opened through the distro's share.
    public ShellLaunchResult Open(string target) => ReportShellResult(shell.Open(installation.Backend.ToWindowsPath(target)));
    public ShellLaunchResult Reveal(string path) => ReportShellResult(shell.Reveal(installation.Backend.ToWindowsPath(path)));
    public ShellLaunchResult OpenConnection(string executable, string connection) => ReportShellResult(shell.OpenConnection(executable, connection));

    public void Open(Status.Site site)
    {
        if (site.Url is { Length: > 0 } url)
        {
            Open(url);
        }
    }

    public void ShowRuntimeError(string message)
    {
        if (RuntimeError != message)
        {
            RuntimeError = message;
            NotifyChanged();
        }
    }

    private ShellLaunchResult ReportShellResult(ShellLaunchResult result)
    {
        var changed = result.Succeeded ? RuntimeError is not null : RuntimeError != result.Message;
        RuntimeError = result.Succeeded ? null : result.Message;
        if (changed)
        {
            NotifyChanged();
        }
        return result;
    }

    private void ApplyPublished(Status? status)
    {
        if (status is null)
        {
            var now = TimeProvider.GetUtcNow();
            if (NeedsSetup || IsRestarting || IsUpdating || File.Exists(FlockPaths.Stopped))
            {
                // Nothing is expected to answer; the wait starts when one is.
                unansweredSince = null;
            }
            else
            {
                unansweredSince ??= now;
            }
            var down = unansweredSince is { } since && now - since >= DownAfter;
            var changed = Error != statusPolling.LastError || down != IsDown;
            IsDown = down;
            Error = statusPolling.LastError;
            Status = null;
            if (changed)
            {
                NotifyChanged();
            }
        }
        else
        {
            Apply(status);
        }
    }

    private void OperationRunningChanged(string key, bool running)
    {
        if (running)
        {
            statusPolling.BeginMutation();
        }
        else
        {
            statusPolling.EndMutation();
        }
    }

    private void Apply(Status fresh)
    {
        var changed = !string.Equals(FlockJson.Encode(Status), FlockJson.Encode(fresh), StringComparison.Ordinal) || Error is not null;
        var previous = Status;
        Status = fresh;
        Error = null;
        unansweredSince = null;
        IsDown = false;
        if (fresh.Channel != Preferences.Snapshot.Channel)
        {
            _ = Preferences.UpdateAsync(value => value with { Channel = fresh.Channel });
        }
        if (previous?.MailCount != fresh.MailCount)
        {
            _ = Mail.RefreshIfVisibleAsync();
        }
        if (previous?.DumpCount != fresh.DumpCount || previous?.EventCount != fresh.EventCount)
        {
            _ = Dumps.RefreshIfVisibleAsync();
        }
        if (changed)
        {
            NotifyChanged();
        }
    }

    private async Task RefreshSettingsAsync() => await Task.WhenAll(Configuration.RefreshAsync(), Services.RefreshAsync(), RefreshAsync());
    private Task RefreshAfterServicesMutationAsync() => Task.WhenAll(Configuration.RefreshAsync(), RefreshAsync());
    private Task RefreshAfterServiceVersionMutationAsync() => Task.WhenAll(Configuration.RefreshAsync(), Services.RefreshAsync(), RefreshAsync());
}
