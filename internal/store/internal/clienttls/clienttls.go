// Package clienttls completes the TLS settings for connections to Valkey and to object
// storage with what the operator has configured.
package clienttls

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"os"
)

// Options are all optional. The configuration has checked that they fit together.
type Options struct {
	CAFile     string // trusted besides the authorities of the system
	CertFile   string // identifies the client, together with KeyFile
	KeyFile    string
	ServerName string // in the certificate of the server, if it is not the host name
}

// Apply reads the files once. A changed file has no effect before the next start.
func (o Options) Apply(settings *tls.Config) error {
	settings.MinVersion = max(settings.MinVersion, tls.VersionTLS12)
	settings.ServerName = cmp.Or(o.ServerName, settings.ServerName)
	if o.CAFile != "" {
		certificates, err := read(o.CAFile)
		if err != nil {
			return fmt.Errorf("ca_file: %w", err)
		}
		authorities, err := x509.SystemCertPool()
		if err != nil {
			authorities = x509.NewCertPool()
		}
		if !authorities.AppendCertsFromPEM(certificates) {
			return fmt.Errorf("ca_file: %s contains no certificate", o.CAFile)
		}
		settings.RootCAs = authorities
	}
	if o.CertFile != "" || o.KeyFile != "" {
		certificate, err := read(o.CertFile)
		if err != nil {
			return fmt.Errorf("client certificate: %w", err)
		}
		key, err := read(o.KeyFile)
		if err != nil {
			return fmt.Errorf("key of the client certificate: %w", err)
		}
		pair, err := tls.X509KeyPair(certificate, key)
		if err != nil {
			return fmt.Errorf("client certificate %s: %w", o.CertFile, err)
		}
		settings.Certificates = []tls.Certificate{pair}
	}
	return nil
}

const maxFileBytes = 4 << 20

// read refuses devices, pipes and files of a size that no certificate has, so a wrong path
// cannot block the start or fill the memory.
func read(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	file, err := os.Open(path) //nolint:gosec // the operator names the file
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxFileBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxFileBytes)
	}
	return content, nil
}
