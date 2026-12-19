package cli

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"flock/internal/api"
	"flock/internal/certs"
	"flock/internal/dns"
	"flock/internal/hosts"
	"flock/internal/node"
	"flock/internal/paths"
)

// On Windows, `flock install` sets up:
//
//   - <root>\bin\php.exe, composer.exe, ... — hard links to flock.exe, which acts as
//     `flock exec <tool>` when started under a tool's name (see ShimTool)
//   - <root>\bin on the user's PATH (HKCU\Environment)
//   - flockd.exe, which runs flock.exe without a console window (see cmd/flockd), started by
//     `flock start` through the "Flock Daemon" scheduled task as `flockd daemon --watchdog`. The
//     task has no trigger: Flock starts at sign-in only when the Flock app opens then (its "Open
//     Flock at sign-in"), which runs `flock start`.
//   - with administrator rights, once: the hosts helper service (flock-helper.exe, shipped next
//     to flock.exe; see package hosts), an NRPT rule sending .<tld> to Flock's DNS server on
//     127.0.0.1:53 (see package dns) and the Flock CA in the machine's trusted root store
const (
	taskName   = "Flock Daemon"
	runKeyName = "Flock Daemon"
	runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
)

func exeName(name string) string { return name + ".exe" }

// writeShims links every tool name, and the command's aliases, to the flock binary.
func writeShims(root, bin string) error {
	dir := filepath.Join(root, "bin")
	data, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	for _, tool := range append(slices.Clone(tools), cliAliases...) {
		dst := filepath.Join(dir, exeName(tool))
		if err := placeLink(bin, dst, data); err != nil {
			return fmt.Errorf("%s: %w", dst, err)
		}
	}
	return nil
}

// placeLink makes dst a hard link to src (a copy where links are not possible), moving a running
// dst aside first: Windows cannot delete a running executable but can rename it.
func placeLink(src, dst string, data []byte) error {
	if old, _ := filepath.Glob(dst + ".old*"); len(old) > 0 {
		for _, o := range old {
			_ = os.Remove(o)
		}
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(dst, fmt.Sprintf("%s.old%d", dst, time.Now().UnixNano())); err != nil {
			return err
		}
	}
	if os.Link(src, dst) == nil {
		return nil
	}
	return os.WriteFile(dst, data, 0o755)
}

// addToShellPath prepends dir to the user's PATH and tells running programs about it.
// addToShellPath puts dirs, in this order, at the front of the user's PATH (moving them there if
// they are elsewhere in it): Flock's shims must come before the global npm packages' commands.
func addToShellPath(dirs ...string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	current, kind, err := k.GetStringValue("Path")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	if kind == 0 {
		kind = registry.EXPAND_SZ
	}
	entries := filepath.SplitList(current)
	if len(entries) >= len(dirs) && slices.EqualFunc(entries[:len(dirs)], dirs, func(a, b string) bool {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}) {
		warnSystemPHP(dirs[0])
		return nil
	}

	var rest []string
	for _, entry := range entries {
		if entry != "" && !slices.ContainsFunc(dirs, func(d string) bool { return strings.EqualFold(filepath.Clean(entry), filepath.Clean(d)) }) {
			rest = append(rest, entry)
		}
	}
	value := strings.Join(append(slices.Clone(dirs), rest...), ";")
	if kind == registry.SZ {
		err = k.SetStringValue("Path", value)
	} else {
		err = k.SetExpandStringValue("Path", value)
	}
	if err != nil {
		return err
	}
	broadcastEnvironmentChange()
	fmt.Printf("✓ %s added to your PATH (open a new terminal to use it)\n", strings.Join(dirs, " and "))
	warnSystemPHP(dirs[0])
	return nil
}

// warnSystemPHP points out PHP installations on the system PATH, which Windows puts before the
// user's PATH and therefore before Flock's shims.
func warnSystemPHP(dir string) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, registry.QUERY_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	systemPath, _, _ := k.GetStringValue("Path")
	for _, entry := range filepath.SplitList(systemPath) {
		entry, _ = registry.ExpandString(entry)
		for _, tool := range []string{"php.exe", "composer.bat", "node.exe"} {
			if _, err := os.Stat(filepath.Join(entry, tool)); err == nil {
				fmt.Printf("! %s is on the system PATH, which Windows searches before %s — remove it there so `%s` runs Flock's version\n",
					filepath.Join(entry, tool), dir, strings.TrimSuffix(strings.TrimSuffix(tool, ".exe"), ".bat"))
			}
		}
	}
}

func removeFromShellPath(dir string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	current, kind, err := k.GetStringValue("Path")
	if err != nil {
		return
	}
	var kept []string
	for _, entry := range filepath.SplitList(current) {
		if entry != "" && !strings.EqualFold(filepath.Clean(entry), filepath.Clean(dir)) {
			kept = append(kept, entry)
		}
	}
	value := strings.Join(kept, ";")
	if kind == registry.SZ {
		_ = k.SetStringValue("Path", value)
	} else {
		_ = k.SetExpandStringValue("Path", value)
	}
	broadcastEnvironmentChange()
}

// broadcastEnvironmentChange makes Explorer (and so new terminals) pick up the new PATH.
func broadcastEnvironmentChange() {
	env, _ := windows.UTF16PtrFromString("Environment")
	const hwndBroadcast, wmSettingChange, smtoAbortIfHung = 0xffff, 0x001A, 0x0002
	var result uintptr
	_, _, _ = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW").Call(
		hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(env)), smtoAbortIfHung, 5000, uintptr(unsafe.Pointer(&result)))
}

// daemonCommand is what the scheduled task (or the Run key) starts.
func daemonCommand(root string) (exe string, args []string) {
	return filepath.Join(root, "bin", "flockd.exe"),
		[]string{"daemon", "--watchdog", "--log-file", filepath.Join(root, "log", "daemon.log")}
}

// installService writes flockd.exe and registers a scheduled task that starts it at logon.
func installService(root, bin string) error {
	if err := os.MkdirAll(filepath.Join(root, "log"), 0o700); err != nil {
		return err
	}
	launcher, err := daemonLauncher(bin)
	if err != nil {
		return fmt.Errorf("flockd.exe: %w", err)
	}

	// Stop the running daemon first: it holds flockd.exe and the ports.
	shutDownDaemon(root)
	_ = exec.Command("schtasks", "/End", "/TN", taskName).Run()
	waitDaemonGone(root)
	exe, args := daemonCommand(root)
	if err := replaceExecutable(exe, launcher); err != nil {
		return err
	}

	// Flock 1.3 and earlier started the daemon at logon through the Run key where a policy forbids
	// scheduled tasks.
	removeRunKey()
	taskErr := registerTask(exe, args)
	if taskErr != nil {
		// Some policies forbid scheduled tasks for standard users: `flock start` then starts
		// flockd.exe itself, which only restarts the daemon through the watchdog.
		fmt.Printf("! could not register a scheduled task (%v); starting the daemon directly instead\n", taskErr)
	}
	// An update of a stopped Flock leaves it stopped: `flock start` starts it.
	if isStopped(root) {
		return nil
	}
	if taskErr != nil {
		return startDetached(exe, args)
	}
	return runTask(root)
}

// daemonLauncher returns flockd.exe: the launcher shipped (and signed) next to the running flock.exe,
// or, for builds without one (`make windows`), a copy of flock.exe marked as a GUI program. That
// copy's signature no longer matches, which only matters for signed builds, and those ship flockd.exe.
func daemonLauncher(bin string) ([]byte, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return nil, err
	}
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(self), "flockd.exe")); err == nil {
		return data, nil
	}
	data, err := os.ReadFile(bin)
	if err != nil {
		return nil, err
	}
	return guiSubsystem(data)
}

// runTask starts the scheduled task and waits until the daemon answers. `schtasks /Run` returns
// before the task's program has started, so without waiting, a flockd.exe that Windows refuses to
// run (Smart App Control, an App Control policy) would look like a running daemon.
func runTask(root string) error {
	before, _ := taskLastRun()
	if out, err := exec.Command("schtasks", "/Run", "/TN", taskName).CombinedOutput(); err != nil {
		return fmt.Errorf("start the daemon: %v: %s", err, bytes.TrimSpace(out))
	}
	socket := paths.Socket(root)
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if conn, err := net.DialTimeout("unix", socket, 500*time.Millisecond); err == nil {
			_ = conn.Close()
			return nil
		}
		// Until the task's last run time changes, its last result is the previous run's.
		if last, result := taskLastRun(); last != before && result>>16 == 0x8007 {
			exe, _ := daemonCommand(root)
			return fmt.Errorf("Windows refused to start %s: %v", exe, windows.Errno(result&0xFFFF))
		}
	}
	fmt.Printf("! the daemon hasn't answered yet — `flock status` shows when it does, %s what went wrong if it doesn't\n",
		filepath.Join(root, "log", "daemon.log"))
	return nil
}

// taskLastRun returns the scheduled task's last run time, as schtasks prints it, and that run's result
// (an HRESULT; 0x8007xxxx wraps the Windows error that kept the program from starting).
func taskLastRun() (string, uint32) {
	out, err := exec.Command("schtasks", "/Query", "/TN", taskName, "/V", "/FO", "CSV", "/NH").Output()
	if err != nil {
		return "", 0
	}
	// HostName, TaskName, Next Run Time, Status, Logon Mode, Last Run Time, Last Result, ...
	// (the column titles are translated; their order isn't).
	record, err := csv.NewReader(bytes.NewReader(out)).Read()
	if err != nil || len(record) < 7 {
		return "", 0
	}
	result, err := strconv.ParseInt(strings.TrimSpace(record[6]), 10, 64)
	if err != nil {
		return record[5], 0
	}
	return record[5], uint32(result)
}

func registerTask(exe string, args []string) error {
	u, err := user.Current()
	if err != nil {
		return err
	}

	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = syscall.EscapeArg(a)
	}

	// Priority 4 is "normal": the default (7) runs the daemon, and so PHP, below normal priority.
	task := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Runs Flock (sites, PHP, mail, databases) in the background from when you start it until you quit it.</Description>
  </RegistrationInfo>
  <Principals>
    <Principal id="Author"><UserId>%[1]s</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>4</Priority>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec><Command>%[2]s</Command><Arguments>%[3]s</Arguments></Exec>
  </Actions>
</Task>
`, xmlEscape(u.Uid), xmlEscape(exe), xmlEscape(strings.Join(quoted, " ")))

	// schtasks reads task XML as UTF-16 (with a byte order mark).
	encoded := utf16.Encode([]rune(task))
	buf := make([]byte, 2, 2+2*len(encoded))
	buf[0], buf[1] = 0xFF, 0xFE
	for _, r := range encoded {
		buf = append(buf, byte(r), byte(r>>8))
	}
	file, err := os.CreateTemp("", "flock-task-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(buf); err != nil {
		file.Close()
		return err
	}
	file.Close()

	out, err := exec.Command("schtasks", "/Create", "/TN", taskName, "/XML", file.Name(), "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func taskInstalled() bool {
	return exec.Command("schtasks", "/Query", "/TN", taskName).Run() == nil
}

// removeRunKey takes out the Run key value with which Flock 1.3 and earlier started the daemon at
// logon where a policy forbids scheduled tasks.
func removeRunKey() {
	if k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE); err == nil {
		_ = k.DeleteValue(runKeyName)
		k.Close()
	}
}

// startDetached starts the daemon outside this process' job and console, so it survives the
// terminal (or app) that ran flock.
func startDetached(exe string, args []string) error {
	const flags = windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags | windows.CREATE_BREAKAWAY_FROM_JOB}
	if err := cmd.Start(); err != nil {
		// The job we run in may not allow breaking away.
		cmd = exec.Command(exe, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		if err := cmd.Start(); err != nil {
			return err
		}
	}
	return cmd.Process.Release()
}

// serviceInstalled reports whether `flock install` set up the daemon: its scheduled task, or where
// a policy forbids that, flockd.exe alone.
func serviceInstalled() bool {
	return taskInstalled() || launcherInstalled()
}

// launcherInstalled reports whether flockd.exe is installed.
func launcherInstalled() bool {
	root, err := paths.Root()
	if err != nil {
		return false
	}
	exe, _ := daemonCommand(root)
	return fileExists(exe)
}

func uninstallService() error {
	// The databases stay unless the uninstall purges them: let them stop cleanly.
	if root, err := paths.Root(); err == nil {
		shutDownDaemon(root)
	}
	if taskInstalled() {
		_ = exec.Command("schtasks", "/End", "/TN", taskName).Run()
		if out, err := exec.Command("schtasks", "/Delete", "/TN", taskName, "/F").CombinedOutput(); err != nil {
			return fmt.Errorf("remove the scheduled task: %v: %s", err, bytes.TrimSpace(out))
		}
	}
	removeRunKey()
	// A daemon flockd.exe was started without the task for.
	stopDaemonProcess()
	return nil
}

// appUninstallKey is Flock-Setup.exe's entry in Apps & Features (AppId in windows/installer/Flock.iss).
const appUninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\{BD44E167-D13B-4AD9-8DA7-E976DEFCFB50}_is1`

// stopApp ends the tray app, so its files can be removed (it can't work without Flock anyway).
func stopApp() {
	_ = exec.Command("taskkill", "/F", "/IM", "FlockTray.exe").Run()
}

// removeApp starts the installed app's uninstaller, which removes FlockTray and its files.
// /SKIPFLOCK: Flock itself is uninstalled already, so it must not run `flock uninstall` again.
// It reports false when the app isn't installed.
func removeApp() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, appUninstallKey, registry.QUERY_VALUE)
	if err != nil {
		return false, nil
	}
	defer k.Close()
	uninstaller, _, err := k.GetStringValue("UninstallString")
	if err != nil {
		return false, nil
	}
	cmd := exec.Command(strings.Trim(uninstaller, `"`), "/VERYSILENT", "/SUPPRESSMSGBOXES", "/SKIPFLOCK")
	if err := cmd.Start(); err != nil {
		return true, err
	}
	return true, cmd.Process.Release()
}

// appDirs are the tray app's files (settings, log, WebView2 profile), removed on uninstall.
func appDirs() []string {
	if dir, err := os.UserCacheDir(); err == nil { // %LocalAppData%
		return []string{filepath.Join(dir, "Flock")}
	}
	return nil
}

// removeAfterExit deletes path a few seconds from now, from a hidden cmd.exe: Windows won't delete
// a running program, and `flock uninstall` usually runs as %AppData%\Flock\bin\flock.exe.
func removeAfterExit(path string) bool {
	del := fmt.Sprintf(`del /f /q "%s"`, path)
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		del = fmt.Sprintf(`rd /s /q "%s"`, path)
	}
	cmd := exec.Command(os.Getenv("ComSpec"))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       fmt.Sprintf(`/d /c "ping -n 4 127.0.0.1 >nul & %s"`, del),
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
	if err := cmd.Start(); err != nil {
		// The job we run in (an uninstaller's) may not allow breaking away.
		cmd.SysProcAttr.CreationFlags &^= windows.CREATE_BREAKAWAY_FROM_JOB
		if err := cmd.Start(); err != nil {
			return false
		}
	}
	_ = cmd.Process.Release()
	return true
}

// stopDaemonProcess ends a daemon that was not started by the scheduled task (Run key fallback)
// by ending its watchdog, whose job object takes the daemon and its services down.
func stopDaemonProcess() {
	_ = exec.Command("taskkill", "/F", "/IM", "flockd.exe").Run()
}

// shutdownWait is how long the daemon gets to stop its services (PostgreSQL finishes its
// transactions, Valkey saves) before it is ended the hard way.
const shutdownWait = 30 * time.Second

// shutDownDaemon asks the running daemon to stop its services and exit, and waits until it has.
// Ending the task or the process instead kills the daemon and everything it runs at once: Valkey
// loses what it hadn't saved, and PostgreSQL and MySQL recover as after a crash. The daemon's clean
// exit also ends its watchdog, and with it the task. It reports whether the daemon exited; the
// callers end the task and the process afterwards either way, for a daemon that didn't.
func shutDownDaemon(root string) bool {
	client := api.NewClient(paths.Socket(root), root)
	ctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
	defer cancel()
	status, err := client.Status(ctx)
	if err != nil || status.PID <= 0 {
		return false
	}
	// Opened before asking: afterwards the process may be gone, and its ID another program's.
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(status.PID))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(process)
	if err := client.Shutdown(ctx); err != nil {
		return false
	}
	event, err := windows.WaitForSingleObject(process, uint32(shutdownWait.Milliseconds()))
	return err == nil && event == windows.WAIT_OBJECT_0
}

// serviceUnloaded: a stopped Flock's watchdog just ends, and restartService waits for a daemon of
// before to be gone, so there is nothing to start a second time.
func serviceUnloaded() bool { return false }

// stayStopped: the watchdog ends when the daemon exits cleanly, and the task with it.
func stayStopped(string) {}

// stopDaemon stops the daemon and everything it runs, until restartService starts it: it asks the
// daemon to stop, then ends the scheduled task and whatever is left.
func stopDaemon() error {
	root, err := paths.Root()
	if err != nil {
		return err
	}
	shutDownDaemon(root)
	_ = exec.Command("schtasks", "/End", "/TN", taskName).Run()
	stopDaemonProcess()
	if !waitDaemonGone(root) {
		return fmt.Errorf("the daemon still answers after 10s — see `flock logs daemon`")
	}
	// Nothing of a stopped Flock runs, the hosts helper neither. One set up before the user could
	// stop it (HelperRevision 1) keeps running until `flock install` replaces it (see hosts.StopHelper).
	if err := hosts.StopHelper(); err != nil {
		fmt.Println("! " + err.Error())
	}
	return nil
}

// restartService stops the daemon and everything it runs (see shutDownDaemon) and starts it again.
func restartService() error {
	root, err := paths.Root()
	if err != nil {
		return err
	}
	shutDownDaemon(root)
	if taskInstalled() {
		_ = exec.Command("schtasks", "/End", "/TN", taskName).Run()
		// Also a daemon the task didn't start (`flock install` starts one directly).
		stopDaemonProcess()
		waitDaemonGone(root)
		return runTask(root)
	}
	if launcherInstalled() {
		stopDaemonProcess()
		waitDaemonGone(root)
		exe, args := daemonCommand(root)
		return startDetached(exe, args)
	}
	return fmt.Errorf("the background daemon is not installed — run `flock install`")
}

// waitDaemonGone waits (up to 10 s) until no daemon answers on the socket any more. Ending the task
// or the process returns before Windows has ended it, and a daemon started meanwhile finds the old
// one still answering, exits as "already running", and its watchdog doesn't retry: nothing runs.
// It reports whether the daemon is gone.
func waitDaemonGone(root string) bool {
	socket := paths.Socket(root)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		conn, err := net.DialTimeout("unix", socket, 500*time.Millisecond)
		if err != nil {
			return true
		}
		_ = conn.Close()
	}
	return false
}

// privilegedFirst: `flock install` runs ensurePrivileged before it replaces anything, so declining
// the UAC prompt leaves the installed version as it was. The installer runs it on its own
// (--privileged-only) before it replaces the app, so an update that isn't allowed doesn't happen.
const privilegedFirst = true

// ensurePrivileged checks the administrator-owned parts and, if anything is missing or outdated,
// re-runs this flock.exe elevated (Windows shows a UAC prompt) to fix them. It runs before bin is
// installed (privilegedFirst), so it doesn't use it.
func ensurePrivileged(cmd *cobra.Command, s *state, _ string, ca *certs.CA) error {
	self, helperBin, err := bundledHelper()
	if err != nil {
		return err
	}

	source := hosts.SourceFile(s.root)
	helper := hosts.HelperStatus()
	// A helper Windows refused before isn't tried again; a different build is.
	blocked := hosts.BlockedExe(s.root, helperBin)
	// The installed helper is replaced only when it does something else (HelperRevision): every
	// release's build differs, and replacing it needs administrator permission.
	// It runs while Flock does (the daemon starts it): a stopped Flock's isn't running.
	stopped := isStopped(s.root)
	helperOK := blocked || helper.Configured(source, s.cfg.TLD) && helper.Revision == hosts.HelperRevision &&
		(helper.Running || stopped || hosts.StartHelper() == nil)
	trusted := exec.Command("certutil", "-store", "Root", ca.Fingerprint()).Run() == nil
	ruleOK := dns.NRPTInstalled(s.cfg.TLD)

	done := func() {
		cmd.Printf("✓ every *.%s name (any subdomain) is sent to Flock's DNS server\n", s.cfg.TLD)
		if blocked {
			cmd.Printf("! Windows blocked the hosts helper (Smart App Control or an App Control policy only runs signed programs as services).\n" +
				"  Sites work through the DNS rule; without the helper there's no hosts file fallback where it's overridden (VPNs, company DNS policies, browsers with their own secure DNS).\n")
		} else {
			cmd.Printf("✓ site domains are added to the hosts file (they resolve even where the DNS rule is overridden)\n")
		}
		cmd.Printf("✓ Flock CA is trusted\n")
	}
	if !blocked && helper.Running {
		hosts.ClearBlocked(s.root)
	}
	if helperOK && trusted && ruleOK {
		done()
		return nil
	}

	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	// The SID: the elevated process may run as another user (an administrator's credentials).
	args := []string{"privileged-setup", "--tld", s.cfg.TLD, "--ca", ca.CertPath(), "--source", source, "--user-sid", sid}
	if blocked {
		cmd.Println("→ setting up DNS for *." + s.cfg.TLD + " and the local CA (Windows asks for permission)…")
		args = append(args, "--no-helper")
	} else {
		cmd.Println("→ setting up DNS for *." + s.cfg.TLD + ", the hosts helper and the local CA (Windows asks for permission)…")
	}
	err = runElevated(self, args...)
	switch {
	case errors.Is(err, errHelperBlocked):
		if err := hosts.MarkBlocked(s.root, helperBin); err != nil {
			return err
		}
		blocked = true
	case err != nil:
		return fmt.Errorf("privileged setup: %w", err)
	case !blocked:
		hosts.ClearBlocked(s.root)
		// The setup starts the helper once, to see that Windows runs it; a stopped Flock's doesn't run.
		if stopped {
			_ = hosts.StopHelper()
		}
	}
	done()
	return nil
}

// currentUserSID is the SID of the user flock runs as, as a string.
func currentUserSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("current user: %w", err)
	}
	return u.User.Sid.String(), nil
}

// bundledHelper returns the running flock.exe and the flock-helper.exe next to it, which the
// elevated setup (privilegedSetup) installs.
func bundledHelper() (self, helper string, err error) {
	if self, err = os.Executable(); err != nil {
		return "", "", err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return "", "", err
	}
	helper = filepath.Join(filepath.Dir(self), hosts.HelperName)
	if _, err := os.Stat(helper); err != nil {
		return "", "", fmt.Errorf("%s must be next to flock.exe: %w", hosts.HelperName, err)
	}
	return self, helper, nil
}

// installHelperBinary copies flock-helper.exe from next to the running flock.exe to next to bin,
// so that `flock install` run from there later finds it.
func installHelperBinary(bin string) error {
	_, src, err := bundledHelper()
	if err != nil {
		return err
	}
	dst := filepath.Join(filepath.Dir(bin), hosts.HelperName)
	if src == dst {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return replaceExecutable(dst, data)
}

type shellExecuteInfo struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIcon        uintptr
	hProcess     windows.Handle
}

// runElevated runs exe with administrator rights (UAC prompt), waits for it and returns its error.
// The elevated process has no access to our console, so it reports errors through a file.
func runElevated(exe string, args ...string) error {
	result, err := os.CreateTemp("", "flock-elevated-*.txt")
	if err != nil {
		return err
	}
	result.Close()
	defer os.Remove(result.Name())

	args = append(args, "--result-file", result.Name())
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = syscall.EscapeArg(a)
	}

	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	params, _ := windows.UTF16PtrFromString(strings.Join(quoted, " "))
	const seeMaskNoCloseProcess, seeMaskNoAsync, swHide = 0x40, 0x100, 0
	info := shellExecuteInfo{fMask: seeMaskNoCloseProcess | seeMaskNoAsync, lpVerb: verb, lpFile: file, lpParameters: params, nShow: swHide}
	info.cbSize = uint32(unsafe.Sizeof(info))

	ok, _, callErr := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) {
			return errDeclined
		}
		return callErr
	}
	defer windows.CloseHandle(info.hProcess)

	if _, err := windows.WaitForSingleObject(info.hProcess, windows.INFINITE); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.hProcess, &code); err != nil {
		return err
	}
	if code != 0 {
		if msg, _ := os.ReadFile(result.Name()); len(bytes.TrimSpace(msg)) > 0 {
			if string(bytes.TrimSpace(msg)) == errHelperBlocked.Error() {
				return errHelperBlocked
			}
			return errors.New(string(bytes.TrimSpace(msg)))
		}
		return fmt.Errorf("the elevated setup failed with exit code %d", code)
	}
	return nil
}

func newPrivilegedSetupCommand() *cobra.Command {
	var tld, caPath, source, userSID, resultFile string
	var remove, noHelper bool

	cmd := &cobra.Command{
		Use:    "privileged-setup",
		Short:  "Administrator-only steps of install/uninstall (run elevated by flock itself)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			err := privilegedSetup(tld, caPath, source, userSID, remove, noHelper)
			if resultFile != "" && err != nil {
				_ = os.WriteFile(resultFile, []byte(err.Error()), 0o644)
			}
			return err
		},
	}

	cmd.Flags().StringVar(&tld, "tld", "", "")
	cmd.Flags().StringVar(&caPath, "ca", "", "")
	cmd.Flags().StringVar(&source, "source", "", "")
	cmd.Flags().StringVar(&userSID, "user-sid", "", "")
	cmd.Flags().StringVar(&resultFile, "result-file", "", "")
	cmd.Flags().BoolVar(&remove, "remove", false, "")
	cmd.Flags().BoolVar(&noHelper, "no-helper", false, "")
	return cmd
}

// errHelperBlocked is the elevated setup's answer when Windows refused to run the hosts helper:
// everything else is set up. It crosses the process boundary as its message (see runElevated).
var errHelperBlocked = errors.New("hosts helper blocked by Windows")

func privilegedSetup(tld, caPath, source, userSID string, remove, noHelper bool) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("must run as administrator")
	}

	if remove {
		err := errors.Join(hosts.RemoveHelper(), dns.RemoveNRPT())
		if caPath != "" {
			if fp, ferr := certs.FileFingerprint(caPath); ferr == nil {
				_ = exec.Command("certutil", "-delstore", "Root", fp).Run()
			}
		}
		return err
	}

	if tld == "" || strings.ContainsAny(tld, `/\. `) {
		return fmt.Errorf("invalid --tld %q", tld)
	}
	if !filepath.IsAbs(source) || filepath.Base(source) != "hosts.txt" {
		return fmt.Errorf("invalid --source %q", source)
	}

	// The DNS rule and the CA first: sites work without the helper, which Windows may refuse to run.
	if err := dns.SetNRPT(tld); err != nil {
		return fmt.Errorf("DNS rule for .%s: %w", tld, err)
	}
	out, err := exec.Command("certutil", "-addstore", "-f", "Root", caPath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("trust CA: %v: %s", err, bytes.TrimSpace(out))
	}
	if noHelper {
		return nil
	}

	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := hosts.InstallHelper(filepath.Join(filepath.Dir(self), hosts.HelperName), source, tld, userSID); err != nil {
		if hosts.IsBlocked(err) {
			// Don't leave a service behind that can never start (or an older helper's stale entries).
			_ = hosts.RemoveHelper()
			return errHelperBlocked
		}
		return fmt.Errorf("hosts helper: %w", err)
	}
	return nil
}

func newUninstallCommand() *cobra.Command {
	var purge, keepApp bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove Flock: daemon, PATH entry, hosts helper, DNS rule, CA trust and downloaded files (keeps your sites' settings and databases unless --purge)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := load()
			if err != nil {
				return err
			}
			// The app runs this (--keep-app) where no one can answer, e.g. in a hidden console window,
			// and passes --purge itself when the data should go.
			if !keepApp {
				purge = decidePurge(s.root, purge)
			}
			if err := uninstallService(); err != nil {
				return err
			}
			cmd.Println("✓ background daemon removed")

			removeFromShellPath(filepath.Join(s.root, "bin"))
			removeFromShellPath(node.GlobalBin(node.CurrentGlobalDir(s.root)))
			cmd.Println("✓ removed Flock from your PATH")

			self, _ := os.Executable()
			if err := runElevated(self, "privileged-setup", "--remove", "--ca", filepath.Join(s.root, "certs", "ca.crt")); err != nil {
				return err
			}
			cmd.Println("✓ removed the hosts helper, Flock's hosts entries, its DNS rule and CA trust")

			stopApp()
			if err := finishUninstall(cmd, s.root, purge); err != nil {
				return err
			}

			// The app's own uninstaller runs this command with --keep-app and removes the app itself.
			if !keepApp {
				switch removed, err := removeApp(); {
				case err != nil:
					cmd.Printf("! could not remove the Flock app (%v) — uninstall it in Settings → Apps\n", err)
				case removed:
					cmd.Println("✓ removing the Flock app")
				}
			}
			return nil
		},
	}
	uninstallFlags(cmd, &purge)
	cmd.Flags().BoolVar(&keepApp, "keep-app", false, "leave the Flock app installed (used by its uninstaller)")
	_ = cmd.Flags().MarkHidden("keep-app")
	return cmd
}
