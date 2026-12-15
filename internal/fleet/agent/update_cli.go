package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netproxy"
	"github.com/Hello-CTF/NexTerm/internal/version"
)

const updateOverallTimeout = 20 * time.Minute

var (
	// cliUpgraderFactory builds the Upgrader used by `update`; it is always pinned to the fixed official release source.
	cliUpgraderFactory = defaultUpgrader
	cliExecutable      = os.Executable
	cliGOOS            = runtime.GOOS
	cliStdin           = io.Reader(os.Stdin)
	// cliProcessInJob reports whether this process runs inside a Windows job object.
	cliProcessInJob    = currentProcessInJob
	cliStdinIsTerminal = func() bool {
		info, err := os.Stdin.Stat()
		return err == nil && info.Mode()&os.ModeCharDevice != 0
	}
)

// taskStopper is implemented by the Windows scheduled-task manager.
type taskStopper interface {
	Stop(ctx context.Context) error
}

const (
	// The replace script waits for this command's process to exit, not for a fixed delay.
	updateNoticeTaskRestart = "The program files are replaced and the scheduled task restarts once this command exits"
	updateNoticeTaskManual  = "The program files are replaced once this command exits; then restart the device agent's scheduled task or service to load the new version"
	// updateNoticeHealth follows a notice that the service restarts on its own: the replace script then waits for the new agent.
	updateNoticeHealth = "The new version must connect to the server within %d seconds of starting, or the current version is restored automatically; the result is recorded in the data directory file " + upgradeLogName
)

// latestReleaseURL derives the "latest release" page from the fixed release download base.
func latestReleaseURL(baseURL string) string {
	return strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/download") + "/latest"
}

// resolveLatestVersion asks the official release source (never the control server) for the latest non-prerelease
// tag by reading the redirect target of /releases/latest; nothing is downloaded or executed at this step.
func resolveLatestVersion(ctx context.Context, baseURL string) (string, error) {
	client := &http.Client{
		Timeout:       cliTimeout,
		Transport:     netproxy.Transport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, latestReleaseURL(baseURL), nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	_ = response.Body.Close()
	location := response.Header.Get("Location")
	index := strings.LastIndex(location, "/tag/v")
	if response.StatusCode < 300 || response.StatusCode > 399 || index < 0 {
		return "", msg.Errorf("Unable to parse the latest version from %s (HTTP %d)", latestReleaseURL(baseURL), response.StatusCode)
	}
	latest := location[index+len("/tag/v"):]
	if err := validateReleaseVersion(latest); err != nil {
		return "", err
	}
	return latest, nil
}

// compareReleaseVersions returns -1/0/1 for current vs target; ok is false when either is not a semantic version.
func compareReleaseVersions(current, target string) (int, bool) {
	c, t := "v"+strings.TrimPrefix(current, "v"), "v"+strings.TrimPrefix(target, "v")
	if !semver.IsValid(c) || !semver.IsValid(t) {
		return 0, false
	}
	return semver.Compare(c, t), true
}

func cliUpdate(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	set := newFlagSet("update", stderr)
	target := set.String("version", "", "Target version (defaults to the latest official release)")
	var yes, force bool
	set.BoolVar(&yes, "yes", false, "Skip the confirmation prompt")
	set.BoolVar(&yes, "y", false, "Same as --yes")
	set.BoolVar(&force, "force", false, "Allow reinstalling the same version or downgrading")
	set.BoolVar(&force, "f", false, "Same as --force")
	check := set.Bool("check", false, "Check the version only; do not download or replace")
	if err := set.Parse(args); err != nil {
		return ExitUsage
	}
	if set.NArg() > 0 {
		fmt.Fprintf(stderr, "agent update: unexpected argument %q\n", applog.RedactText(set.Arg(0)))
		return ExitUsage
	}
	if len(cliServicePrefix) > 0 {
		fmt.Fprintln(stderr, "agent update: the embedded distribution (nexterm-server agent) does not support update; upgrade nexterm-server instead")
		return ExitError
	}
	wanted := strings.TrimPrefix(*target, "v")
	if *target != "" {
		if err := validateReleaseVersion(wanted); err != nil {
			printCLIError(stderr, "agent update:", err)
			return ExitUsage
		}
	}
	executable, err := cliExecutable()
	if err != nil {
		printCLIError(stderr, "agent update:", err)
		return ExitError
	}
	upgrader := cliUpgraderFactory(executable)
	if upgrader.LogPath == "" {
		if dir, err := resolveDataDir("", getenv); err == nil {
			upgrader.LogPath = upgradeLogPathIn(dir)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateOverallTimeout)
	defer cancel()

	current := version.Version
	if wanted == "" {
		resolveCtx, resolveCancel := context.WithTimeout(ctx, cliTimeout)
		latest, err := resolveLatestVersion(resolveCtx, upgrader.BaseURL)
		resolveCancel()
		if err != nil {
			printCLIError(stderr, msg.T("agent update: failed to query the latest version: "), err)
			return ExitError
		}
		wanted = latest
	}
	cmp, comparable := compareReleaseVersions(current, wanted)
	fmt.Fprintf(stdout, "Current version: %s\nTarget version: %s\n", current, wanted)
	if *check {
		switch {
		case !comparable:
			fmt.Fprintln(stdout, "The current version is not an official release and cannot be compared with the target version")
		case cmp < 0:
			fmt.Fprintf(stdout, "Update available: %s -> %s\n", current, wanted)
		case cmp == 0:
			fmt.Fprintln(stdout, "Already up to date")
		default:
			fmt.Fprintln(stdout, "The current version is newer than the target version")
		}
		return ExitOK
	}
	switch {
	case !comparable && !force:
		fmt.Fprintln(stderr, "agent update: the current version is not an official release and cannot be compared; add --force to replace it")
		return ExitUsage
	case comparable && cmp == 0 && !force:
		fmt.Fprintf(stdout, "Already up to date (%s); no update needed. To reinstall, add --force\n", current)
		return ExitOK
	case comparable && cmp > 0 && !force:
		if *target == "" {
			fmt.Fprintf(stdout, "The current version %s is not lower than the latest release %s; no update needed\n", current, wanted)
			return ExitOK
		}
		fmt.Fprintf(stderr, "agent update: target version %s is lower than the current version %s; add --force to downgrade\n", wanted, current)
		return ExitUsage
	}
	if !yes {
		if !cliStdinIsTerminal() {
			fmt.Fprintln(stderr, "agent update: --yes is required in a non-interactive environment to continue")
			return ExitUsage
		}
		fmt.Fprintf(stdout, "This will update the device agent from %s to %s and restart the device agent service. Continue? [y/N] ", current, wanted)
		line, _ := bufio.NewReader(cliStdin).ReadString('\n')
		if answer := strings.ToLower(strings.TrimSpace(line)); answer != "y" && answer != "yes" {
			fmt.Fprintln(stdout, "Canceled")
			return ExitError
		}
	}
	if err := checkWritableDir(filepath.Dir(upgrader.Executable)); err != nil {
		fmt.Fprintf(stderr, "agent update: no permission to write %s: %s\nRun it again as the user who installed the program (if installed as administrator or root, elevate privileges)\n", filepath.Dir(upgrader.Executable), applog.RedactText(err.Error()))
		return ExitError
	}
	if upgrader.Logger == nil {
		upgrader.Logger = slog.New(applog.NewRedactingHandler(slog.NewTextHandler(stderr, nil)))
	}
	fmt.Fprintf(stdout, "Downloading %s from the official release and verifying the Minisign signature and SHA256SUMS...\n", wanted)
	if err := upgrader.Upgrade(ctx, wanted); err != nil {
		printCLIError(stderr, msg.T("agent update: upgrade failed, the current version is unchanged: "), err)
		return ExitError
	}
	fmt.Fprintf(stdout, "Upgrade ready: %s -> %s\n", current, wanted)
	manager := cliNewManager(getenv)
	state := manager.Status(ctx)
	switch {
	case cliGOOS == "windows" && state.Active:
		// The task runs with IgnoreNew, so the replace script's /Run is dropped while this instance is alive: end it first,
		// unless ending the task's job would also terminate a replace script that stayed inside it.
		inJob, jobErr := cliProcessInJob()
		if !upgrader.LastReplaceDetached() && (inJob || jobErr != nil) {
			fmt.Fprintln(stderr, "agent update: this terminal was launched by the device agent's scheduled task, and ending the task would also stop the replacement script, so it was skipped. Run agent update again from a terminal that does not go through the device agent, or restart the scheduled task manually after the replacement completes")
			fmt.Fprintln(stdout, updateNoticeTaskManual)
			break
		}
		var stopErr error = msg.New("The current service manager does not support ending scheduled tasks")
		if stopper, ok := manager.(taskStopper); ok {
			stopErr = stopper.Stop(ctx)
		}
		if stopErr == nil {
			fmt.Fprintln(stdout, updateNoticeTaskRestart)
			fmt.Fprintf(stdout, updateNoticeHealth+"\n", replaceHealthTimeoutSeconds)
			break
		}
		printCLIError(stderr, msg.T("agent update: failed to end the running scheduled task: "), stopErr)
		fmt.Fprintln(stdout, updateNoticeTaskManual)
	case state.Installed:
		fmt.Fprintln(stdout, "The program files are replaced and the device agent service restarts automatically once this command exits")
		fmt.Fprintf(stdout, updateNoticeHealth+"\n", replaceHealthTimeoutSeconds)
	default:
		fmt.Fprintln(stdout, "The program files are replaced once this command exits. The device agent service is not installed; if the device agent is running manually, restart it yourself")
	}
	return ExitOK
}

func checkWritableDir(dir string) error {
	file, err := os.CreateTemp(dir, ".nexterm-writecheck-*")
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return pathErr.Err
		}
		return err
	}
	name := file.Name()
	_ = file.Close()
	return os.Remove(name)
}
