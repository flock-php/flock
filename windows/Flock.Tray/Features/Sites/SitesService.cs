using Flock.Kit;
using Flock.Tray.Infrastructure;

namespace Flock.Tray.Features.Sites;

/// <summary>Owns site mutations and extension reads; accepted status GETs remain the site snapshot owner.</summary>
public sealed class SitesService : IAsyncDisposable
{
    private readonly FlockClient client;
    private readonly OperationRunner runner;
    private readonly Dictionary<string, OperationErrors> errors = [];
    private readonly SharedRead<ExtensionReport> extensionRequest;
    private readonly object extensionGate = new();
    private string? extensionSite;
    private ExtensionReport? extensionReport;
    private string? extensionError;

    public SitesService(FlockClient client, OperationRunner runner, IUiDispatcher? dispatcher = null)
    {
        this.client = client;
        this.runner = runner;
        extensionRequest = new SharedRead<ExtensionReport>(dispatcher);
        runner.RunningChanged += RunningChanged;
    }

    /// <summary>Refreshes the shared status snapshot after a site action, including an uncertain failure.</summary>
    public Func<Task>? OnChange { get; set; }

    public bool IsRunning(string site) => runner.IsRunning(Key(site));

    public string? Error => errors.Values.Select(value => value.DisplayedMessage).FirstOrDefault(value => value is not null);
    public string? ActionError => errors.Values.Select(value => value.Action).FirstOrDefault(value => value is not null);

    public string? ErrorFor(string resource) => errors.TryGetValue(resource, out var value) ? value.DisplayedMessage : null;

    public event Action? Changed;

    public Task<OperationOutcome> LinkAsync(string path, string? domain = null, CancellationToken token = default) =>
        MutateAsync("link:" + path, path, (_, cancellationToken) => client.LinkSiteAsync(path, domain: domain, cancellationToken: cancellationToken), token);

    public Task<List<AppTemplate>> AppTemplatesAsync(CancellationToken token = default) => client.AppTemplatesAsync(token);

    /// <summary>How often a running creation is asked how far it is.</summary>
    public static readonly TimeSpan AppJobPoll = TimeSpan.FromMilliseconds(500);

    /// <summary>How many times in a row a running creation may not answer before it is given up on: the daemon runs it, so a request that
    /// fails (the daemon is busy, or restarts) is only tried again.</summary>
    private const int AppJobUnanswered = 60;

    /// <summary>Starts the creation of an app in the daemon and follows it until it ends: progress is told the creation each time it is read,
    /// and the creation as it ended is returned (done or failed). What is wrong with the request is thrown right away. A token that is
    /// cancelled cancels the creation in the daemon, which removes what it made.</summary>
    public async Task<AppJob> CreateAppAsync(string name, string parentDir, string template, string? dbService = null, bool secured = false,
        Action<AppJob>? progress = null, TimeSpan? poll = null, CancellationToken token = default)
    {
        var job = await client.CreateAppAsync(name, parentDir, template, dbService, secured, token);
        var unanswered = 0;
        try
        {
            while (job.IsRunning)
            {
                progress?.Invoke(job);
                await Task.Delay(poll ?? AppJobPoll, token);
                try
                {
                    job = await client.AppJobAsync(job.Name, token);
                    unanswered = 0;
                }
                catch (FlockServerException error) when (error.StatusCode == 404)
                {
                    // The daemon no longer knows the creation: it was restarted.
                    throw;
                }
                catch (Exception) when (!token.IsCancellationRequested && ++unanswered < AppJobUnanswered)
                {
                }
            }
        }
        catch (OperationCanceledException) when (token.IsCancellationRequested)
        {
            try
            {
                await client.CancelAppAsync(job.Name, CancellationToken.None);
            }
            catch (Exception)
            {
                // The creation ended meanwhile, or the daemon is gone.
            }
            throw;
        }
        if (OnChange is not null)
        {
            await OnChange();
        }
        return job;
    }

    public Task<OperationOutcome> UnlinkAsync(string site, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.UnlinkSiteAsync(site, cancellationToken), token);

    public Task<OperationOutcome> UpdateAsync(string site, SiteChange change, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.UpdateSiteAsync(site, change, cancellationToken), token);

    public Task<OperationOutcome> RestartAsync(string site, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.RestartSiteAsync(site, cancellationToken), token);

    public Task<OperationOutcome> RestartReverbAsync(string site, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.RestartReverbAsync(site, cancellationToken), token);

    /// <summary>Adds a proxy, or changes its upstream (a port, host:port or URL). Site and proxy names never clash, so they share the site keys.</summary>
    public Task<OperationOutcome> ProxyAsync(string name, string upstream, CancellationToken token = default) =>
        ProxyAsync(name, upstream, null, token);

    /// <summary>Adds a proxy with the commands that start and stop its server (null: none).</summary>
    public Task<OperationOutcome> ProxyAsync(string name, string upstream, ProxyChange? commands, CancellationToken token = default) =>
        MutateAsync(Key(name), name, (_, cancellationToken) => client.ProxyAsync(name, upstream, null, commands, cancellationToken), token);

    public Task<OperationOutcome> SecureProxyAsync(string name, bool secured, CancellationToken token = default) =>
        MutateAsync(Key(name), name, (_, cancellationToken) => client.SecureProxyAsync(name, secured, cancellationToken), token);

    public Task<OperationOutcome> RemoveProxyAsync(string name, CancellationToken token = default) =>
        MutateAsync(Key(name), name, (_, cancellationToken) => client.RemoveProxyAsync(name, cancellationToken), token);

    /// <summary>Changes a proxy's command, its folder or its stop command (an empty command removes them).</summary>
    public Task<OperationOutcome> UpdateProxyAsync(string name, ProxyChange change, CancellationToken token = default) =>
        MutateAsync(Key(name), name, (_, cancellationToken) => client.UpdateProxyAsync(name, change, cancellationToken), token);

    public Task<OperationOutcome> StartProxyAsync(string name, CancellationToken token = default) =>
        MutateAsync(Key(name), name, (_, cancellationToken) => client.StartProxyAsync(name, cancellationToken), token);

    public Task<OperationOutcome> StopProxyAsync(string name, CancellationToken token = default) =>
        MutateAsync(Key(name), name, (_, cancellationToken) => client.StopProxyAsync(name, cancellationToken), token);

    /// <summary>Puts a Node.js site's dev server to sleep until its next request.</summary>
    public Task<OperationOutcome> StopSiteAsync(string site, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.StopSiteAsync(site, cancellationToken), token);

    /// <summary>The last lines of a service's log (a dev server's or a proxy command's output); null when it can't be read.</summary>
    public async Task<string?> ServiceLogAsync(string name, CancellationToken token = default)
    {
        try
        {
            return await client.ServiceLogAsync(name, 300, token);
        }
        catch (FlockException)
        {
            return null;
        }
    }

    /// <summary>Empties a service's log; false when that failed.</summary>
    public async Task<bool> ClearServiceLogAsync(string name, CancellationToken token = default)
    {
        try
        {
            await client.ClearServiceLogAsync(name, token);
            return true;
        }
        catch (FlockException)
        {
            return false;
        }
    }

    public Task<OperationOutcome> AddDomainAsync(string site, string domain, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.AddDomainAsync(site, domain, cancellationToken), token);

    public Task<OperationOutcome> RemoveDomainAsync(string site, string domain, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.RemoveDomainAsync(site, domain, cancellationToken), token);

    public Task<OperationOutcome> PinAsync(string site, string tool, string version, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.PinAsync(site, tool, version, cancellationToken), token);

    public Task<OperationOutcome> UnpinAsync(string site, string tool, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.UnpinAsync(site, tool, cancellationToken), token);

    public Task<OperationOutcome> AddBoostGuidelineAsync(string site, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.AddBoostGuidelineAsync(site, cancellationToken), token);

    public Task<OperationOutcome> StartShareAsync(string site, IReadOnlyList<string> allow, bool debug, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.StartShareAsync(site, allow, debug, cancellationToken), token);

    public Task<OperationOutcome> RebuildShareAsync(string site, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.RebuildShareAsync(site, cancellationToken), token);

    public Task<OperationOutcome> StopShareAsync(string site, CancellationToken token = default) =>
        MutateAsync(Key(site), site, (_, cancellationToken) => client.StopShareAsync(site, cancellationToken), token);

    /// <summary>A site's git branches for the New Worktree dialog; null when the daemon can't list them (an older one, not a git checkout).</summary>
    public async Task<SiteBranches?> SiteBranchesAsync(string site, CancellationToken token = default)
    {
        try
        {
            return await client.SiteBranchesAsync(site, token);
        }
        catch (FlockException)
        {
            return null;
        }
    }

    /// <summary>
    /// Creates a git worktree of site on branch (empty: Flock makes a name up), from from (null: the current commit), with the
    /// database mode db (null: the project's). The dialog asking for it shows a failure, so it
    /// returns the error instead of putting it into the window's error bar.
    /// </summary>
    public async Task<(string? Path, string? Error)> CreateWorktreeAsync(string site, string branch, string? from, string? db, CancellationToken token = default)
    {
        string? path = null;
        var error = await RunInDialogAsync(Key(site), async cancellationToken =>
            path = (await client.CreateWorktreeAsync(site, branch, from, db: db, cancellationToken: cancellationToken)).Path, token);
        return (path, error);
    }

    /// <summary>Sets the worktree (a site with a parent) up, or once more (again); its progress dialog shows a failure.</summary>
    public Task<string?> SetupWorktreeAsync(string worktree, string path, bool again, CancellationToken token = default) =>
        RunInDialogAsync(Key(worktree), cancellationToken => client.SetupWorktreeAsync(path, again, cancellationToken: cancellationToken), token);

    /// <summary>Gives the worktree a database by mode (the one Flock made for it before is dropped); its progress dialog shows a failure.</summary>
    public Task<string?> SwitchWorktreeDatabaseAsync(string worktree, string path, string db, CancellationToken token = default) =>
        RunInDialogAsync(Key(worktree), cancellationToken => client.SwitchWorktreeDatabaseAsync(path, db, cancellationToken), token);

    /// <summary>
    /// Removes the worktree at path, and the database Flock made for it. Returns the error for the
    /// dialog to offer removing it anyway (force).
    /// </summary>
    public Task<string?> RemoveWorktreeAsync(string worktree, string path, bool force, CancellationToken token = default) =>
        RunInDialogAsync(Key(worktree), cancellationToken => client.RemoveWorktreeAsync(path, force, cancellationToken), token);

    /// <summary>Reads one selected site's extensions. A new site retires the prior read; equivalent reads join.</summary>
    public async Task<(ExtensionReport? Report, string? Error)> SiteExtensionsAsync(string site, CancellationToken token = default)
    {
        Task read;
        lock (extensionGate)
        {
            if (extensionSite == site)
            {
                read = extensionRequest.JoinReadAsync(clientToken => client.SiteExtensionsAsync(site, clientToken),
                    value => PublishExtension(site, value, null), error => PublishExtension(site, null, error.Message), token);
            }
            else
            {
                extensionSite = site;
                extensionReport = null;
                extensionError = null;
                extensionRequest.Invalidate();
                read = extensionRequest.RunReadAsync(clientToken => client.SiteExtensionsAsync(site, clientToken),
                    value => PublishExtension(site, value, null), error => PublishExtension(site, null, error.Message), token);
            }
        }
        await read;
        lock (extensionGate)
        {
            return extensionSite == site ? (extensionReport, extensionError) : (null, null);
        }
    }

    /// <summary>Requires an extension, then reloads its report through the same selected-report owner.</summary>
    public async Task<(ExtensionReport? Report, string? Error)> RequireExtensionAsync(string site, string name, CancellationToken token = default)
    {
        var outcome = await MutateAsync(Key(site), site, async (_, cancellationToken) =>
        {
            extensionRequest.Invalidate();
            await client.RequireExtensionAsync(site, name, cancellationToken);
        }, token);
        if (outcome is OperationOutcome.Rejected or OperationOutcome.Canceled)
        {
            return (null, outcome == OperationOutcome.Canceled ? Strings.Sites_ExtensionCanceled : null);
        }
        return await SiteExtensionsAsync(site, token);
    }

    public void DismissError(string resource)
    {
        if (errors.TryGetValue(resource, out var value))
        {
            value.ClearAction();
            value.ClearRefresh();
        }
    }

    public void DismissError()
    {
        foreach (var value in errors.Values)
        {
            value.ClearAction();
            value.ClearRefresh();
        }
    }

    public async ValueTask DisposeAsync()
    {
        runner.RunningChanged -= RunningChanged;
        await extensionRequest.DisposeAsync();
    }

    private async Task<OperationOutcome> MutateAsync(string key, string resource, Func<FlockClient, CancellationToken, Task> mutation,
        CancellationToken applicationToken)
    {
        var outcome = await runner.RunMutationAsync(key, ErrorsFor(resource), token => mutation(client, token), applicationToken);
        if (outcome is OperationOutcome.Succeeded or OperationOutcome.Failed)
        {
            if (OnChange is not null)
            {
                await OnChange();
            }
        }
        return outcome;
    }

    /// <summary>A mutation whose failure its dialog shows: the error message, or null when it succeeded.</summary>
    private async Task<string?> RunInDialogAsync(string key, Func<CancellationToken, Task> mutation, CancellationToken token)
    {
        var errors = new OperationErrors();
        var outcome = await runner.RunMutationAsync(key, errors, mutation, token);
        if ((outcome is OperationOutcome.Succeeded or OperationOutcome.Failed) && OnChange is not null)
        {
            await OnChange();
        }
        return outcome switch
        {
            OperationOutcome.Rejected => Strings.Sites_ChangeRunning,
            OperationOutcome.Canceled => Strings.Common_Canceled,
            _ => errors.Action,
        };
    }

    private OperationErrors ErrorsFor(string resource)
    {
        if (errors.TryGetValue(resource, out var value))
        {
            return value;
        }
        value = new OperationErrors();
        value.PropertyChanged += (_, args) => { if (OperationErrors.IsDirectPropertyChange(args)) Changed?.Invoke(); };
        errors.Add(resource, value);
        return value;
    }

    private void RunningChanged(string key, bool running)
    {
        if (key.StartsWith("site:", StringComparison.Ordinal) || key.StartsWith("link:", StringComparison.Ordinal))
        {
            Changed?.Invoke();
        }
    }

    private void PublishExtension(string site, ExtensionReport? report, string? error)
    {
        lock (extensionGate)
        {
            if (extensionSite == site)
            {
                extensionReport = report;
                extensionError = error;
            }
        }
    }

    private static string Key(string site) => "site:" + site;
}
