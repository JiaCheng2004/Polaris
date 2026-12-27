package clienttls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// authority issues certificates into files of a directory.
type authority struct {
	t         *testing.T
	directory string
	issuer    *x509.Certificate
	key       *ecdsa.PrivateKey
}

func newAuthority(t *testing.T) *authority {
	a := &authority{t: t, directory: t.TempDir()}
	a.issue("ca", &x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
	return a
}

// issue writes NAME.pem and NAME.key. The first certificate signs itself and all others.
func (a *authority) issue(name string, template *x509.Certificate) {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	template.SerialNumber, template.Subject = big.NewInt(time.Now().UnixNano()), pkix.Name{CommonName: name}
	template.NotBefore, template.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	if a.issuer == nil {
		a.issuer, a.key = template, key
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, a.issuer, &key.PublicKey, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	encodedKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		a.t.Fatal(err)
	}
	a.write(name+".pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}))
	a.write(name+".key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey}))
}

func (a *authority) write(name string, content []byte) {
	a.t.Helper()
	if err := os.WriteFile(a.path(name), content, 0o600); err != nil {
		a.t.Fatal(err)
	}
}

func (a *authority) path(name string) string { return filepath.Join(a.directory, name) }

// The server is known under a name of its own, and serves only clients with a certificate.
func TestApply(t *testing.T) {
	a := newAuthority(t)
	a.issue("server", &x509.Certificate{DNSNames: []string{"storage.internal"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	a.issue("client", &x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	identity, err := tls.LoadX509KeyPair(a.path("server.pem"), a.path("server.key"))
	if err != nil {
		t.Fatal(err)
	}
	clients := x509.NewCertPool()
	ca, err := os.ReadFile(a.path("ca.pem"))
	if err != nil || !clients.AppendCertsFromPEM(ca) {
		t.Fatal("the certificate of the authority is not usable", err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.TLS.PeerCertificates[0].Subject.CommonName)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{identity}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients}
	server.StartTLS()
	defer server.Close()

	complete := Options{CAFile: a.path("ca.pem"), CertFile: a.path("client.pem"), KeyFile: a.path("client.key"), ServerName: "storage.internal"}
	for name, test := range map[string]struct {
		change func(*Options)
		want   string // part of the error, or empty
	}{
		"complete":              {func(*Options) {}, ""},
		"unknown authority":     {func(o *Options) { o.CAFile = "" }, "certificate"},
		"other name":            {func(o *Options) { o.ServerName = "" }, "certificate"},
		"no client certificate": {func(o *Options) { o.CertFile, o.KeyFile = "", "" }, "certificate required"},
	} {
		t.Run(name, func(t *testing.T) {
			options := complete
			test.change(&options)
			settings := &tls.Config{}
			if err := options.Apply(settings); err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Transport: &http.Transport{TLSClientConfig: settings, DisableKeepAlives: true}}
			response, err := client.Get(server.URL)
			if test.want != "" {
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("error = %v, want %q", err, test.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if body, err := io.ReadAll(response.Body); err != nil || string(body) != "client" {
				t.Fatalf("the server saw %q, %v", body, err)
			}
		})
	}
}

func TestApplyKeepsWhatIsNotConfigured(t *testing.T) {
	settings := &tls.Config{MinVersion: tls.VersionTLS10, ServerName: "from-the-address"}
	if err := (Options{}).Apply(settings); err != nil {
		t.Fatal(err)
	}
	if settings.MinVersion != tls.VersionTLS12 || settings.ServerName != "from-the-address" || settings.RootCAs != nil || settings.Certificates != nil {
		t.Fatalf("settings = %+v", settings)
	}
	settings.MinVersion = tls.VersionTLS13
	if err := (Options{ServerName: "configured"}).Apply(settings); err != nil {
		t.Fatal(err)
	}
	if settings.MinVersion != tls.VersionTLS13 || settings.ServerName != "configured" {
		t.Fatalf("settings = %+v", settings)
	}
}

func TestApplyRefusesUnusableFiles(t *testing.T) {
	a := newAuthority(t)
	a.issue("client", &x509.Certificate{})
	a.write("text", []byte("not a certificate"))
	a.write("large", make([]byte, maxFileBytes+1))
	socket, err := net.Listen("unix", filepath.Join("/tmp", "polaris-"+rand.Text()[:8]))
	if err != nil {
		t.Skip("this system has no sockets in the file system")
	}
	defer func() { _ = socket.Close() }()
	for name, test := range map[string]struct {
		options Options
		want    string
	}{
		"missing":               {Options{CAFile: a.path("missing")}, "ca_file"},
		"directory":             {Options{CAFile: a.directory}, "is not a regular file"},
		"socket":                {Options{CAFile: socket.Addr().String()}, "is not a regular file"},
		"too large":             {Options{CAFile: a.path("large")}, "is larger than"},
		"no certificate":        {Options{CAFile: a.path("text")}, "contains no certificate"},
		"missing certificate":   {Options{CertFile: a.path("missing"), KeyFile: a.path("client.key")}, "client certificate"},
		"missing key":           {Options{CertFile: a.path("client.pem"), KeyFile: a.path("missing")}, "key of the client certificate"},
		"certificate only":      {Options{CertFile: a.path("client.pem")}, "key of the client certificate"},
		"key of something else": {Options{CertFile: a.path("client.pem"), KeyFile: a.path("ca.key")}, "does not match"},
	} {
		if err := test.options.Apply(&tls.Config{}); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error = %v, want %q", name, err, test.want)
		}
	}
}
