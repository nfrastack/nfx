// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

func init() {
	register("watch", "watch files and run a command on change", "", runWatch)
}

func runWatch(args []string) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	once := fs.Bool("once", false, "exit after the first event batch")
	debounce := fs.Duration("debounce", 500*time.Millisecond, "debounce bursts within this window")
	recursive := fs.Bool("r", false, "watch directories recursively")
	events := fs.String("events", "write,create,remove,rename", "comma separated events to act on")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	sep := -1
	for i, a := range rest {
		if a == "--" {
			sep = i
			break
		}
	}
	var paths, cmd []string
	if sep >= 0 {
		paths, cmd = rest[:sep], rest[sep+1:]
	} else {
		paths = rest
	}
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, "watch [--once] [--debounce 500ms] [-r] [--events write,create,remove,rename] <path...> [-- <cmd> [args...]]")
		return 2
	}
	want := map[fsnotify.Op]bool{}
	for _, e := range strings.Split(strings.ToLower(*events), ",") {
		switch strings.TrimSpace(e) {
		case "write", "modify":
			want[fsnotify.Write] = true
		case "create":
			want[fsnotify.Create] = true
		case "remove", "delete":
			want[fsnotify.Remove] = true
		case "rename", "move":
			want[fsnotify.Rename] = true
		case "chmod":
			want[fsnotify.Chmod] = true
		}
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		logErrorf("watch: %v\n", err)
		return 1
	}
	defer w.Close()
	addPath := func(p string) {
		st, err := os.Stat(p)
		if err != nil {
			logWarnf("watch: %s: %v\n", p, err)
			return
		}
		if st.IsDir() && *recursive {
			_ = filepath.WalkDir(p, func(q string, d os.DirEntry, err error) error {
				if err != nil || !d.IsDir() {
					return nil
				}
				if err := w.Add(q); err != nil {
					logWarnf("watch: %s: %v\n", q, err)
				}
				return nil
			})
			return
		}
		if err := w.Add(p); err != nil {
			logWarnf("watch: %s: %v\n", p, err)
		}
	}
	for _, p := range paths {
		addPath(p)
	}
	if len(w.WatchList()) == 0 {
		logErrorf("watch: nothing to watch\n")
		return 1
	}
	var pending []fsnotify.Event
	var timer *time.Timer
	var timerC <-chan time.Time
	fire := func() {
		if len(cmd) == 0 {
			for _, e := range pending {
				fmt.Printf("%s %s\n", e.Op, e.Name)
			}
		} else {
			c := exec.Command(cmd[0], cmd[1:]...)
			c.Stdout, c.Stderr = os.Stdout, os.Stderr
			var names, ops []string
			for _, e := range pending {
				names = append(names, e.Name)
				ops = append(ops, e.Op.String())
			}
			c.Env = append(os.Environ(),
				"NFX_WATCH_FILE="+pending[0].Name,
				"NFX_WATCH_EVENT="+pending[0].Op.String(),
				"NFX_WATCH_FILES="+strings.Join(names, " "),
				"NFX_WATCH_EVENTS="+strings.Join(ops, " "),
			)
			if err := c.Run(); err != nil {
				logNoticef("watch: command: %v\n", err)
			}
		}
		pending = nil
	}
	for {
		select {
		case ev, ok := <-w.Events:
			if !ok {
				return 0
			}
			matched := false
			for op := range want {
				if ev.Op&op != 0 {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			if *recursive && ev.Op&fsnotify.Create != 0 {
				if st, err := os.Stat(ev.Name); err == nil && st.IsDir() {
					_ = w.Add(ev.Name)
				}
			}
			pending = append(pending, ev)
			if timer != nil {
				timer.Stop()
			}
			timer = time.NewTimer(*debounce)
			timerC = timer.C
		case err, ok := <-w.Errors:
			if !ok {
				return 0
			}
			logWarnf("watch: %v\n", err)
		case <-timerC:
			timerC = nil
			fire()
			if *once {
				return 0
			}
		}
	}
}
