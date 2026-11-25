// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"os"
	"strings"
	"time"
)

func init() {
	register("smtp", "send mail: smtp send", "", runSmtp)
}

func runSmtp(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "smtp: usage: nfx smtp send [flags]")
		return 2
	}
	if args[0] == "send" {
		args = args[1:]
	} else if !strings.HasPrefix(args[0], "-") {
		fmt.Fprintf(os.Stderr, "smtp: unknown subcommand %q (try: send)\n", args[0])
		return 2
	}
	return runSmtpSend(args)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

var smtpConfPath = "/etc/nfx/smtp.conf"

func runSmtpSend(args []string) int {
	fs := flag.NewFlagSet("smtp send", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.String("host", "", "SMTP relay host")
	fs.String("port", "", "SMTP relay port")
	fs.Bool("tls", false, "use direct TLS (usually port 465)")
	fs.Bool("starttls", true, "upgrade with STARTTLS when offered")
	fs.String("user", "", "SMTP auth username")
	fs.String("pass", "", "SMTP auth password")
	fs.String("f", "", "envelope sender (default: From: header)")
	fs.String("conf", "", "config file (default /etc/nfx/smtp.conf)")
	readTos := fs.Bool("t", false, "read recipients from To/Cc/Bcc headers")
	timeout := fs.Duration("timeout", 30*time.Second, "dial and per-command timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	confPath := smtpConfPath
	if set["conf"] {
		confPath = fs.Lookup("conf").Value.String()
	} else if v := os.Getenv("SMTP_CONF"); v != "" {
		confPath = v
	}
	conf := readSendmailConf(confPath)
	resolve := func(name, env, confKey, def string) string {
		if set[name] {
			return fs.Lookup(name).Value.String()
		}
		if v := os.Getenv(env); v != "" {
			return v
		}
		if v, ok := conf[confKey]; ok && v != "" {
			return v
		}
		return def
	}
	resolveBool := func(name, env, confKey string, def bool) bool {
		if set[name] {
			return fs.Lookup(name).Value.String() == "true"
		}
		if v := os.Getenv(env); v != "" {
			return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
		}
		if v, ok := conf[confKey]; ok && v != "" {
			return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
		}
		return def
	}
	hostV := resolve("host", "SMTP_HOST", "host", "localhost")
	portV := resolve("port", "SMTP_PORT", "port", "25")
	tlsV := resolveBool("tls", "SMTP_TLS", "tls", false)
	starttlsV := resolveBool("starttls", "SMTP_STARTTLS", "starttls", true)
	userV := resolve("user", "SMTP_USER", "user", "")
	passV := resolve("pass", "SMTP_PASS", "pass", "")
	fromFlag := resolve("f", "SMTP_FROM", "from", "")
	to := fs.Args()
	body, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sendmail: %v\n", err)
		return 1
	}
	from := fromFlag
	if from == "" {
		from = headerAddr(string(body), "from:")
	}
	if from == "" {
		fmt.Fprintln(os.Stderr, "sendmail: no sender (use -f or a From: header)")
		return 2
	}
	if *readTos {
		to = append(to, headerAddrs(string(body))...)
	}
	if len(to) == 0 {
		fmt.Fprintln(os.Stderr, "sendmail: no recipients (use -t or list addresses)")
		return 2
	}
	addr := net.JoinHostPort(hostV, portV)
	if err := sendMail(addr, tlsV, starttlsV, userV, passV, from, to, body, *timeout); err != nil {
		fmt.Fprintf(os.Stderr, "sendmail: %v\n", err)
		return 1
	}
	fmt.Printf("sendmail: accepted for %d recipient(s)\n", len(to))
	return 0
}

func readSendmailConf(path string) map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		out[strings.ToLower(f[0])] = strings.Join(f[1:], " ")
	}
	return out
}

func headerAddr(msg, key string) string {
	for _, line := range strings.Split(msg, "\n") {
		if line == "" || line == "\r" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), key) {
			v := strings.TrimSpace(line[len(key):])
			v = strings.Trim(v, "\r")
			if i := strings.LastIndex(v, "<"); i >= 0 {
				if j := strings.Index(v[i:], ">"); j >= 0 {
					return v[i+1 : i+j]
				}
			}
			if f := strings.Fields(v); len(f) > 0 {
				return strings.Trim(f[0], ",;")
			}
		}
	}
	return ""
}

func headerAddrs(msg string) []string {
	var out []string
	for _, key := range []string{"to:", "cc:", "bcc:"} {
		for _, line := range strings.Split(msg, "\n") {
			if line == "" || line == "\r" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), key) {
				v := strings.TrimSpace(line[len(key):])
				for _, a := range strings.Split(v, ",") {
					a = strings.TrimSpace(strings.Trim(a, "\r"))
					if i := strings.LastIndex(a, "<"); i >= 0 {
						if j := strings.Index(a[i:], ">"); j >= 0 {
							a = a[i+1 : i+j]
						}
					} else if f := strings.Fields(a); len(f) > 0 {
						a = f[0]
					}
					if strings.Contains(a, "@") {
						out = append(out, a)
					}
				}
			}
		}
	}
	return out
}

func sendMail(addr string, directTLS, wantSTARTTLS bool, username, password, from string, to []string, body []byte, timeout time.Duration) error {
	dialer := &net.Dialer{Timeout: timeout}
	var conn net.Conn
	var err error
	if directTLS {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: tlsServerName(addr)})
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	host, _, _ := net.SplitHostPort(addr)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if !directTLS && wantSTARTTLS {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
				return fmt.Errorf("starttls: %w", err)
			}
		}
	}
	if username != "" {
		auth := smtp.PlainAuth("", username, password, host)
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("auth: %w", err)
		}
	}
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("mail from: %w", err)
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt); err != nil {
			return fmt.Errorf("rcpt %s: %w", rcpt, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("data: %w", err)
	}
	if _, err := w.Write(body); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func tlsServerName(addr string) string {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return h
}
