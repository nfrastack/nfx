// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func init() {
	register("wait", "wait for tcp/http/file/dir/socket/mysql/pgsql readiness", "", runWait)
}

func runWait(args []string) int {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	timeout := fs.Duration("timeout", 60*time.Second, "give up after this long (0 = wait forever)")
	interval := fs.Duration("interval", 500*time.Millisecond, "retry interval")
	retries := fs.Int("retries", 0, "give up after this many attempts (0 = unlimited)")
	stable := fs.Int("stable", 1, "require this many consecutive successes (flapping services)")
	logFile := fs.String("log-file", "", "append timestamped events here too")
	printFound := fs.Bool("print", false, "print file contents to stdout when a file target becomes ready")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) < 1 {
		fmt.Fprintln(os.Stderr, "wait [--timeout 60s] [--interval 500ms] tcp|http|file|dir|socket|unix|mysql|pgsql ...")
		fmt.Fprintln(os.Stderr, "  tcp:    wait tcp host port")
		fmt.Fprintln(os.Stderr, "  http:   wait http[s]://url (2xx/3xx ok)")
		fmt.Fprintln(os.Stderr, "  file:   wait file /path/to/file")
		fmt.Fprintln(os.Stderr, "  dir:    wait dir /path/to/dir")
		fmt.Fprintln(os.Stderr, "  socket: wait socket|unix /path/to.sock (dials it)")
		fmt.Fprintln(os.Stderr, "  mysql:  wait mysql host port user pass (mysqladmin ping)")
		fmt.Fprintln(os.Stderr, "  pgsql:  wait pgsql host port [user] (pg_isready)")
		return 2
	}
	var check func() bool
	var desc string
	switch pos[0] {
	case "tcp":
		if len(pos) != 3 {
			fmt.Fprintln(os.Stderr, "wait tcp <host> <port>")
			return 2
		}
		if _, err := strconv.Atoi(pos[2]); err != nil {
			fmt.Fprintf(os.Stderr, "wait: bad port %q\n", pos[2])
			return 2
		}
		addr := net.JoinHostPort(pos[1], pos[2])
		desc = "tcp " + addr
		check = func() bool {
			c, err := net.DialTimeout("tcp", addr, 2*time.Second)
			if err != nil {
				return false
			}
			c.Close()
			return true
		}
	case "http", "https":
		if len(pos) != 2 {
			fmt.Fprintln(os.Stderr, "wait http <url>")
			return 2
		}
		url := pos[1]
		if !strings.Contains(url, "://") {
			url = pos[0] + "://" + url
		}
		desc = url
		client := &http.Client{Timeout: 5 * time.Second}
		check = func() bool {
			resp, err := client.Get(url)
			if err != nil {
				return false
			}
			defer resp.Body.Close()
			return resp.StatusCode < 400
		}
	case "file":
		if len(pos) != 2 {
			fmt.Fprintln(os.Stderr, "wait file <path>")
			return 2
		}
		desc = "file " + pos[1]
		check = func() bool {
			_, err := os.Stat(pos[1])
			return err == nil
		}
	case "dir":
		if len(pos) != 2 {
			fmt.Fprintln(os.Stderr, "wait dir <path>")
			return 2
		}
		desc = "dir " + pos[1]
		check = func() bool {
			st, err := os.Stat(pos[1])
			return err == nil && st.IsDir()
		}
	case "socket", "unix":
		if len(pos) != 2 {
			fmt.Fprintln(os.Stderr, "wait socket|unix <path>")
			return 2
		}
		desc = "socket " + pos[1]
		check = func() bool {
			c, err := net.DialTimeout("unix", pos[1], 2*time.Second)
			if err != nil {
				return false
			}
			c.Close()
			return true
		}
	case "mysql":
		if len(pos) != 5 {
			fmt.Fprintln(os.Stderr, "wait mysql <host> <port> <user> <pass>")
			return 2
		}
		if _, err := strconv.Atoi(pos[2]); err != nil {
			fmt.Fprintf(os.Stderr, "wait: bad port %q\n", pos[2])
			return 2
		}
		bin, err := lookPathOne("mariadb-admin", "mysqladmin")
		if err != nil {
			fmt.Fprintln(os.Stderr, "wait: no MySQL or MariaDB client detected")
			return 1
		}
		host, port, user, pass := pos[1], pos[2], pos[3], pos[4]
		desc = fmt.Sprintf("mysql %s:%s", host, port)
		check = func() bool {
			cmd := exec.Command(bin, "-u"+user, "-P"+port, "-h"+host, "-p"+pass, "status")
			return cmd.Run() == nil
		}
	case "pgsql", "postgres":
		if len(pos) < 3 || len(pos) > 4 {
			fmt.Fprintln(os.Stderr, "wait pgsql <host> <port> [user]")
			return 2
		}
		if _, err := strconv.Atoi(pos[2]); err != nil {
			fmt.Fprintf(os.Stderr, "wait: bad port %q\n", pos[2])
			return 2
		}
		bin, err := lookPathOne("pg_isready")
		if err != nil {
			fmt.Fprintln(os.Stderr, "wait: no PostgreSQL client detected")
			return 1
		}
		host, port := pos[1], pos[2]
		user := ""
		if len(pos) == 4 {
			user = pos[3]
		}
		desc = fmt.Sprintf("pgsql %s:%s", host, port)
		check = func() bool {
			args := []string{"-h", host, "-p", port}
			if user != "" {
				args = append(args, "-U", user)
			}
			cmd := exec.Command(bin, args...)
			return cmd.Run() == nil
		}
	default:
		fmt.Fprintf(os.Stderr, "wait: unknown target %q (want tcp|http|file|dir|socket|mysql|pgsql)\n", pos[0])
		return 2
	}
	noDeadline := *timeout <= 0
	deadline := time.Now().Add(*timeout)
	var logFH *os.File
	if *logFile != "" {
		var err error
		logFH, err = os.OpenFile(*logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "wait: %v\n", err)
			return 1
		}
		defer logFH.Close()
	}
	attempts, consecutive := 0, 0
	event := func(format string, a ...any) {
		line := fmt.Sprintf("%s wait: %s", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, a...))
		fmt.Fprintln(os.Stderr, line)
		if logFH != nil {
			fmt.Fprintln(logFH, line)
		}
	}
	succeed := func() int {
		event("%s ready (attempt %d)", desc, attempts)
		if *printFound {
			printTarget(pos)
		}
		return 0
	}
	giveUp := func(reason string) int {
		event("%s", reason)
		return 1
	}
	attempts, consecutive = 0, 0
	for {
		attempts++
		if check() {
			consecutive++
			if consecutive >= *stable {
				return succeed()
			}
		} else {
			consecutive = 0
		}
		if *retries > 0 && attempts >= *retries {
			return giveUp(fmt.Sprintf("%s: gave up after %d attempts", desc, attempts))
		}
		if !noDeadline && time.Now().Add(*interval).After(deadline) {
			time.Sleep(time.Until(deadline))
			attempts++
			if check() {
				consecutive++
				if consecutive >= *stable {
					return succeed()
				}
			} else {
				consecutive = 0
			}
			if *retries > 0 && attempts >= *retries {
				return giveUp(fmt.Sprintf("%s: gave up after %d attempts", desc, attempts))
			}
			return giveUp(fmt.Sprintf("%s: timeout after %s", desc, timeout.String()))
		}
		time.Sleep(*interval)
	}
}

func lookPathOne(names ...string) (string, error) {
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("none of %v on PATH", names)
}

func printTarget(pos []string) {
	if len(pos) == 2 && pos[0] == "file" {
		if raw, err := os.ReadFile(pos[1]); err == nil {
			fmt.Print(string(raw))
		} else {
			fmt.Fprintf(os.Stderr, "wait: print: %v\n", err)
		}
	}
}
