// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"os"
	"os/user"
	"sort"
	"strconv"
	"strings"
)

func init() {
	register("ps", "list processes", "", runPs)
}

type procInfo struct {
	pid     int
	ppid    int
	user    string
	cpu     float64
	mem     float64
	rss     int64
	command string
}

func psUsage() {
	fmt.Fprintln(os.Stderr, "Usage: ps [-efax] [-h]")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "List all processes with CPU and memory")
}

func runPs(args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			psUsage()
			return 0
		}
	}
	var rest []string
	for _, a := range args {
		if isDisplayAllCluster(a) {
			continue
		}
		rest = append(rest, a)
	}
	fs := flag.NewFlagSet("ps", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = psUsage
	if err := fs.Parse(rest); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		psUsage()
		return 2
	}
	procs, err := scanProcs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ps: %v\n", err)
		return 1
	}
	fmt.Printf("%-8s %-8s %-10s %5s %5s %8s %s\n", "PID", "PPID", "USER", "%CPU", "%MEM", "RSS", "COMMAND")
	for _, p := range procs {
		fmt.Printf("%-8d %-8d %-10s %5.1f %5.1f %8s %s\n", p.pid, p.ppid, p.user, p.cpu, p.mem, humanKB(p.rss), p.command)
	}
	return 0
}

func isDisplayAllCluster(a string) bool {
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return false
	}
	for _, c := range a[1:] {
		switch c {
		case 'e', 'f', 'a', 'x':
		default:
			return false
		}
	}
	return true
}

func humanKB(kb int64) string {
	if kb < 1024 {
		return fmt.Sprintf("%dK", kb)
	}
	if kb < 1024*1024 {
		return fmt.Sprintf("%.1fM", float64(kb)/1024)
	}
	return fmt.Sprintf("%.1fG", float64(kb)/1024/1024)
}

func scanProcs() ([]procInfo, error) {
	memTotal := readMemTotal()
	btime := readBtime()
	clkTck := 100.0
	now := readUptime()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []procInfo
	uidCache := map[string]string{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		st, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		fields := splitStat(string(st))
		if len(fields) < 22 {
			continue
		}
		ppid, _ := strconv.Atoi(fields[3])
		utime, _ := strconv.ParseFloat(fields[13], 64)
		stime, _ := strconv.ParseFloat(fields[14], 64)
		starttime, _ := strconv.ParseFloat(fields[21], 64)
		elapsed := now - (btime + starttime/clkTck)
		if elapsed < 1 {
			elapsed = 1
		}
		cpu := (utime + stime) / clkTck / elapsed * 100
		status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			continue
		}
		uid := parseStatusField(string(status), "Uid:")
		rss := parseStatusRSS(string(status))
		username, ok := uidCache[uid]
		if !ok {
			username = uid
			if u, err := user.LookupId(uid); err == nil {
				username = u.Username
			}
			uidCache[uid] = username
		}
		mem := 0.0
		if memTotal > 0 {
			mem = float64(rss) / float64(memTotal) * 100
		}
		cmd := readCmdline(pid, fields[1])
		out = append(out, procInfo{pid: pid, ppid: ppid, user: username, cpu: cpu, mem: mem, rss: rss, command: cmd})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pid < out[j].pid })
	return out, nil
}

func splitStat(s string) []string {
	open := strings.Index(s, "(")
	close := strings.LastIndex(s, ")")
	if open < 0 || close < 0 || close <= open {
		return strings.Fields(s)
	}
	comm := s[open+1 : close]
	rest := strings.Fields(s[close+1:])
	out := []string{"", comm}
	return append(out, rest...)
}

func parseStatusField(status, key string) string {
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, key) {
			f := strings.Fields(strings.TrimPrefix(line, key))
			if len(f) > 0 {
				return f[0]
			}
		}
	}
	return ""
}

func parseStatusRSS(status string) int64 {
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			f := strings.Fields(strings.TrimPrefix(line, "VmRSS:"))
			if len(f) > 0 {
				v, _ := strconv.ParseInt(f[0], 10, 64)
				return v
			}
		}
	}
	return 0
}

func readMemTotal() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			f := strings.Fields(strings.TrimPrefix(line, "MemTotal:"))
			if len(f) > 0 {
				v, _ := strconv.ParseInt(f[0], 10, 64)
				return v
			}
		}
	}
	return 0
}

func readBtime() float64 {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "btime ") {
			v, _ := strconv.ParseFloat(strings.TrimPrefix(line, "btime "), 64)
			return v
		}
	}
	return 0
}

func readUptime() float64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(data))
	if len(f) > 0 {
		v, _ := strconv.ParseFloat(f[0], 64)
		return v
	}
	return 0
}

func readCmdline(pid int, comm string) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(data) == 0 {
		return "[" + comm + "]"
	}
	s := strings.ReplaceAll(string(data), "\x00", " ")
	return strings.TrimSpace(s)
}
