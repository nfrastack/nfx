// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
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
		fmt.Fprintln(os.Stderr, "  mysql:  wait mysql host port [user pass] (native handshake)")
		fmt.Fprintln(os.Stderr, "  pgsql:  wait pgsql host port [user] (native startup handshake)")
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
		if len(pos) < 3 || len(pos) > 5 {
			fmt.Fprintln(os.Stderr, "wait mysql <host> <port> [user pass]")
			return 2
		}
		if _, err := strconv.Atoi(pos[2]); err != nil {
			fmt.Fprintf(os.Stderr, "wait: bad port %q\n", pos[2])
			return 2
		}
		host, port := pos[1], pos[2]
		desc = fmt.Sprintf("mysql %s:%s", host, port)
		check = func() bool {
			return mysqlReady(net.JoinHostPort(host, port))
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
		host, port := pos[1], pos[2]
		user := ""
		if len(pos) == 4 {
			user = pos[3]
		}
		desc = fmt.Sprintf("pgsql %s:%s", host, port)
		check = func() bool {
			return pgReady(net.JoinHostPort(host, port), user)
		}
	default:
		fmt.Fprintf(os.Stderr, "wait: unknown target %q (want tcp|http|file|dir|socket|mysql|pgsql)\n", pos[0])
		return 2
	}
	noDeadline := *timeout <= 0
	start := time.Now()
	deadline := start.Add(*timeout)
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
	noted := false
	lastNote := start
	event := func(format string, a ...any) {
		line := fmt.Sprintf("%s wait: %s", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, a...))
		fmt.Fprintln(os.Stderr, line)
		if logFH != nil {
			fmt.Fprintln(logFH, line)
		}
	}
	noteWait := func() {
		elapsed := time.Since(start)
		if elapsed < 2*time.Second {
			return
		}
		if noted && time.Since(lastNote) < 10*time.Second {
			return
		}
		logNoticef("Waiting for %s (%s elapsed, %d attempts)\n", desc, elapsed.Round(time.Second), attempts)
		lastNote = time.Now()
		noted = true
	}
	succeed := func() int {
		elapsed := time.Since(start)
		if noted {
			logNoticef("%s ready after %s (%d attempts)\n", desc, elapsed.Round(time.Second), attempts)
		} else {
			logDebugf("%s ready (attempt %d, %s)\n", desc, attempts, elapsed.Round(time.Millisecond))
		}
		if logFH != nil {
			msg := fmt.Sprintf("%s ready (attempt %d)", desc, attempts)
			fmt.Fprintln(logFH, time.Now().UTC().Format(time.RFC3339)+" wait: "+msg)
		}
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
		if consecutive == 0 {
			noteWait()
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

// pgReady reports whether a PostgreSQL postmaster is accepting connections,
// using a native startup handshake (no pg_isready binary needed). The server
// answers an Authentication request ('R') once it accepts connections; while
// starting up or in recovery it replies FATAL 57P03. Any other definitive
// error (unknown role/database) also proves the postmaster is answering.
func pgReady(addr, user string) bool {
	if user == "" {
		user = "postgres"
	}
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))

	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, int32(196608)) // protocol 3.0
	body.WriteString("user\x00" + user + "\x00")
	body.WriteString("database\x00" + user + "\x00\x00")
	var msg bytes.Buffer
	_ = binary.Write(&msg, binary.BigEndian, int32(body.Len()+4))
	msg.Write(body.Bytes())
	if _, err := c.Write(msg.Bytes()); err != nil {
		return false
	}
	var head [5]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return false
	}
	rest := make([]byte, max(0, int(binary.BigEndian.Uint32(head[1:]))-4))
	if len(rest) > 0 {
		if _, err := io.ReadFull(c, rest); err != nil {
			return false
		}
	}
	if head[0] == 'E' {
		return !bytes.Contains(rest, []byte("57P03"))
	}
	return head[0] == 'R'
}

// mysqlReady reports whether a MySQL/MariaDB server is accepting connections.
// The server greeting (protocol 10 handshake packet, or an ERR packet) is
// sent immediately on connect, before authentication, so no client binary or
// credentials are needed: any well-formed first packet = ready.
func mysqlReady(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return false
	}
	length := int(head[0]) | int(head[1])<<8 | int(head[2])<<16
	if length == 0 || length > 1<<20 {
		return false
	}
	var first [1]byte
	if _, err := io.ReadFull(c, first[:]); err != nil {
		return false
	}
	return first[0] == 0x0a || first[0] == 0xff
}
