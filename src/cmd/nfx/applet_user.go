// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

func init() {
	register("user", "local users: add, exists, show, list, del", "", runUser)
	register("group", "local groups: add, exists, list, del, member", "", runGroup)
}

func runUser(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "user: add|exists|show|list|del")
		return 2
	}
	switch args[0] {
	case "add":
		return runUserEnsure(args[1:])
	case "exists":
		return runUserExists(args[1:])
	case "show":
		return runUserShow(args[1:])
	case "list":
		return runUserList(args[1:])
	case "del":
		return runUserDel(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "user: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runGroup(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "group: add|exists|list|del|member")
		return 2
	}
	switch args[0] {
	case "add":
		return runUserGroup(args[1:])
	case "exists":
		return runGroupExists(args[1:])
	case "list":
		return runGroupList(args[1:])
	case "del":
		return runGroupDel(args[1:])
	case "member":
		return runGroupMember(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "group: unknown subcommand %q\n", args[0])
		return 2
	}
}

func sysPath(p string) string {
	if root := os.Getenv("NFX_SYSROOT"); root != "" {
		return filepath.Join(root, p)
	}
	return p
}

func lookupUser(name string) bool {
	if os.Getenv("NFX_SYSROOT") != "" {
		passwd, err := readPasswd()
		if err != nil {
			return false
		}
		_, ok := passwd[name]
		return ok
	}
	_, err := user.Lookup(name)
	return err == nil
}

func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func readPasswd() (map[string][]string, error) {
	out := map[string][]string{}
	f, err := os.Open(sysPath("/etc/passwd"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < 7 {
			continue
		}
		out[parts[0]] = parts
	}
	return out, sc.Err()
}

func readGroup() (map[string][]string, error) {
	out := map[string][]string{}
	f, err := os.Open(sysPath("/etc/group"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < 4 {
			continue
		}
		out[parts[0]] = parts
	}
	return out, sc.Err()
}

func usedIDs(passwd map[string][]string, groups map[string][]string) (map[int]bool, map[int]bool) {
	uids, gids := map[int]bool{}, map[int]bool{}
	for _, p := range passwd {
		if n, err := strconv.Atoi(p[2]); err == nil {
			uids[n] = true
		}
		if n, err := strconv.Atoi(p[3]); err == nil {
			gids[n] = true
		}
	}
	for _, g := range groups {
		if n, err := strconv.Atoi(g[2]); err == nil {
			gids[n] = true
		}
	}
	return uids, gids
}

func nextFree(used map[int]bool, lo, hi int) (int, error) {
	for i := lo; i <= hi; i++ {
		if !used[i] {
			return i, nil
		}
	}
	return 0, fmt.Errorf("no free id in %d-%d", lo, hi)
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintln(f, line)
	return err
}

func ensureGroupLocked(name string, wantGID int, gids map[int]bool) (int, error) {
	groups, err := readGroup()
	if err != nil {
		return 0, err
	}
	if g, ok := groups[name]; ok {
		n, _ := strconv.Atoi(g[2])
		return n, nil
	}
	gid := wantGID
	if gid < 0 {
		var err error
		gid, err = nextFree(gids, 1000, 60000)
		if err != nil {
			return 0, err
		}
	} else if gids[gid] {
		return 0, fmt.Errorf("gid %d already in use", gid)
	}
	if err := appendLine(sysPath("/etc/group"), fmt.Sprintf("%s:x:%d:", name, gid)); err != nil {
		return 0, err
	}
	if _, err := readGroup(); err != nil {
		return 0, err
	}
	shadow, err := os.OpenFile(sysPath("/etc/gshadow"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0640)
	if err == nil {
		fmt.Fprintf(shadow, "%s:!::\n", name)
		shadow.Close()
	}
	return gid, nil
}

func runUserEnsure(args []string) int {
	fs := flag.NewFlagSet("user add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	uidFlag := fs.Int("uid", -1, "fixed uid (default: next free >= 1000)")
	gidFlag := fs.Int("gid", -1, "fixed gid for primary group")
	group := fs.String("group", "", "primary group (default: same as user)")
	groups := fs.String("groups", "", "supplementary groups (comma separated - created if missing)")
	home := fs.String("home", "", "home directory (default: no change / /nonexistent for new)")
	shell := fs.String("shell", "/sbin/nologin", "login shell for new users (default: no login)")
	system := fs.Bool("system", false, "allocate ids from system range")
	noHome := fs.Bool("no-home", false, "do not create home directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pos := fs.Args()
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "user add [--uid N] [--gid N] [--group g] [--groups a,b] [--home dir] [--shell sh] [--system] <name>")
		return 2
	}
	name := pos[0]
	if strings.ContainsAny(name, ":/ \t\n") {
		fmt.Fprintf(os.Stderr, "user: invalid name %q\n", name)
		return 2
	}
	if lookupUser(name) {
		if *groups != "" {
			addToGroups(name, strings.Split(*groups, ","))
		}
		if *uidFlag >= 0 || *gidFlag >= 0 {
			if err := remapUser(name, *uidFlag, *gidFlag); err != nil {
				fmt.Fprintf(os.Stderr, "user: %v\n", err)
				return 1
			}
			return 0
		}
		fmt.Printf("user: %s exists\n", name)
		return 0
	}
	lo := 1000
	if *system {
		lo = 100
	}
	hi := lo + 899
	if lo == 1000 {
		hi = 60000
	}
	lp, err := lockFile(sysPath("/etc/passwd.lock"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	defer func() {
		syscall.Flock(int(lp.Fd()), syscall.LOCK_UN)
		lp.Close()
	}()
	passwd, err := readPasswd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	groupsMap, err := readGroup()
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	uids, gids := usedIDs(passwd, groupsMap)
	uid := *uidFlag
	if uid < 0 {
		if uid, err = nextFree(uids, lo, hi); err != nil {
			fmt.Fprintf(os.Stderr, "user: %v\n", err)
			return 1
		}
	} else if uids[uid] {
		fmt.Fprintf(os.Stderr, "user: uid %d already in use\n", uid)
		return 1
	}
	primary := *group
	if primary == "" {
		primary = name
	}
	gid, err := ensureGroupLocked(primary, *gidFlag, gids)
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	homeDir := *home
	if homeDir == "" && !*noHome {
		homeDir = "/home/" + name
	}
	if homeDir == "" {
		homeDir = "/nonexistent"
	}
	shellPath := *shell
	if shellPath == "" {
		shellPath = "/sbin/nologin"
	}
	if err := appendLine(sysPath("/etc/passwd"), fmt.Sprintf("%s:x:%d:%d::%s:%s", name, uid, gid, homeDir, shellPath)); err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	shadow, err := os.OpenFile(sysPath("/etc/shadow"), os.O_APPEND|os.O_WRONLY, 0640)
	if err == nil {
		fmt.Fprintf(shadow, "%s:!:19000:0:99999:7:::\n", name)
		shadow.Close()
	}
	if *groups != "" {
		addToGroups(name, strings.Split(*groups, ","))
	}
	if homeDir != "/nonexistent" && homeDir != "/dev/null" && !*noHome {
		if err := os.MkdirAll(homeDir, 0755); err != nil {
			fmt.Fprintf(os.Stderr, "user: home: %v\n", err)
			return 1
		}
		_ = os.Chown(homeDir, uid, gid)
	}
	fmt.Printf("user: created %s (%d:%d)\n", name, uid, gid)
	return 0
}

func addToGroups(username string, groups []string) {
	gmap, err := readGroup()
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return
	}
	_, gids := usedIDs(map[string][]string{}, gmap)
	for _, g := range groups {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		entry, ok := gmap[g]
		if !ok {
			gid, err := nextFree(gids, 1000, 60000)
			if err != nil {
				fmt.Fprintf(os.Stderr, "user: %v\n", err)
				continue
			}
			gids[gid] = true
			entry = []string{g, "x", strconv.Itoa(gid), ""}
			gmap[g] = entry
		}
		members := []string{}
		if len(entry) > 3 && entry[3] != "" {
			members = strings.Split(entry[3], ",")
		}
		found := false
		for _, m := range members {
			if m == username {
				found = true
				break
			}
		}
		if !found {
			members = append(members, username)
			gmap[g] = []string{entry[0], entry[1], entry[2], strings.Join(members, ",")}
		}
	}
	rewriteGroup(gmap)
}

func rewriteGroup(gmap map[string][]string) {
	raw, err := os.ReadFile(sysPath("/etc/group"))
	if err != nil {
		return
	}
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			out = append(out, line)
			continue
		}
		name := strings.SplitN(line, ":", 2)[0]
		if e, ok := gmap[name]; ok {
			out = append(out, strings.Join(e, ":"))
			seen[name] = true
		} else {
			out = append(out, line)
		}
	}
	for name, e := range gmap {
		if !seen[name] {
			out = append(out, strings.Join(e, ":"))
		}
	}
	_ = os.WriteFile(sysPath("/etc/group.new"), []byte(strings.Join(out, "\n")), 0644)
	_ = os.Rename(sysPath("/etc/group.new"), sysPath("/etc/group"))
	_ = os.Chmod(sysPath("/etc/group"), 0644)
}

func runUserExists(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "user exists <name>")
		return 2
	}
	if !lookupUser(args[0]) {
		return 1
	}
	return 0
}

func remapGroupLocked(name string, wantGID int) (gid int, changed bool, err error) {
	gmap := mustReadGroup()
	entry, ok := gmap[name]
	if !ok {
		return 0, false, nil
	}
	cur, _ := strconv.Atoi(entry[2])
	if wantGID == cur {
		return cur, false, nil
	}
	_, gids := usedIDs(map[string][]string{}, gmap)
	if gids[wantGID] {
		return 0, false, fmt.Errorf("gid %d already in use", wantGID)
	}
	plp, err := lockFile(sysPath("/etc/passwd.lock"))
	if err != nil {
		return 0, false, err
	}
	defer func() {
		syscall.Flock(int(plp.Fd()), syscall.LOCK_UN)
		plp.Close()
	}()
	entry[2] = strconv.Itoa(wantGID)
	gmap[name] = entry
	rewriteGroup(gmap)
	passwd, err := readPasswd()
	if err != nil {
		return 0, false, err
	}
	for uname, pentry := range passwd {
		if len(pentry) > 3 && pentry[3] == strconv.Itoa(cur) {
			pentry[3] = strconv.Itoa(wantGID)
			rewritePasswd(uname, pentry)
		}
	}
	return wantGID, true, nil
}

func runUserGroup(args []string) int {
	fs := flag.NewFlagSet("group add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	gidFlag := fs.Int("gid", -1, "fixed gid")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "group add [--gid N] <name>")
		return 2
	}
	name := fs.Arg(0)
	lp, err := lockFile(sysPath("/etc/group.lock"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	defer func() {
		syscall.Flock(int(lp.Fd()), syscall.LOCK_UN)
		lp.Close()
	}()
	if *gidFlag >= 0 {
		if gid, changed, err := remapGroupLocked(name, *gidFlag); err != nil {
			fmt.Fprintf(os.Stderr, "user: %v\n", err)
			return 1
		} else if changed {
			logDebugf("[container] group %s (%d) ready\n", name, gid)
			return 0
		}
	}
	_, gids := usedIDs(map[string][]string{}, mustReadGroup())
	gid, err := ensureGroupLocked(name, *gidFlag, gids)
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	logDebugf("[container] group %s (%d) ready\n", name, gid)
	return 0
}

func mustReadGroup() map[string][]string {
	g, _ := readGroup()
	if g == nil {
		return map[string][]string{}
	}
	return g
}

func rewritePasswd(name string, fields []string) {
	raw, err := os.ReadFile(sysPath("/etc/passwd"))
	if err != nil {
		return
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			out = append(out, line)
			continue
		}
		if strings.SplitN(line, ":", 2)[0] == name {
			out = append(out, strings.Join(fields, ":"))
		} else {
			out = append(out, line)
		}
	}
	_ = os.WriteFile(sysPath("/etc/passwd.new"), []byte(strings.Join(out, "\n")), 0644)
	_ = os.Rename(sysPath("/etc/passwd.new"), sysPath("/etc/passwd"))
	_ = os.Chmod(sysPath("/etc/passwd"), 0644)
}

func remapUser(name string, uid, gid int) error {
	lp, err := lockFile(sysPath("/etc/passwd.lock"))
	if err != nil {
		return err
	}
	defer func() {
		syscall.Flock(int(lp.Fd()), syscall.LOCK_UN)
		lp.Close()
	}()
	passwd, err := readPasswd()
	if err != nil {
		return err
	}
	entry, ok := passwd[name]
	if !ok {
		return fmt.Errorf("unknown user %q", name)
	}
	curUID, _ := strconv.Atoi(entry[2])
	curGID, _ := strconv.Atoi(entry[3])
	if (uid < 0 || uid == curUID) && (gid < 0 || gid == curGID) {
		return nil
	}
	groupsMap, err := readGroup()
	if err != nil {
		return err
	}
	uids, gids := usedIDs(passwd, groupsMap)
	delete(uids, curUID)
	if uid >= 0 && uid != curUID {
		if uids[uid] {
			return fmt.Errorf("uid %d already in use", uid)
		}
		entry[2] = strconv.Itoa(uid)
	}
	if gid >= 0 && gid != curGID {
		if gids[gid] {
			return fmt.Errorf("gid %d already in use", gid)
		}
		entry[3] = strconv.Itoa(gid)
	}
	rewritePasswd(name, entry)
	fmt.Printf("user: %s remapped to %s:%s\n", name, entry[2], entry[3])
	return nil
}

func runUserUngroup(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "user ungroup <user> <group>")
		return 2
	}
	username, group := args[0], args[1]
	if strings.ContainsAny(username, ":/ \t\n") || strings.ContainsAny(group, ":/ \t\n") {
		fmt.Fprintf(os.Stderr, "user: invalid name %q %q\n", username, group)
		return 2
	}
	lp, err := lockFile(sysPath("/etc/group.lock"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	defer func() {
		syscall.Flock(int(lp.Fd()), syscall.LOCK_UN)
		lp.Close()
	}()
	gmap := mustReadGroup()
	entry, ok := gmap[group]
	if !ok {
		return 0
	}
	members := []string{}
	if len(entry) > 3 && entry[3] != "" {
		for _, m := range strings.Split(entry[3], ",") {
			if m != username && m != "" {
				members = append(members, m)
			}
		}
	}
	gmap[group] = []string{entry[0], entry[1], entry[2], strings.Join(members, ",")}
	rewriteGroup(gmap)
	fmt.Printf("ungroup: %s %s\n", username, group)
	return 0
}

var _ = filepath.Separator

func runUserShow(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "user show <name>")
		return 2
	}
	name := args[0]
	passwd, err := readPasswd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	entry, ok := passwd[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "user: unknown user %q\n", name)
		return 1
	}
	uid, gid, home, shell := "", "", "", ""
	if len(entry) > 2 {
		uid = entry[2]
	}
	if len(entry) > 3 {
		gid = entry[3]
	}
	if len(entry) > 5 {
		home = entry[5]
	}
	if len(entry) > 6 {
		shell = entry[6]
	}
	groups := []string{}
	for g, e := range mustReadGroup() {
		if len(e) > 2 && e[2] == gid {
			groups = append(groups, g+"(primary)")
			continue
		}
		if len(e) > 3 {
			for _, m := range strings.Split(e[3], ",") {
				if m == name {
					groups = append(groups, g)
					break
				}
			}
		}
	}
	sort.Strings(groups)
	fmt.Printf("user: %s\nuid: %s\ngid: %s\nhome: %s\nshell: %s\ngroups: %s\n",
		name, uid, gid, home, shell, strings.Join(groups, ","))
	return 0
}

func runUserList(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "user list")
		return 2
	}
	passwd, err := readPasswd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	names := make([]string, 0, len(passwd))
	for n := range passwd {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Println(n)
	}
	return 0
}

func runUserDel(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "user del <name>")
		return 2
	}
	name := args[0]
	if strings.ContainsAny(name, ":/ \t\n") {
		fmt.Fprintf(os.Stderr, "user: invalid name %q\n", name)
		return 2
	}
	lp, err := lockFile(sysPath("/etc/passwd.lock"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	defer func() {
		syscall.Flock(int(lp.Fd()), syscall.LOCK_UN)
		lp.Close()
	}()
	passwd, err := readPasswd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	if _, ok := passwd[name]; !ok {
		fmt.Fprintf(os.Stderr, "user: unknown user %q\n", name)
		return 1
	}
	raw, err := os.ReadFile(sysPath("/etc/passwd"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			out = append(out, line)
			continue
		}
		if strings.SplitN(line, ":", 2)[0] == name {
			continue
		}
		out = append(out, line)
	}
	if err := os.WriteFile(sysPath("/etc/passwd.new"), []byte(strings.Join(out, "\n")), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	if err := os.Rename(sysPath("/etc/passwd.new"), sysPath("/etc/passwd")); err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	_ = os.Chmod(sysPath("/etc/passwd"), 0644)
	lp2, err := lockFile(sysPath("/etc/group.lock"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "user: %v\n", err)
		return 1
	}
	defer func() {
		syscall.Flock(int(lp2.Fd()), syscall.LOCK_UN)
		lp2.Close()
	}()
	gmap := mustReadGroup()
	for g, e := range gmap {
		if len(e) > 3 && e[3] != "" {
			kept := []string{}
			for _, m := range strings.Split(e[3], ",") {
				if m != "" && m != name {
					kept = append(kept, m)
				}
			}
			e[3] = strings.Join(kept, ",")
			gmap[g] = e
		}
	}
	rewriteGroup(gmap)
	fmt.Printf("user: deleted %s\n", name)
	return 0
}

func runGroupExists(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "group exists <name>")
		return 2
	}
	if _, ok := mustReadGroup()[args[0]]; !ok {
		return 1
	}
	return 0
}

func runGroupList(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "group list")
		return 2
	}
	names := make([]string, 0)
	for n := range mustReadGroup() {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Println(n)
	}
	return 0
}

func runGroupDel(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "group del <name>")
		return 2
	}
	name := args[0]
	if strings.ContainsAny(name, ":/ \t\n") {
		fmt.Fprintf(os.Stderr, "group: invalid name %q\n", name)
		return 2
	}
	gmap := mustReadGroup()
	entry, ok := gmap[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "group: unknown group %q\n", name)
		return 1
	}
	gid := ""
	if len(entry) > 2 {
		gid = entry[2]
	}
	if passwd, err := readPasswd(); err == nil {
		for u, e := range passwd {
			if len(e) > 3 && e[3] != "" && e[3] == gid {
				fmt.Fprintf(os.Stderr, "group: %q is the primary group of user %q\n", name, u)
				return 1
			}
		}
	}
	lp, err := lockFile(sysPath("/etc/group.lock"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "group: %v\n", err)
		return 1
	}
	defer func() {
		syscall.Flock(int(lp.Fd()), syscall.LOCK_UN)
		lp.Close()
	}()
	raw, err := os.ReadFile(sysPath("/etc/group"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "group: %v\n", err)
		return 1
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			out = append(out, line)
			continue
		}
		if strings.SplitN(line, ":", 2)[0] == name {
			continue
		}
		out = append(out, line)
	}
	if err := os.WriteFile(sysPath("/etc/group.new"), []byte(strings.Join(out, "\n")), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "group: %v\n", err)
		return 1
	}
	if err := os.Rename(sysPath("/etc/group.new"), sysPath("/etc/group")); err != nil {
		fmt.Fprintf(os.Stderr, "group: %v\n", err)
		return 1
	}
	_ = os.Chmod(sysPath("/etc/group"), 0644)
	fmt.Printf("group: deleted %s\n", name)
	return 0
}

func runGroupMember(args []string) int {
	if len(args) != 3 {
		fmt.Fprintln(os.Stderr, "group member add|del <group> <user>")
		return 2
	}
	op, grp, usr := args[0], args[1], args[2]
	if !lookupUser(usr) {
		fmt.Fprintf(os.Stderr, "group member: unknown user %q\n", usr)
		return 1
	}
	if _, ok := mustReadGroup()[grp]; !ok {
		fmt.Fprintf(os.Stderr, "group member: unknown group %q\n", grp)
		return 1
	}
	switch op {
	case "add":
		addToGroups(usr, []string{grp})
		return 0
	case "del":
		return runUserUngroup([]string{usr, grp})
	default:
		fmt.Fprintf(os.Stderr, "group member: unknown op %q (add|del)\n", op)
		return 2
	}
}
