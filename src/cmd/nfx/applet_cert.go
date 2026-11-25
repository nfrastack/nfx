// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !nfx_runtime

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func init() {
	register("cert", "certs: ca, check, issue, selfsigned", "", runCert)
}

func runCert(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "cert: selfsigned|check")
		return 2
	}
	switch args[0] {
	case "selfsigned":
		return runCertSelfSigned(args[1:])
	case "ca":
		return runCertCA(args[1:])
	case "issue":
		return runCertIssue(args[1:])
	case "check":
		return runCertCheck(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "cert: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runCertSelfSigned(args []string) int {
	fs := flag.NewFlagSet("cert selfsigned", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	cn := fs.String("cn", "", "common name (required)")
	sans := fs.String("san", "", "comma list: dns:name, ip:1.2.3.4 (default: dns:$CN)")
	days := fs.Int("days", 365, "validity in days")
	outDir := fs.String("out-dir", ".", "write cert.pem and key.pem here")
	org := fs.String("org", "nfrastack", "organization")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *cn == "" {
		fmt.Fprintln(os.Stderr, "cert selfsigned --cn <name> [--san dns:a,ip:b] [--days 365] [--out-dir .]")
		return 2
	}
	sanList := []string{}
	if *sans != "" {
		sanList = strings.Split(*sans, ",")
	} else {
		sanList = []string{"dns:" + *cn}
	}
	var dnsNames []string
	var ips []net.IP
	for _, s := range sanList {
		s = strings.TrimSpace(s)
		if v, ok := strings.CutPrefix(s, "dns:"); ok && v != "" {
			dnsNames = append(dnsNames, v)
		} else if v, ok := strings.CutPrefix(s, "ip:"); ok && v != "" {
			if ip := net.ParseIP(v); ip != nil {
				ips = append(ips, ip)
			} else {
				fmt.Fprintf(os.Stderr, "cert: bad ip %q\n", v)
				return 2
			}
		} else if s != "" {
			fmt.Fprintf(os.Stderr, "cert: bad san %q (want dns:name or ip:addr)\n", s)
			return 2
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	now := time.Now().UTC()
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: *cn, Organization: []string{*org}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Duration(*days) * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              dnsNames,
		IPAddresses:           ips,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(*outDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	certOut, err := os.OpenFile(filepath.Join(*outDir, "cert.pem"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	_ = pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	certOut.Close()
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	keyOut, err := os.OpenFile(filepath.Join(*outDir, "key.pem"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	_ = pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	keyOut.Close()
	fmt.Printf("cert: wrote %s/cert.pem + key.pem (cn=%s, %d days)\n", *outDir, *cn, *days)
	return 0
}

func runCertCheck(args []string) int {
	fs := flag.NewFlagSet("cert check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	warnDays := fs.Int("warn-days", 30, "exit 2 when expiring within this many days")
	caPath := fs.String("ca", "", "verify chain against this CA bundle")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "cert check [--warn-days 30] <cert.pem>")
		return 2
	}
	raw, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	var cert *x509.Certificate
	for {
		var b *pem.Block
		b, raw = pem.Decode(raw)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		if c, err := x509.ParseCertificate(b.Bytes); err == nil {
			cert = c
			break
		}
	}
	if cert == nil {
		fmt.Fprintln(os.Stderr, "cert: no parseable certificate found")
		return 1
	}
	now := time.Now().UTC()
	left := cert.NotAfter.Sub(now)
	if *caPath != "" {
		pool := x509.NewCertPool()
		caPEM, err := os.ReadFile(*caPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cert: %v\n", err)
			return 1
		}
		if !pool.AppendCertsFromPEM(caPEM) {
			fmt.Fprintln(os.Stderr, "cert: no CA certs found")
			return 1
		}
		usage := x509.ExtKeyUsageServerAuth
		if len(cert.ExtKeyUsage) == 1 && cert.ExtKeyUsage[0] == x509.ExtKeyUsageClientAuth {
			usage = x509.ExtKeyUsageClientAuth
		}
		if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
			fmt.Fprintf(os.Stderr, "cert: chain verify failed: %v\n", err)
			return 1
		}
		fmt.Println("chain: OK")
	}
	fmt.Printf("subject: %s\nissuer: %s\nnot-before: %s\nnot-after: %s\ndays-left: %d\n",
		cert.Subject.CommonName, cert.Issuer.CommonName,
		cert.NotBefore.UTC().Format(time.RFC3339), cert.NotAfter.UTC().Format(time.RFC3339),
		int(left.Hours()/24))
	if now.After(cert.NotAfter) {
		fmt.Fprintln(os.Stderr, "cert: EXPIRED")
		return 1
	}
	if left < time.Duration(*warnDays)*24*time.Hour {
		fmt.Fprintf(os.Stderr, "cert: expiring within %d days\n", *warnDays)
		return 2
	}
	return 0
}

func parseSANList(sans string) (dns []string, ips []net.IP, err error) {
	if sans == "" {
		return nil, nil, nil
	}
	for _, s := range strings.Split(sans, ",") {
		s = strings.TrimSpace(s)
		if v, ok := strings.CutPrefix(s, "dns:"); ok && v != "" {
			dns = append(dns, v)
		} else if v, ok := strings.CutPrefix(s, "ip:"); ok && v != "" {
			ip := net.ParseIP(v)
			if ip == nil {
				return nil, nil, fmt.Errorf("bad ip %q", v)
			}
			ips = append(ips, ip)
		} else if s != "" {
			return nil, nil, fmt.Errorf("bad san %q (want dns:name or ip:addr)", s)
		}
	}
	return dns, ips, nil
}

func runCertCA(args []string) int {
	fs := flag.NewFlagSet("cert ca", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	cn := fs.String("cn", "", "CA common name (required)")
	days := fs.Int("days", 3650, "validity in days")
	outDir := fs.String("out-dir", ".", "write ca.pem and ca-key.pem here")
	org := fs.String("org", "nfrastack", "organization")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *cn == "" {
		fmt.Fprintln(os.Stderr, "cert ca --cn <name> [--days 3650] [--out-dir .]")
		return 2
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	now := time.Now().UTC()
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: *cn, Organization: []string{*org}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Duration(*days) * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(*outDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	certOut, err := os.OpenFile(filepath.Join(*outDir, "ca.pem"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	_ = pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	certOut.Close()
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	keyOut, err := os.OpenFile(filepath.Join(*outDir, "ca-key.pem"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	_ = pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	keyOut.Close()
	fmt.Printf("cert: wrote %s/ca.pem + ca-key.pem (cn=%s, %d days)\n", *outDir, *cn, *days)
	return 0
}

func loadCertKey(dir, certName, keyName string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, certName))
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, keyName))
	if err != nil {
		return nil, nil, err
	}
	cb, _ := pem.Decode(certPEM)
	if cb == nil {
		return nil, nil, fmt.Errorf("no certificate in %s", certName)
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, nil, fmt.Errorf("no key in %s", keyName)
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

func runCertIssue(args []string) int {
	fs := flag.NewFlagSet("cert issue", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	caDir := fs.String("ca-dir", "", "CA directory with ca.pem + ca-key.pem (required)")
	cn := fs.String("cn", "", "common name (required)")
	kind := fs.String("kind", "server", "server or client")
	sans := fs.String("san", "", "comma list: dns:name, ip:1.2.3.4")
	days := fs.Int("days", 365, "validity in days")
	outDir := fs.String("out-dir", ".", "write cert.pem and key.pem here")
	org := fs.String("org", "nfrastack", "organization")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *caDir == "" || *cn == "" {
		fmt.Fprintln(os.Stderr, "cert issue --ca-dir <dir> --cn <name> [--kind server|client] [--san ...] [--days 365] [--out-dir .]")
		return 2
	}
	if *kind != "server" && *kind != "client" {
		fmt.Fprintf(os.Stderr, "cert: kind must be server or client\n")
		return 2
	}
	caCert, caKey, err := loadCertKey(*caDir, "ca.pem", "ca-key.pem")
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	if *sans == "" && *kind == "server" {
		*sans = "dns:" + *cn
	}
	dnsNames, ips, err := parseSANList(*sans)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 2
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	now := time.Now().UTC()
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: *cn, Organization: []string{*org}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Duration(*days) * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
		BasicConstraintsValid: true,
	}
	if *kind == "server" {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	} else {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(*outDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	certOut, err := os.OpenFile(filepath.Join(*outDir, "cert.pem"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	_ = pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	certOut.Close()
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	keyOut, err := os.OpenFile(filepath.Join(*outDir, "key.pem"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cert: %v\n", err)
		return 1
	}
	_ = pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	keyOut.Close()
	fmt.Printf("cert: issued %s cert for %s from %s\n", *kind, *cn, *caDir)
	return 0
}
