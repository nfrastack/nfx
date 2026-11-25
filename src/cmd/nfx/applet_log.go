// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// console and file logger + rotate

package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"
)

func init() {
	register("log", "log tools: levels, listen, ship, rotate, view", "", runLog)
}

var logRanks = map[string]int{
	"trace": -1, "debug": 0, "notice": 1, "info": 2, "warn": 3, "warning": 3, "error": 4,
}

func logRank(level string) (int, bool) {
	r, ok := logRanks[strings.ToLower(level)]
	return r, ok
}

func logThreshold(env, def string) int {
	v := strings.TrimSpace(os.Getenv(env))
	if v == "" {
		v = def
	}
	if r, ok := logRank(v); ok {
		return r
	}
	return 1
}

func runLogView(args []string) int {
	fs := flag.NewFlagSet("log view", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o pagerOpts
	pagerFlags(fs, &o)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(os.Stderr, "log view: usage: nfx log view [SERVICE|PATH]")
		return 2
	}
	path := consoleLogPath()
	if fs.NArg() == 1 {
		arg := fs.Arg(0)
		if _, err := os.Stat(arg); err == nil || strings.Contains(arg, "/") {
			path = arg
		} else if p, ok := resolvedServiceLogs()[arg]; ok && p != "" {
			path = p
		} else if _, ok := resolvedServiceLogs()[arg]; ok {
			fmt.Fprintf(os.Stderr, "log view: service %q has no log file (console/none type)\n", arg)
			return 1
		} else {
			fmt.Fprintf(os.Stderr, "log view: no such service or file %q\n", arg)
			return 1
		}
	}
	if _, err := os.Stat(path); err != nil {
		fmt.Fprintf(os.Stderr, "log view: %s: %v\n", path, err)
		return 1
	}
	return runPagerFile(path, o)
}

func runLog(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "log: error|warn|notice|info|debug|trace|listen|ship|rotate|view")
		return 2
	}
	switch verb := strings.ToLower(args[0]); verb {
	case "listen":
		return runLogListen(args[1:])
	case "ship":
		return runShip(args[1:])
	case "rotate":
		return runRotate(args[1:])
	case "view":
		return runLogView(args[1:])
	case "error", "warn", "warning", "notice", "info", "debug", "trace":
		level := verb
		rank, ok := logRank(level)
		if !ok {
			fmt.Fprintf(os.Stderr, "log: unknown level %q\n", args[0])
			return 2
		}
		display := strings.ToUpper(level)
		if display == "WARNING" {
			display = "WARN"
		}
		return runLogLevel(display, rank, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "log: unknown command %q\n", args[0])
		return 2
	}
}

type logOpts struct {
	consoleLevel, fileLevel, file, service string
	noConsole, noColor                     bool
}

func parseLogFlags(prog string, args []string) (logOpts, []string, int) {
	var o logOpts
	fs := flag.NewFlagSet(prog, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&o.consoleLevel, "console-level", "", "min level for stdout (default $CONTAINER_LOG_LEVEL or notice)")
	fs.StringVar(&o.fileLevel, "file-level", "", "min level for file (default $CONTAINER_LOG_FILE_LEVEL or debug)")
	fs.StringVar(&o.file, "file", "", "append here too (default $CONTAINER_LOG_FILE_PATH/$CONTAINER_LOG_FILE_NAME)")
	fs.StringVar(&o.service, "service", "", "service tag (default $SERVICE_NAME)")
	fs.BoolVar(&o.noConsole, "no-console", false, "file only")
	fs.BoolVar(&o.noColor, "no-color", false, "never colorize (default: colorize tty)")
	if err := fs.Parse(args); err != nil {
		return o, nil, 2
	}
	return o, fs.Args(), 0
}

func runLogLevel(display string, rank int, args []string) int {
	o, pos, code := parseLogFlags("log "+strings.ToLower(display), args)
	if code != 0 {
		return code
	}
	var msg string
	if len(pos) > 0 {
		msg = strings.Join(pos, " ")
	} else {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "log: %v\n", err)
			return 1
		}
		msg = strings.TrimRight(string(raw), "\n")
	}
	for _, line := range strings.Split(msg, "\n") {
		emitLogLine(display, rank, o.service, line, o.consoleLevel, o.fileLevel, o.file, o.noConsole, o.noColor)
	}
	return 0
}

func runLogListen(args []string) int {
	var o logOpts
	var defLevel string
	fs := flag.NewFlagSet("log listen", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&o.consoleLevel, "console-level", "", "min level for stdout (default $CONTAINER_LOG_LEVEL or notice)")
	fs.StringVar(&o.fileLevel, "file-level", "", "min level for file (default $CONTAINER_LOG_FILE_LEVEL or debug)")
	fs.StringVar(&o.file, "file", "", "append here too (default $CONTAINER_LOG_FILE_PATH/$CONTAINER_LOG_FILE_NAME)")
	fs.StringVar(&o.service, "service", "", "service tag (default $SERVICE_NAME)")
	fs.BoolVar(&o.noConsole, "no-console", false, "file only")
	fs.BoolVar(&o.noColor, "no-color", false, "never colorize (default: colorize unless CONTAINER_COLORIZE_OUTPUT=FALSE)")
	fs.StringVar(&defLevel, "default-level", "info", "level for lines without a LEVEL: prefix")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "log listen [--default-level L] [--console-level L] [--file-level L] [--file F] [--service S] <fifo>")
		return 2
	}
	return runLogDaemon(pos[0], defLevel, o.consoleLevel, o.fileLevel, o.file, o.service, o.noConsole, o.noColor)
}

func emitLogLine(display string, rank int, service, line, consoleLevel, fileLevel, file string, noConsole, noColor bool) {
	svc := service
	if svc == "" {
		svc = os.Getenv("SERVICE_NAME")
	}
	ts := time.Now().UTC().Format("2006-01-02 15:04:05")
	tag := display
	if svc != "" {
		tag = fmt.Sprintf("%s [%s]", display, svc)
	}
	consoleMin := 1
	if consoleLevel != "" {
		if r, ok := logRank(consoleLevel); ok {
			consoleMin = r
		}
	} else if r, ok := logRank(strings.TrimSpace(os.Getenv("CONTAINER_LOG_LEVEL"))); ok {
		consoleMin = r
	}
	if consoleMin > 4 {
		consoleMin = 4
	}
	if !noConsole && rank >= consoleMin {
		out := fmt.Sprintf("%s [%s] %s", ts, tag, line)
		if !noColor && os.Getenv("CONTAINER_COLORIZE_OUTPUT") != "FALSE" && isTerminal(os.Stdout) {
			out = fmt.Sprintf("%s %s%s%s %s", ts, logColor(display), tag, "\033[0m", line)
		}
		fmt.Println(out)
	}
	fileMin := 0
	if fileLevel != "" {
		if r, ok := logRank(fileLevel); ok {
			fileMin = r
		}
	} else if v := strings.TrimSpace(os.Getenv("CONTAINER_LOG_FILE_LEVEL")); v != "" {
		if r, ok := logRank(v); ok {
			fileMin = r
		}
	}
	path := file
	if path == "" {
		dir := os.Getenv("CONTAINER_LOG_FILE_PATH")
		name := os.Getenv("CONTAINER_LOG_FILE_NAME")
		if dir != "" && name != "" {
			path = strings.TrimRight(dir, "/") + "/" + name
		}
	}
	if path != "" && rank >= fileMin {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			fmt.Fprintf(os.Stderr, "log: %s: %v\n", path, err)
			return
		}
		fmt.Fprintf(f, "%s [%s] %s\n", ts, tag, line)
		f.Close()
	}
}

func logColor(display string) string {
	switch display {
	case "DEBUG":
		return "\033[35m"
	case "NOTICE":
		return "\033[33m"
	case "INFO":
		return "\033[32m"
	case "WARN":
		return "\033[33m"
	case "ERROR":
		return "\033[31m"
	}
	return ""
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	if err != nil {
		return false
	}
	return (st.Mode() & os.ModeCharDevice) != 0
}

var logLineRe = regexp.MustCompile("(?i)^(debug|notice|info|warn|warning|error)\\s*:\\s?(.*)")

func runLogDaemon(fifo, defLevel, consoleLevel, fileLevel, file, service string, noConsole, noColor bool) int {
	if err := syscall.Mkfifo(fifo, 0600); err != nil && !os.IsExist(err) {
		fmt.Fprintf(os.Stderr, "log: %v\n", err)
		return 1
	}
	f, err := os.OpenFile(fifo, os.O_RDWR, 0600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "log: %v\n", err)
		return 1
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		level, msg := defLevel, line
		if m := logLineRe.FindStringSubmatch(line); m != nil {
			level, msg = m[1], m[2]
		}
		rank, ok := logRank(level)
		if !ok {
			rank, _ = logRank(defLevel)
		}
		display := strings.ToUpper(level)
		if display == "WARNING" {
			display = "WARN"
		}
		emitLogLine(display, rank, service, msg, consoleLevel, fileLevel, file, noConsole, noColor)
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "log: %v\n", err)
		return 1
	}
	return 0
}
