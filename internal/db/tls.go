package db

import (
	"crypto/tls"
	"crypto/x509"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"os"
	"strings"
)

func makeTLSConfig(host string, options *TLSOptions) (*tls.Config, error) {
	if options == nil {
		return nil, nil
	}

	insecure := options.InsecureSkipVerify
	switch strings.ToLower(strings.TrimSpace(options.Mode)) {
	case "off", "disabled", "disable", "false":
		return nil, nil
	case "", "required", "require", "verify-full":
	case "skip-verify":
		insecure = true
	default:
		return nil, msg.Errorf("Unsupported TLS mode %s", options.Mode)
	}

	config := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         options.ServerName,
		InsecureSkipVerify: insecure,
	}
	if config.ServerName == "" {
		config.ServerName = host
	}
	if options.CAFile != "" {
		pem, err := os.ReadFile(options.CAFile)
		if err != nil {
			return nil, msg.Errorf("Read TLS CA: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, msg.Errorf("The TLS CA file contains no valid certificate")
		}
		config.RootCAs = roots
	}
	return config, nil
}
