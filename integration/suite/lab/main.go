// Command lab prepares a disposable CHR for the acceptance suite.
//
//	lab bootstrap -api 127.0.0.1:PORT -dir DIR
//	lab install -api 127.0.0.1:PORT -dir DIR FILE.npk...
//	lab device-mode -api 127.0.0.1:PORT -dir DIR container
//	lab wait -api 127.0.0.1:PORT -dir DIR
//	lab dns-check -api 127.0.0.1:PORT -dir DIR DNS-ENDPOINT EXPECTED-IP
//	lab dns-drift -api 127.0.0.1:PORT -dir DIR
//
// bootstrap sets a random admin password, creates a CA and a server
// certificate for localhost, enables API-SSL with it and adds the accounts
// tf (api,read,write), tfkey (api,read,sensitive) and tfpolicy
// (api,read,write,policy). It writes ca.pem and the account passwords (admin,
// tf, tfkey, tfpolicy) to DIR with mode 0600 and prints no secret. Files are served to the CHR from 127.0.0.1, which QEMU user
// networking exposes to the guest as 10.0.2.2.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ros "github.com/go-routeros/routeros/v3"
)

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: lab bootstrap|install|device-mode|wait|dns-check|dns-drift -api ADDR -dir DIR"))
	}
	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	api := flags.String("api", "", "plain API address of the CHR")
	dir := flags.String("dir", "", "directory for the CA and passwords")
	_ = flags.Parse(os.Args[2:])
	switch os.Args[1] {
	case "dns-drift":
		fail(driftDNS(*api, *dir))
	case "dns-check":
		fail(checkDNS(*api, *dir, flags.Args()))
	case "bootstrap":
		fail(bootstrap(*api, *dir))
	case "install":
		fail(install(*api, *dir, flags.Args()))
	case "device-mode":
		fail(deviceMode(*api, *dir, flags.Args()))
	case "wait":
		client, err := dial(*api, *dir)
		if err == nil {
			_ = client.Close()
		}
		fail(err)
	default:
		fail(fmt.Errorf("unknown command %q", os.Args[1]))
	}
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "lab:", err)
		os.Exit(1)
	}
}

func secret(dir, name string) (string, error) {
	buffer := make([]byte, 18)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	value := strings.NewReplacer("+", "x", "/", "y").Replace(base64.StdEncoding.EncodeToString(buffer))
	return value, os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600)
}

func readSecret(dir, name string) string {
	value, _ := os.ReadFile(filepath.Join(dir, name))
	return strings.TrimSpace(string(value))
}

// dial logs in as admin, first with the stored password, then with the empty
// password of a fresh CHR, until the router answers or 5 minutes pass.
func dial(api, dir string) (*ros.Client, error) {
	deadline := time.Now().Add(5 * time.Minute)
	for {
		for _, password := range []string{readSecret(dir, "admin"), ""} {
			if client, err := ros.DialTimeout(api, "admin", password, 10*time.Second); err == nil {
				return client, nil
			}
		}
		if time.Now().After(deadline) {
			return nil, errors.New("the CHR API did not accept the admin login")
		}
		time.Sleep(3 * time.Second)
	}
}

func run(client *ros.Client, words ...string) ([]map[string]string, error) {
	reply, err := client.RunArgs(words)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", words[0], err)
	}
	rows := []map[string]string{}
	for _, row := range reply.Re {
		rows = append(rows, row.Map)
	}
	return rows, nil
}

// serve publishes files to the guest and returns their base URL.
func serve(files map[string][]byte) (string, func(), error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	mux := http.NewServeMux()
	for name, contents := range files {
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(contents) })
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	port := listener.Addr().(*net.TCPAddr).Port
	return fmt.Sprintf("http://10.0.2.2:%d/", port), func() { _ = server.Close() }, nil
}

func certificates(dir string) (certificate, key []byte, err error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "routeros-suite-ca"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &serverKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		return nil, nil, err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), caPEM, 0o600); err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

func bootstrap(api, dir string) error {
	client, err := dial(api, dir)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	admin, err := secret(dir, "admin")
	if err != nil {
		return err
	}
	if _, err := run(client, "/user/set", "=numbers=admin", "=password="+admin); err != nil {
		return err
	}
	certificate, key, err := certificates(dir)
	if err != nil {
		return err
	}
	base, stop, err := serve(map[string][]byte{"suite.crt": certificate, "suite.key": key})
	if err != nil {
		return err
	}
	defer stop()
	for _, name := range []string{"suite.crt", "suite.key"} {
		if _, err := run(client, "/tool/fetch", "=url="+base+name, "=dst-path="+name); err != nil {
			return err
		}
		if _, err := run(client, "/certificate/import", "=file-name="+name, "=passphrase="); err != nil {
			return err
		}
	}
	rows, err := run(client, "/certificate/print", "=.proplist=name,private-key")
	if err != nil {
		return err
	}
	name := ""
	for _, row := range rows {
		if row["private-key"] == "true" {
			name = row["name"]
		}
	}
	if name == "" {
		return errors.New("the server certificate was imported without its key")
	}
	if _, err := run(client, "/ip/service/set", "=numbers=api-ssl", "=certificate="+name, "=disabled=no"); err != nil {
		return err
	}
	for _, account := range []struct{ name, policy string }{{"tf", "api,read,write"}, {"tfkey", "api,read,sensitive"}, {"tfpolicy", "api,read,write,policy"}} {
		password, err := secret(dir, account.name)
		if err != nil {
			return err
		}
		if _, err := run(client, "/user/group/add", "=name="+account.name, "=policy="+account.policy); err != nil {
			return err
		}
		if _, err := run(client, "/user/add", "=name="+account.name, "=group="+account.name, "=password="+password); err != nil {
			return err
		}
	}
	fmt.Println("lab: API-SSL and accounts ready")
	return nil
}

// install uploads packages and reboots so that RouterOS installs them.
func install(api, dir string, packages []string) error {
	files := map[string][]byte{}
	for _, file := range packages {
		contents, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		files[filepath.Base(file)] = contents
	}
	client, err := dial(api, dir)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	base, stop, err := serve(files)
	if err != nil {
		return err
	}
	defer stop()
	for name := range files {
		if _, err := run(client, "/tool/fetch", "=url="+base+name, "=dst-path="+name); err != nil {
			return err
		}
	}
	// The reboot closes the connection before RouterOS answers.
	_, _ = run(client, "/system/reboot")
	fmt.Println("lab: packages uploaded, rebooting")
	return nil
}

// deviceMode requests device-mode features. RouterOS applies the request
// after a cold restart of the CHR within the activation timeout.
func deviceMode(api, dir string, features []string) error {
	client, err := dial(api, dir)
	if err != nil {
		return err
	}
	words := []string{"/system/device-mode/update"}
	for _, feature := range features {
		words = append(words, "="+feature+"=yes")
	}
	// update waits for the confirmation, so send it without waiting for the reply.
	go func() { _, _ = client.RunArgs(words) }()
	time.Sleep(5 * time.Second)
	fmt.Println("lab: device-mode update requested; restart the CHR to confirm")
	return nil
}

// checkDNS queries the disposable CHR through its loopback UDP forward.
func checkDNS(api, dir string, args []string) error {
	client, err := dial(api, dir)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	rows, err := client.Run("/ip/dns/static/print", "=.proplist=.id,name,address,match-subdomain,disabled,regexp")
	if err != nil {
		return err
	}
	for _, row := range rows.Re {
		fmt.Println("   DNS static:", row.Map)
	}
	if len(args) != 2 {
		return errors.New("dns-check requires endpoint and expected IPv4 address")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", args[0])
	}}
	addresses, err := resolver.LookupHost(ctx, "child.ordering.test")
	if err != nil {
		return err
	}
	if !slices.Contains(addresses, args[1]) {
		return fmt.Errorf("DNS returned %v, want %s", addresses, args[1])
	}
	fmt.Println("   DNS answer:", args[1])
	return nil
}

// driftDNS is an external writer restricted to the disposable DNS fixture.
func driftDNS(api, dir string) error {
	client, err := dial(api, dir)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	rows, err := client.Run("/ip/dns/static/print", "=.proplist=.id,name,regexp")
	if err != nil {
		return err
	}
	var child, sentinel string
	for _, row := range rows.Re {
		if row.Map["regexp"] == "^child[.]ordering[.]test$" {
			child = row.Map[".id"]
		}
		if row.Map["name"] == "sentinel.ordering.test" {
			sentinel = row.Map[".id"]
		}
	}
	if child == "" || sentinel == "" {
		return errors.New("disposable DNS fixture not found")
	}
	if _, err := client.Run("/ip/dns/static/move", "=numbers="+child, "=destination="+sentinel); err != nil {
		return err
	}
	if _, err := client.Run("/ip/dns/static/set", "=.id="+child, "=regexp=^child[.]ordering[.]test$"); err != nil {
		return err
	}
	_, err = client.Run("/ip/dns/cache/flush")
	return err
}
