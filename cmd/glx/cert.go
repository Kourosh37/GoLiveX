package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type certificateSpec struct {
	Domain, Cert string
	Key          string `yaml:"key,omitempty"`
	CA           string `yaml:"ca,omitempty"`
	Chain        string `yaml:"chain,omitempty"`
	PasswordEnv  string `yaml:"password_env,omitempty"`
}
type certStatus struct {
	Domain, Sum string
	Expires     int64
}
type certPayload struct {
	certStatus
	Slot, Chain, Key, CA, Expected string
}

func (s certificateSpec) slot() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(s.Domain))))
}
func (c config) validateTLS() error {
	if !slices.Contains([]string{"auto", "internal", "off", "manual"}, c.Proxy.HTTPS) {
		return errors.New("proxy.https: choose auto, internal, off or manual")
	}
	if (c.Proxy.HTTPS == "manual") != (len(c.Proxy.Certificates) > 0) {
		return errors.New("configure certificates only with manual HTTPS")
	}
	seen := map[string]bool{}
	for _, s := range c.Proxy.Certificates {
		name := strings.TrimPrefix(s.Domain, "*.")
		if !hostname(name) || !strings.Contains(name, ".") || seen[s.slot()] || s.Cert == "" {
			return errors.New("invalid or duplicate certificate domain or missing certificate")
		}
		seen[s.slot()] = true
		if !s.bundle() && filepath.Clean(s.Key) == filepath.Clean(s.Cert) {
			return errors.New("use separate cert and key paths")
		}
		if s.bundle() {
			if s.Key != "" || s.PasswordEnv != "" && !envName.MatchString(s.PasswordEnv) {
				return errors.New("PKCS#12 needs a bundle and optional password_env")
			}
		} else if !slices.Contains([]string{".key", ".pem"}, strings.ToLower(filepath.Ext(s.Key))) {
			return errors.New("private key must use .key or .pem")
		}
		for _, p := range []string{s.Key, s.Cert, s.Chain, s.CA} {
			if p != "" && !filepath.IsLocal(p) {
				return errors.New("use workspace-relative certificate paths")
			}
		}
	}
	return nil
}
func (s certificateSpec) bundle() bool {
	return slices.Contains([]string{".pfx", ".p12"}, strings.ToLower(filepath.Ext(s.Cert)))
}
func (c config) certFor(name string) (certificateSpec, bool) {
	for _, s := range c.Proxy.Certificates {
		if strings.EqualFold(name, s.Domain) {
			return s, true
		}
	}
	_, base, ok := strings.Cut(name, ".")
	if ok {
		for _, s := range c.Proxy.Certificates {
			if strings.EqualFold("*."+base, s.Domain) {
				return s, true
			}
		}
	}
	return certificateSpec{}, false
}
func readTLS(ctx context.Context, dir, name string, private bool) ([]byte, error) {
	if name == "" {
		return nil, nil
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	st, e := root.Lstat(name)
	if e != nil {
		return nil, e
	}
	if !st.Mode().IsRegular() || st.Size() > 2<<20 {
		return nil, errors.New("expected regular certificate input up to 2 MiB")
	}
	if private {
		if runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
			return nil, errors.New("restrict the private key or bundle to mode 0600")
		}
		if e = checkEnvIgnored(ctx, dir, name); e != nil {
			return nil, errors.New("untrack the private key and exclude it from Git")
		}
	}
	return root.ReadFile(name)
}
func pemCertificates(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if der, e := x509.ParseCertificate(b); e == nil {
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der.Raw}), nil
	}
	var data []byte
	for len(b) > 0 {
		block, rest := pem.Decode(b)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return nil, errors.New("expected only certificates in the chain")
		}
		data = append(data, pem.EncodeToMemory(block)...)
		b = rest
	}
	if len(data) == 0 {
		return nil, errors.New("expected PEM or DER certificate")
	}
	return data, nil
}
func (s certificateSpec) load(ctx context.Context, file string) (*certPayload, error) {
	dir := filepath.Dir(file)
	chain, e := readTLS(ctx, dir, s.Cert, s.bundle())
	if e != nil {
		return nil, e
	}
	key, e := readTLS(ctx, dir, s.Key, true)
	if e != nil {
		return nil, e
	}
	if s.bundle() {
		password := os.Getenv(s.PasswordEnv)
		if s.PasswordEnv != "" && password == "" {
			return nil, errors.New("set the configured bundle password environment variable")
		}
		cmd := exec.CommandContext(ctx, "openssl", "pkcs12", "-nodes", "-passin", "env:GLX_P12_PASSWORD")
		cmd.Env = append(os.Environ(), "GLX_P12_PASSWORD="+password)
		cmd.Stdin = bytes.NewReader(chain)
		raw, err := cmd.Output()
		if err != nil {
			return nil, errors.New("cannot decode PKCS#12. Check OpenSSL and password_env")
		}
		chain = nil
		for {
			block, rest := pem.Decode(raw)
			if block == nil {
				break
			}
			raw = rest
			if block.Type == "CERTIFICATE" {
				chain = append(chain, pem.EncodeToMemory(block)...)
			} else if strings.HasSuffix(block.Type, "PRIVATE KEY") {
				if key != nil {
					return nil, errors.New("ambiguous bundle")
				}
				key = pem.EncodeToMemory(block)
			}
		}
	}
	chain, e = pemCertificates(chain)
	if e != nil {
		return nil, e
	}
	extra, e := readTLS(ctx, dir, s.Chain, false)
	if e != nil {
		return nil, e
	}
	extra, e = pemCertificates(extra)
	if e != nil {
		return nil, e
	}
	chain = append(chain, extra...)
	pair, e := tls.X509KeyPair(chain, key)
	if e != nil {
		return nil, errors.New("invalid certificate chain or mismatched private key")
	}
	normalized, e := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if e != nil {
		return nil, errors.New("unsupported private key")
	}
	key = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: normalized})
	ca, e := readTLS(ctx, dir, s.CA, false)
	if e != nil {
		return nil, e
	}
	ca, e = pemCertificates(ca)
	if e != nil {
		return nil, e
	}
	opts := x509.VerifyOptions{DNSName: strings.ToLower(s.Domain), Intermediates: x509.NewCertPool()}
	if len(ca) > 0 {
		opts.Roots = x509.NewCertPool()
		if !opts.Roots.AppendCertsFromPEM(ca) {
			return nil, errors.New("invalid trust root")
		}
	}
	for _, b := range pair.Certificate[1:] {
		cert, err := x509.ParseCertificate(b)
		if err != nil {
			return nil, errors.New("invalid intermediate")
		}
		opts.Intermediates.AddCert(cert)
	}
	leaf := pair.Leaf
	if leaf == nil {
		leaf, e = x509.ParseCertificate(pair.Certificate[0])
		if e != nil {
			return nil, e
		}
	}
	if strings.HasPrefix(s.Domain, "*.") {
		opts.DNSName = "glx-check." + s.Domain[2:]
		if !slices.ContainsFunc(leaf.DNSNames, func(n string) bool { return strings.EqualFold(n, s.Domain) }) {
			return nil, errors.New("missing wildcard SAN")
		}
	}
	if _, e = leaf.Verify(opts); e != nil {
		return nil, fmt.Errorf("certificate verification for %s: %w", s.Domain, e)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(append(slices.Clone(chain), ca...)))
	return &certPayload{certStatus: certStatus{s.Domain, sum, leaf.NotAfter.Unix()}, Slot: s.slot(), Chain: string(chain), Key: string(key), CA: string(ca)}, nil
}

func certSummary(v certStatus) string {
	days := time.Until(time.Unix(v.Expires, 0)).Hours() / 24
	status := "valid"
	switch {
	case days <= 0:
		status = "EXPIRED"
	case days < 7:
		status = "CRITICAL"
	case days < 30:
		status = "WARNING"
	}
	return fmt.Sprintf("%s · %s · expires %s (%.1f days)", v.Domain, status, time.Unix(v.Expires, 0).UTC().Format(time.DateOnly), days)
}
func remoteCerts(ctx context.Context, s connection) (map[string]certStatus, error) {
	st, e := s.call(ctx, "cert-status", rollout{}, nil)
	if e != nil {
		return nil, e
	}
	delta := time.Since(time.Unix(st.Clock, 0))
	if delta > 5*time.Minute || delta < -5*time.Minute {
		return nil, errors.New("server clock differs by more than five minutes")
	}
	return st.Certs, nil
}
func planCerts(ctx context.Context, c config, file string, s connection, jobs []*job) ([]*certPayload, error) {
	var pending []*certPayload
	if c.Proxy.HTTPS != "manual" {
		return nil, nil
	}
	var remote map[string]certStatus
	seen := map[string]bool{}
	for _, j := range jobs {
		for _, route := range j.req.Routes {
			if seen[route.Slot] {
				continue
			}
			seen[route.Slot] = true
			spec, _ := c.certFor(route.Domain)
			cert, e := spec.load(ctx, file)
			if e != nil {
				return nil, e
			}
			if remote == nil {
				remote, e = remoteCerts(ctx, s)
				if e != nil {
					return nil, e
				}
			}
			current := remote[route.Slot]
			fmt.Fprintln(os.Stderr, "  TLS", certSummary(cert.certStatus))
			if current.Sum == "" {
				fmt.Fprintln(os.Stderr, "  install missing certificate", spec.Domain)
				pending = append(pending, cert)
			} else if current.Sum != cert.Sum {
				return nil, fmt.Errorf("certificate differs. Review glx cert replace %s", spec.Domain)
			}
		}
	}
	return pending, nil
}

func scanCerts(out io.Writer, dir string) error {
	type entry struct {
		path, kind, key string
		leaf            *x509.Certificate
	}
	var entries []entry
	keys := map[string][]string{}
	budget := int64(32 << 20)
	e := filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if slices.Contains([]string{".git", "node_modules", "vendor", ".venv", "dist", ".golivex"}, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if !d.Type().IsRegular() || !slices.Contains([]string{".key", ".crt", ".pem", ".pfx", ".p12", ".cer", ".ca-bundle"}, ext) {
			return nil
		}
		item := entry{path: name, kind: "unrecognized or encrypted"}
		if ext == ".pfx" || ext == ".p12" {
			item.kind = "PKCS#12 · validate with configured password_env"
		} else if st, e := d.Info(); e == nil && st.Size() <= 2<<20 && st.Size() <= budget {
			budget -= st.Size()
			if b, e := os.ReadFile(name); e == nil {
				if block, _ := pem.Decode(b); block != nil {
					b = block.Bytes
				}
				if leaf, e := x509.ParseCertificate(b); e == nil {
					item.leaf = leaf
					item.kind = "certificate"
					item.key = fingerprint(leaf.RawSubjectPublicKeyInfo)
				} else {
					key, _ := x509.ParsePKCS8PrivateKey(b)
					if k, e := x509.ParsePKCS1PrivateKey(b); e == nil {
						key = k
					}
					if k, e := x509.ParseECPrivateKey(b); e == nil {
						key = k
					}
					if signer, ok := key.(crypto.Signer); ok {
						if pub, e := x509.MarshalPKIXPublicKey(signer.Public()); e == nil {
							item.kind = "private key"
							id := fingerprint(pub)
							keys[id] = append(keys[id], name)
						}
						if runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
							item.kind += " · restrict to 0600"
						}
					}
				}
			}
		} else {
			item.kind = "skipped · size limit"
		}
		entries = append(entries, item)
		return nil
	})
	if e != nil {
		return e
	}
	for _, v := range entries {
		fmt.Fprintf(out, "%q · %s", v.path, v.kind)
		if leaf := v.leaf; leaf != nil {
			fmt.Fprintf(out, " · SAN %q · issuer %q · expires %s · matching keys %q", leaf.DNSNames, leaf.Issuer.CommonName, leaf.NotAfter.Format(time.DateOnly), keys[v.key])
		}
		fmt.Fprintln(out)
	}
	return nil
}
func certCommand(ctx context.Context, file *string) *cobra.Command {
	parent := command("cert", "Manage Caddy certificates", "cert validate", nil)
	for _, action := range []string{"scan", "list", "info", "validate", "install", "replace", "sync", "rollback", "status", "issue", "renew"} {
		var dry, yes, remote, local bool
		var dns, email, credentials string
		cmd := command(action+" [domain]", action+" certificates", "cert "+action, nil)
		cmd.Args = cobra.MaximumNArgs(1)
		change := slices.Contains([]string{"install", "replace", "sync", "rollback"}, action)
		if change && action != "sync" || action == "info" {
			cmd.Args = cobra.ExactArgs(1)
		}
		if change {
			cmd.Flags().BoolVar(&dry, "dry-run", false, "Preview without changing files")
			cmd.Flags().BoolVar(&yes, "yes", false, "Approve displayed certificate changes")
		}
		if action == "status" || action == "list" {
			cmd.Flags().BoolVar(&remote, "remote", false, "Read protected server inventory")
		}
		if action == "issue" || action == "renew" {
			cmd.Args = cobra.ExactArgs(1)
			cmd.Flags().BoolVar(&local, "local", false, "Use local Certbot DNS-01")
			cmd.Flags().StringVar(&dns, "dns", "manual", "Certbot DNS authenticator")
			cmd.Flags().StringVar(&credentials, "credentials", "", "Git-ignored workspace-relative DNS plugin credential file")
			cmd.Flags().StringVar(&email, "email", "", "Registration email")
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			if action == "scan" {
				dir := filepath.Dir(*file)
				if len(args) > 0 {
					dir = args[0]
				}
				return scanCerts(out, dir)
			}
			c, e := load(*file)
			if e != nil {
				return e
			}
			if c.Proxy.HTTPS != "manual" {
				return errors.New("configure proxy.https: manual and certificates")
			}
			specs := c.Proxy.Certificates
			if len(args) > 0 {
				sp, ok := c.certFor(args[0])
				if !ok {
					return errors.New("unknown certificate domain")
				}
				specs = []certificateSpec{sp}
			}
			if action == "issue" || action == "renew" {
				if !local {
					return errors.New("specify --local for DNS issuance")
				}
				return localACME(ctx, *file, specs[0], dns, email, credentials, action == "renew")
			}
			var s connection
			var inventory map[string]certStatus
			if change || remote {
				s, e = connect(c, *file)
				if e != nil {
					return e
				}
				inventory, e = remoteCerts(ctx, s)
				if e != nil {
					return e
				}
				if remote {
					for _, k := range slices.Sorted(maps.Keys(inventory)) {
						fmt.Fprintln(out, certSummary(inventory[k]))
					}
					return nil
				}
			}
			var changes []*certPayload
			for _, sp := range specs {
				current := inventory[sp.slot()]
				cert := &certPayload{certStatus: certStatus{Domain: sp.Domain}, Slot: sp.slot()}
				if action != "rollback" {
					cert, e = sp.load(ctx, *file)
					if e != nil {
						return fmt.Errorf("%s: %w", sp.Domain, e)
					}
					fmt.Fprintln(out, certSummary(cert.certStatus))
					if action == "info" || action == "validate" {
						block, _ := pem.Decode([]byte(cert.Chain))
						leaf, err := x509.ParseCertificate(block.Bytes)
						if err != nil {
							return err
						}
						fmt.Fprintf(out, "  verified key and chain · issuer %q · SAN %q · fingerprint %x\n", leaf.Issuer.CommonName, leaf.DNSNames, sha256.Sum256(leaf.Raw))
					}
					if !change || current.Sum == cert.Sum {
						continue
					}
					if action == "install" && current.Sum != "" {
						return errors.New("already installed. Use cert replace")
					}
				} else if current.Sum == "" {
					return errors.New("no installed certificate")
				}
				cert.Expected = current.Sum
				fmt.Fprintln(out, action, sp.Domain, "on", c.Server.Host)
				changes = append(changes, cert)
			}
			if len(changes) == 0 || dry {
				return nil
			}
			if !yes {
				if e = prompts(cmd).approve(ctx, "Apply certificate changes and reload Caddy?"); e != nil {
					return e
				}
			}
			for _, cert := range changes {
				if _, e = s.call(ctx, "cert-"+action, rollout{Cert: cert}, nil); e != nil {
					return e
				}
			}
			return nil
		}
		parent.AddCommand(cmd)
	}
	return parent
}

// Certbot owns renewal state. Export only a verified pair for explicit sync.
func localACME(ctx context.Context, file string, sp certificateSpec, dns, email, credentials string, renew bool) error {
	if sp.bundle() || sp.Chain != "" || !label.MatchString(dns) {
		return errors.New("use fullchain PEM and a key with a valid Certbot authenticator")
	}
	base, e := filepath.Abs(filepath.Dir(file))
	if e != nil {
		return e
	}
	state := filepath.Join(base, ".golivex", "acme")
	name := sp.slot()
	args := []string{"certonly", "--config-dir", state, "--work-dir", filepath.Join(state, "work"), "--logs-dir", filepath.Join(state, "logs"), "--preferred-challenges", "dns", "--cert-name", name, "-d", sp.Domain}
	if dns == "manual" {
		args = append(args, "--manual")
	} else {
		args = append(args, "--authenticator", "dns-"+dns)
	}
	if credentials != "" {
		if dns == "manual" || dns == "route53" || !filepath.IsLocal(credentials) || !strings.HasPrefix(filepath.ToSlash(filepath.Clean(credentials)), ".golivex/") {
			return errors.New("use a supported DNS plugin and a path under .golivex/")
		}
		if _, err := readTLS(ctx, base, credentials, true); err != nil {
			return err
		}
		args = append(args, "--dns-"+dns+"-credentials", filepath.Join(base, credentials))
	}
	if email != "" {
		args = append(args, "--email", email)
	}
	if renew {
		args = append(args, "--keep-until-expiring")
	}
	for _, p := range []string{sp.Cert, sp.Key} {
		if !filepath.IsLocal(p) {
			return errors.New("unsafe destination")
		}
		dst := filepath.Join(base, p)
		if _, err := os.Lstat(dst); err == nil && !renew {
			return errors.New("destination exists. Review before renewal")
		}
	}
	if e = checkEnvIgnored(ctx, base, sp.Key); e != nil {
		return e
	}
	if e = checkEnvIgnored(ctx, base, ".golivex/acme"); e != nil {
		return e
	}
	cmd := exec.CommandContext(ctx, "certbot", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if e = cmd.Run(); e != nil {
		return fmt.Errorf("local Certbot DNS-01: %w", e)
	}
	root, e := os.OpenRoot(base)
	if e != nil {
		return e
	}
	defer root.Close()
	for _, p := range []string{sp.Cert, sp.Key} {
		if e = root.MkdirAll(filepath.Dir(p), 0700); e != nil {
			return e
		}
	}
	tmp, e := os.MkdirTemp(state, ".glx-acme-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	test := sp
	test.Cert = filepath.Join(".golivex", "acme", filepath.Base(tmp), "chain.pem")
	test.Key = filepath.Join(".golivex", "acme", filepath.Base(tmp), "private.key")
	for k, dst := range map[string]string{"fullchain.pem": test.Cert, "privkey.pem": test.Key} {
		b, err := root.ReadFile(filepath.Join(".golivex", "acme", "live", name, k))
		if err != nil {
			return err
		}
		if err = root.WriteFile(dst, b, 0600); err != nil {
			return err
		}
	}
	if _, e = test.load(ctx, file); e != nil {
		return e
	}
	if filepath.Clean(sp.Key) == filepath.Clean(sp.Cert) {
		return errors.New("use separate cert and key paths")
	}
	if st, e := root.Lstat(sp.Cert); e == nil && !st.Mode().IsRegular() {
		return errors.New("unexpected certificate destination")
	}
	if e = root.Rename(test.Key, sp.Key); e != nil {
		return e
	}
	if e = root.Rename(test.Cert, sp.Cert); e != nil {
		return e
	}
	_, e = sp.load(ctx, file)
	return e
}
