// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func init() {
	register("ports", "list open ports with owning process", "", runPorts)
}

type portEntry struct {
	Proto   string
	LocalIP string
	LocalPt int
	RemIP   string
	RemPt   int
	State   string
	Inode   uint64
	PID     int
	Program string
}

var tcpStates = map[string]string{
	"01": "ESTABLISHED", "02": "SYN_SENT", "03": "SYN_RECV",
	"04": "FIN_WAIT1", "05": "FIN_WAIT2", "06": "TIME_WAIT",
	"07": "CLOSE", "08": "CLOSE_WAIT", "09": "LAST_ACK",
	"0A": "LISTEN", "0B": "CLOSING",
}

func runPorts(args []string) int {
	fs := flag.NewFlagSet("ports", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	listen := fs.Bool("listen", false, "only show listening sockets")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var out []portEntry
	for _, f := range []struct{ path, proto string }{
		{"/proc/net/tcp", "tcp"}, {"/proc/net/tcp6", "tcp6"},
		{"/proc/net/udp", "udp"}, {"/proc/net/udp6", "udp6"},
	} {
		out = append(out, parseProcNet(f.path, f.proto)...)
	}
	attachOwners(out)
	if *listen {
		var filtered []portEntry
		for _, e := range out {
			if e.State == "LISTEN" || strings.HasPrefix(e.Proto, "udp") {
				filtered = append(filtered, e)
			}
		}
		out = filtered
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Proto != out[j].Proto {
			return out[i].Proto < out[j].Proto
		}
		return out[i].LocalPt < out[j].LocalPt
	})
	fmt.Printf("%-5s %-22s %-22s %-12s %s\n", "PROTO", "LOCAL", "REMOTE", "STATE", "PID/PROGRAM")
	for _, e := range out {
		owner := "-"
		if e.PID > 0 {
			owner = strconv.Itoa(e.PID)
			if e.Program != "" {
				owner += "/" + e.Program
			}
		}
		fmt.Printf("%-5s %-22s %-22s %-12s %s\n",
			e.Proto,
			fmt.Sprintf("%s:%d", e.LocalIP, e.LocalPt),
			fmt.Sprintf("%s:%d", e.RemIP, e.RemPt),
			e.State, owner)
	}
	return 0
}

var progByPid = map[int]string{}

func parseHexAddr(s string) (string, int) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return s, 0
	}
	port, _ := strconv.ParseUint(parts[1], 16, 16)
	ip := parts[0]
	if len(ip) == 8 {
		b := make([]byte, 4)
		for i := 0; i < 4; i++ {
			v, _ := strconv.ParseUint(ip[i*2:i*2+2], 16, 8)
			b[3-i] = byte(v)
		}
		return net.IP(b).String(), int(port)
	}
	if len(ip) == 32 {
		b := make([]byte, 16)
		for i := 0; i < 16; i++ {
			v, _ := strconv.ParseUint(ip[i*2:i*2+2], 16, 8)
			b[i] = byte(v)
		}
		return net.IP(b).String(), int(port)
	}
	return ip, int(port)
}

func parseProcNet(path, proto string) []portEntry {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []portEntry
	for i, line := range strings.Split(string(data), "\n") {
		if i == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		lip, lpt := parseHexAddr(f[1])
		rip, rpt := parseHexAddr(f[2])
		state := "*"
		if strings.HasPrefix(proto, "tcp") {
			state = tcpStates[f[3]]
			if state == "" {
				state = f[3]
			}
		}
		ino, _ := strconv.ParseUint(f[9], 10, 64)
		out = append(out, portEntry{
			Proto: proto, LocalIP: lip, LocalPt: lpt,
			RemIP: rip, RemPt: rpt, State: state, Inode: ino,
		})
	}
	return out
}

func attachOwners(entries []portEntry) {
	owners := map[uint64][2]interface{}{}
	if fds, err := filepath.Glob("/proc/[0-9]*/fd/*"); err == nil {
		for _, fd := range fds {
			target, err := os.Readlink(fd)
			if err != nil || !strings.HasPrefix(target, "socket:[") {
				continue
			}
			num := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
			ino, err := strconv.ParseUint(num, 10, 64)
			if err != nil {
				continue
			}
			parts := strings.Split(fd, "/")
			if len(parts) < 3 {
				continue
			}
			pid, err := strconv.Atoi(parts[2])
			if err != nil {
				continue
			}
			prog := progByPid[pid]
			if prog == "" {
				if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
					prog = strings.TrimSpace(string(b))
					progByPid[pid] = prog
				}
			}
			owners[ino] = [2]interface{}{pid, prog}
		}
	}
	for i := range entries {
		if v, ok := owners[entries[i].Inode]; ok {
			entries[i].PID = v[0].(int)
			if s, ok := v[1].(string); ok {
				entries[i].Program = s
			}
		}
	}
}
