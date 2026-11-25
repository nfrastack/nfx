// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

// interactive container console: nfx console [--login]

package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nfrastack/nfx/internal/termui"
)

func init() {
	register("console", "interactive container console (status, services, logs, support)", "", runConsole)
}

const consoleActiveEnv = "NFX_CONSOLE_ACTIVE"

func runConsole(args []string) int {
	fs := flag.NewFlagSet("console", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	login := fs.Bool("login", false, "launch only from an interactive TTY shell when the console gate is on")
	noColor := fs.Bool("no-color", false, "disable colours")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "console: unexpected arguments")
		return 2
	}

	tty := termui.IsTTY(os.Stdin) && termui.IsTTY(os.Stdout)
	if *login {
		if !tty || !consoleEnabled() || os.Getenv(consoleActiveEnv) != "" {
			return 0
		}
		return runConsoleUI(*noColor)
	}
	if !consoleEnabled() {
		fmt.Fprintln(os.Stderr, "console: disabled (CONTAINER_ENABLE_CONSOLE=false at container start)")
		return 1
	}
	if !tty {
		fmt.Fprintln(os.Stderr, "console: interactive terminal required (try: docker exec -it <container> nfx console)")
		return 1
	}
	return runConsoleUI(*noColor)
}

func runConsoleUI(noColorFlag bool) int {
	os.Setenv(consoleActiveEnv, "1")
	w, h := termui.Size(os.Stdout.Fd())
	noColor := noColorFlag || strings.ToUpper(os.Getenv("CONTAINER_COLORIZE_OUTPUT")) == "FALSE" || os.Getenv("NO_COLOR") != ""

	restore, err := termui.MakeRaw(os.Stdin.Fd())
	if err != nil {
		fmt.Fprintf(os.Stderr, "console: %v\n", err)
		return 1
	}
	termui.EnterAlt(os.Stdout)
	cleanup := func() {
		termui.ExitAlt(os.Stdout)
		restore()
	}
	defer cleanup()

	m := newConsoleModel(realConsoleData{}, noColor)
	m.width, m.height = w, h

	keys := make(chan termui.Key, 16)
	go func() {
		r := bufio.NewReader(os.Stdin)
		for {
			k := termui.ReadKey(r)
			keys <- k
			if k.Type == termui.KeyEOF {
				return
			}
		}
	}()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	render := func() {
		nw, nh := termui.Size(os.Stdout.Fd())
		m.width, m.height = nw, nh
		termui.Render(os.Stdout, nw, nh, noColor, m.renderLines())
	}
	render()
	for {
		select {
		case <-winch:
			render()
		case <-sigs:
			return 0
		case <-ticker.C:
			if m.view == viewLogs && m.logFollow {
				m.loadLogs()
				render()
			}
		case k := <-keys:
			if k.Type == termui.KeyEOF {
				return 0
			}
			if m.handleKey(k) {
				return 0
			}
			render()
		}
	}
}
