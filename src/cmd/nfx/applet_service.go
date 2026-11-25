// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// service manager: list, status, up, down, restart, reload.

package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/schedule"
	"github.com/nfrastack/nfx/internal/supervise"
)

func init() {
	register("service", "service manager: list, status, up, down, restart, reload, enable, disable", "", runService)
}

func runService(args []string) int {
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", "", "service directory (default: $NFX_SERVICES_DIR, "+newServicesDir+", or "+legacyServicesDir+")")
	stateDir := fs.String("state-dir", "/container/state/supervise", "supervision state directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if strings.TrimSpace(*dir) == "" {
		*dir = autoServicesDir()
	}
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "service: usage: nfx service [--dir D] <list|status|up|down|restart|reload|enable|disable|forever|noforever|fatal|nofatal> [NAME] [CODES]")
		return 2
	}
	switch rest[0] {
	case "list":
		return svcList(*dir)
	case "status":
		return svcStatus(*dir, *stateDir)
	case "up":
		if len(rest) != 2 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service up NAME")
			return 2
		}
		return svcUp(*dir, *stateDir, rest[1])
	case "down":
		if len(rest) != 2 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service down NAME")
			return 2
		}
		return svcDown(*dir, *stateDir, rest[1])
	case "restart":
		if len(rest) != 2 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service restart NAME")
			return 2
		}
		return svcRestart(*dir, *stateDir, rest[1])
	case "reload":
		return svcReloadCmd(*dir, *stateDir, rest[1:])
	case "enable":
		if len(rest) != 2 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service enable NAME-or-PATH")
			return 2
		}
		return svcEnable(*dir, *stateDir, rest[1])
	case "forever":
		if len(rest) != 2 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service forever NAME")
			return 2
		}
		return svcForever(*dir, *stateDir, rest[1])
	case "noforever":
		if len(rest) != 2 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service noforever NAME")
			return 2
		}
		return svcNoforever(*dir, *stateDir, rest[1])
	case "fatal":
		if len(rest) < 3 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service fatal NAME CODE...")
			return 2
		}
		return svcFatal(*dir, *stateDir, rest[1], rest[2:])
	case "nofatal":
		if len(rest) != 2 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service nofatal NAME")
			return 2
		}
		return svcNoFatal(*dir, *stateDir, rest[1])
	case "disable":
		if len(rest) != 2 {
			fmt.Fprintln(os.Stderr, "service: usage: nfx service disable NAME")
			return 2
		}
		return svcDisable(*dir, *stateDir, rest[1])
	default:
		fmt.Fprintf(os.Stderr, "service: unknown command %q\n", rest[0])
		return 2
	}
}

func svcServices(dir string) ([]supervise.Service, error) {
	svcs, err := supervise.Discover(dir)
	if err != nil {
		return nil, err
	}
	if len(svcs) == 0 {
		return nil, fmt.Errorf("no services in %s", dir)
	}
	return svcs, nil
}

func findSvc(svcs []supervise.Service, name string) *supervise.Service {
	for i := range svcs {
		if svcs[i].ID == name {
			return &svcs[i]
		}
	}
	return nil
}

func svcList(dir string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	for _, s := range svcs {
		state := "up"
		if s.Down() {
			state = "down"
		}
		fmt.Printf("%-24s %s\n", s.ID, state)
	}
	return 0
}

func svcStatus(dir, stateDir string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	out, err := schedule.LoadState(stateDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: state: %v\n", err)
		return 1
	}
	rc := 0
	for _, s := range svcs {
		state := "up"
		if s.Down() {
			state = "down"
		}
		running := "-"
		if pid, alive := livePid(childPidFile(stateDir, s.ID)); alive {
			running = fmt.Sprintf("pid %d", pid)
		}
		last := "-"
		if o, ok := out[s.ID]; ok {
			last = fmt.Sprintf("exit=%d runs=%d last=%s", o.LastExit, o.Runs, o.LastRun.Format(time.RFC3339))
			if o.LastExit != 0 {
				rc = 1
			}
		}
		fmt.Printf("%-24s %-5s %-12s %s\n", s.ID, state, running, last)
	}
	return rc
}

func hupSupervisor(stateDir string) {
	if err := signalSupervisor(stateDir, syscall.SIGHUP); err != nil {
		fmt.Fprintf(os.Stderr, "service: notice: %v\n", err)
	}
}

func svcDown(dir, stateDir, name string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	if name == "all" {
		rc := 0
		for _, s := range svcs {
			if svcDownOne(stateDir, s) != 0 {
				rc = 1
			}
		}
		return rc
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	return svcDownOne(stateDir, *svc)
}

func svcDownOne(stateDir string, svc supervise.Service) int {
	name := svc.ID
	if svc.Down() {
		fmt.Printf("%s already down\n", name)
		return 0
	}
	if err := os.WriteFile(filepath.Join(svc.Dir, "down"), nil, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	fmt.Printf("%s down\n", name)
	hupSupervisor(stateDir)
	return 0
}

func svcUp(dir, stateDir, name string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	if name == "all" {
		rc := 0
		for _, s := range svcs {
			if svcUpOne(stateDir, s) != 0 {
				rc = 1
			}
		}
		return rc
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	return svcUpOne(stateDir, *svc)
}

func svcUpOne(stateDir string, svc supervise.Service) int {
	name := svc.ID
	if !svc.Down() {
		fmt.Printf("%s already up\n", name)
		return 0
	}
	if err := os.Remove(filepath.Join(svc.Dir, "down")); err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	fmt.Printf("%s up\n", name)
	hupSupervisor(stateDir)
	return 0
}

func svcForever(dir, _ string, name string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	if name == "all" {
		rc := 0
		for _, s := range svcs {
			if svcForeverOne(s) != 0 {
				rc = 1
			}
		}
		return rc
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	return svcForeverOne(*svc)
}

func svcForeverOne(svc supervise.Service) int {
	name := svc.ID
	if svc.Forever() {
		fmt.Printf("%s already forever\n", name)
		return 0
	}
	if err := os.WriteFile(filepath.Join(svc.Dir, "forever"), nil, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	fmt.Printf("%s forever\n", name)
	return 0
}

func svcNoforever(dir, _ string, name string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	if name == "all" {
		rc := 0
		for _, s := range svcs {
			if svcNoforeverOne(s) != 0 {
				rc = 1
			}
		}
		return rc
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	return svcNoforeverOne(*svc)
}

func svcNoforeverOne(svc supervise.Service) int {
	name := svc.ID
	if !svc.Forever() {
		fmt.Printf("%s not forever\n", name)
		return 0
	}
	if err := os.Remove(filepath.Join(svc.Dir, "forever")); err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	fmt.Printf("%s noforever\n", name)
	return 0
}

func svcFatal(dir, _ string, name string, codes []string) int {
	var nums []string
	for _, c := range codes {
		for _, f := range strings.FieldsFunc(c, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t'
		}) {
			n, err := strconv.Atoi(f)
			if err != nil || n < 1 || n > 255 {
				fmt.Fprintf(os.Stderr, "service: bad exit code %q (want 1-255)\n", f)
				return 2
			}
			nums = append(nums, strconv.Itoa(n))
		}
	}
	if len(nums) == 0 {
		fmt.Fprintln(os.Stderr, "service: usage: nfx service fatal NAME CODE...")
		return 2
	}
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	if name == "all" {
		rc := 0
		for _, s := range svcs {
			if svcFatalOne(s, nums) != 0 {
				rc = 1
			}
		}
		return rc
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	return svcFatalOne(*svc, nums)
}

func svcFatalOne(svc supervise.Service, nums []string) int {
	content := strings.Join(nums, ",") + "\n"
	if err := os.WriteFile(filepath.Join(svc.Dir, "fatal-exits"), []byte(content), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	fmt.Printf("%s fatal exits: %s\n", svc.ID, strings.Join(nums, ","))
	return 0
}

func svcNoFatal(dir, _ string, name string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	if name == "all" {
		rc := 0
		for _, s := range svcs {
			if svcNoFatalOne(s) != 0 {
				rc = 1
			}
		}
		return rc
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	return svcNoFatalOne(*svc)
}

func svcNoFatalOne(svc supervise.Service) int {
	name := svc.ID
	if _, err := os.Stat(filepath.Join(svc.Dir, "fatal-exits")); err != nil {
		fmt.Printf("%s has no fatal exits\n", name)
		return 0
	}
	if err := os.Remove(filepath.Join(svc.Dir, "fatal-exits")); err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	fmt.Printf("%s fatal exits cleared (99 stays fatal)\n", name)
	return 0
}

func svcRestart(dir, stateDir, name string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	if svc.Down() {
		fmt.Fprintf(os.Stderr, "service: %s is down; up it first\n", name)
		return 1
	}
	before := -1
	if out, err := schedule.LoadState(stateDir); err == nil {
		if o, ok := out[name]; ok {
			before = o.Runs
		}
	}
	pid, alive := livePid(childPidFile(stateDir, name))
	if !alive {
		fmt.Fprintf(os.Stderr, "service: %s not running; asking supervisor to start it\n", name)
		hupSupervisor(stateDir)
		if !waitForRuns(stateDir, name, before, 15*time.Second) {
			fmt.Fprintf(os.Stderr, "service: %s did not start\n", name)
			return 1
		}
		fmt.Printf("%s started\n", name)
		return 0
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	if err := supervise.WriteRestartRequest(svc.Dir, pid); err != nil {
		fmt.Fprintf(os.Stderr, "service: %v (restart will count as a crash)\n", err)
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		fmt.Fprintf(os.Stderr, "service: signal %d: %v\n", pid, err)
		supervise.RemoveRestartRequest(svc.Dir)
		return 1
	}
	if !waitForRuns(stateDir, name, before, 20*time.Second) {
		fmt.Fprintf(os.Stderr, "service: %s did not restart in time\n", name)
		supervise.RemoveRestartRequest(svc.Dir)
		return 1
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, alive := livePid(childPidFile(stateDir, name)); alive {
			break
		}
		if !time.Now().Before(deadline) {
			fmt.Fprintf(os.Stderr, "service: %s restarted but is not running yet\n", name)
			supervise.RemoveRestartRequest(svc.Dir)
			return 1
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Printf("%s restarted\n", name)
	return 0
}

func waitForRuns(stateDir, name string, before int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if out, err := schedule.LoadState(stateDir); err == nil {
			if o, ok := out[name]; ok && o.Runs > before {
				return true
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func availableRoots() []string {
	if env := os.Getenv("NFX_AVAILABLE_ROOTS"); env != "" {
		return strings.Split(env, ":")
	}
	return []string{"/container/base/run/available", "/container/run/available"}
}

func resolveAvailable(name string) (string, bool) {
	for _, root := range availableRoots() {
		cand := filepath.Join(root, name)
		if st, err := os.Stat(filepath.Join(cand, "run")); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return cand, true
		}
	}
	return "", false
}

func svcEnable(dir, stateDir, name string) int {
	src := name
	if !filepath.IsAbs(name) && !strings.ContainsRune(name, '/') {
		var ok bool
		src, ok = resolveAvailable(name)
		if !ok {
			fmt.Fprintf(os.Stderr, "service: no available service %q\n", name)
			return 1
		}
		name = filepath.Base(src)
	}
	st, err := os.Stat(src)
	if err != nil || !st.IsDir() {
		fmt.Fprintf(os.Stderr, "service: %s is not a directory\n", src)
		return 1
	}
	if _, err := os.Stat(filepath.Join(src, "run")); err != nil {
		fmt.Fprintf(os.Stderr, "service: %s has no executable run script\n", src)
		return 1
	}
	link := filepath.Join(dir, filepath.Base(name))
	if cur, err := os.Lstat(link); err == nil {
		if cur.Mode()&os.ModeSymlink != 0 {
			fmt.Printf("%s already enabled\n", filepath.Base(name))
			_ = os.Remove(filepath.Join(link, "down"))
			hupSupervisor(stateDir)
			return 0
		}
		fmt.Fprintf(os.Stderr, "service: %s exists and is not a link - refusing (remove manually)\n", link)
		return 1
	}
	if err := os.Symlink(src, link); err != nil {
		fmt.Fprintf(os.Stderr, "service: enable %s: %v\n", name, err)
		return 1
	}
	fmt.Printf("%s enabled\n", filepath.Base(name))
	hupSupervisor(stateDir)
	return 0
}

func svcDisable(dir, stateDir, name string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		link := filepath.Join(dir, name)
		if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(link); err != nil {
				fmt.Fprintf(os.Stderr, "service: %v\n", err)
				return 1
			}
			fmt.Printf("%s disabled\n", name)
			hupSupervisor(stateDir)
			return 0
		}
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	fi, err := os.Lstat(filepath.Join(dir, svc.ID))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		fmt.Fprintf(os.Stderr, "service: %s is not a link; refusing (remove manually)\n", name)
		return 1
	}
	if err := os.Remove(filepath.Join(dir, svc.ID)); err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	fmt.Printf("%s disabled\n", svc.ID)
	hupSupervisor(stateDir)
	return 0
}

func svcReload(dir, stateDir, name string) int {
	svcs, err := svcServices(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	svc := findSvc(svcs, name)
	if svc == nil {
		fmt.Fprintf(os.Stderr, "service: no such service %q\n", name)
		return 1
	}
	if svc.Down() {
		fmt.Fprintf(os.Stderr, "service: %s is down\n", name)
		return 1
	}
	pid, alive := livePid(childPidFile(stateDir, name))
	if !alive {
		fmt.Fprintf(os.Stderr, "service: %s not running\n", name)
		return 1
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service: %v\n", err)
		return 1
	}
	if err := proc.Signal(syscall.SIGHUP); err != nil {
		fmt.Fprintf(os.Stderr, "service: reload %s: %v\n", name, err)
		return 1
	}
	fmt.Printf("%s reloaded\n", name)
	return 0
}

func svcReloadCmd(dir, stateDir string, args []string) int {
	for _, a := range args {
		if a == "--signal" || a == "--check" || a == "--match" || a == "--pid-file" ||
			strings.HasPrefix(a, "--signal=") || strings.HasPrefix(a, "--check=") ||
			strings.HasPrefix(a, "--match=") || strings.HasPrefix(a, "--pid-file=") {
			return svcReloadGeneric(args)
		}
	}
	if len(args) == 1 && (args[0] == "nginx" || args[0] == "php-fpm") {
		return svcReloadGeneric(args)
	}
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "service: usage: nfx service reload [--signal SIG] [--check cmd] [--match R] [--pid-file F] [nginx|php-fpm|NAME]")
		return 2
	}
	return svcReload(dir, stateDir, args[0])
}

func svcReloadGeneric(args []string) int {
	fs := flag.NewFlagSet("service reload", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	signal := fs.String("signal", "", "signal to send (default per service; eg HUP, USR2)")
	match := fs.String("match", "", "regex matched against full command lines")
	pidFile := fs.String("pid-file", "", "read target pid from this file")
	check := fs.String("check", "", "validation command run first (abort reload on failure, eg 'nginx -t')")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if len(rest) != 1 && *match == "" && *pidFile == "" {
		fmt.Fprintln(os.Stderr, "service reload [--signal SIG] [--check cmd] [--match R] [--pid-file F] [nginx|php-fpm|NAME]")
		return 2
	}
	target := ""
	if len(rest) == 1 {
		target = rest[0]
	}
	sig := *signal
	checkCmd := *check
	switch target {
	case "nginx":
		if sig == "" {
			sig = "HUP"
		}
		if checkCmd == "" {
			checkCmd = "nginx -t"
		}
		if *match == "" && *pidFile == "" {
			*match = "nginx: master process"
		}
	case "php-fpm":
		if sig == "" {
			sig = "USR2"
		}
		if *match == "" && *pidFile == "" {
			*match = "php-fpm: master process"
		}
	case "":
	default:
		if *match == "" && *pidFile == "" {
			*match = target
		}
	}
	if checkCmd != "" {
		chk := strings.Fields(checkCmd)
		if len(chk) == 0 {
			fmt.Fprintln(os.Stderr, "service reload: empty --check command")
			return 2
		}
		c := exec.Command(chk[0], chk[1:]...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "service reload: check failed - not reloading: %v\n", err)
			return 1
		}
	}
	signo, err := parseReloadSignal(sig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service reload: %v\n", err)
		return 2
	}
	var pids []int
	if *pidFile != "" {
		raw, err := os.ReadFile(*pidFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "service reload: %v\n", err)
			return 1
		}
		pid, err := strconv.Atoi(strings.TrimSpace(strings.Split(string(raw), "\n")[0]))
		if err != nil || pid <= 1 {
			fmt.Fprintf(os.Stderr, "service reload: bad pid in %s\n", *pidFile)
			return 1
		}
		pids = []int{pid}
	} else {
		pids, err = matchProcesses(*match)
		if err != nil {
			fmt.Fprintf(os.Stderr, "service reload: %v\n", err)
			return 1
		}
		if len(pids) == 0 {
			fmt.Fprintf(os.Stderr, "service reload: no process matching %q\n", *match)
			return 1
		}
	}
	for _, pid := range pids {
		if err := syscall.Kill(pid, signo); err != nil {
			fmt.Fprintf(os.Stderr, "service reload: signal %d: %v\n", pid, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "service reload: signaled %d (%s)\n", pid, sigName(signo))
	}
	return 0
}

func parseReloadSignal(s string) (syscall.Signal, error) {
	switch strings.ToUpper(strings.TrimPrefix(s, "SIG")) {
	case "", "HUP":
		return syscall.SIGHUP, nil
	case "USR1":
		return syscall.SIGUSR1, nil
	case "USR2":
		return syscall.SIGUSR2, nil
	case "TERM":
		return syscall.SIGTERM, nil
	case "INT":
		return syscall.SIGINT, nil
	case "QUIT":
		return syscall.SIGQUIT, nil
	case "WINCH":
		return syscall.SIGWINCH, nil
	default:
		return 0, fmt.Errorf("unsupported signal %q", s)
	}
}

func sigName(s syscall.Signal) string {
	switch s {
	case syscall.SIGHUP:
		return "HUP"
	case syscall.SIGUSR1:
		return "USR1"
	case syscall.SIGUSR2:
		return "USR2"
	case syscall.SIGTERM:
		return "TERM"
	default:
		return fmt.Sprintf("%d", int(s))
	}
}

func ppidOf(pid int) int {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 1
	}
	s := string(raw)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return 1
	}
	fields := strings.Fields(s[i+1:])
	if len(fields) < 2 {
		return 1
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil || ppid < 1 {
		return 1
	}
	return ppid
}

func matchProcesses(pattern string) ([]int, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []int
	self := os.Getpid()
	skip := map[int]bool{self: true}
	for pid := ppidOf(self); pid > 1; pid = ppidOf(pid) {
		if skip[pid] {
			break
		}
		skip[pid] = true
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmdline := strings.ReplaceAll(string(raw), "\x00", " ")
		cmdline = strings.TrimSpace(cmdline)
		if cmdline == "" {
			continue
		}
		if pid == os.Getpid() {
			continue
		}
		if skip[pid] {
			continue
		}
		if re.MatchString(cmdline) {
			out = append(out, pid)
		}
	}
	return out, nil
}
