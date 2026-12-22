package security

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"os"

	"google.golang.org/grpc/credentials"
)

// ServerTLSConfig holds server TLS configuration.
type ServerTLSConfig struct {
	CertFile     string // Server certificate file
	KeyFile      string // Server private key file
	ClientCAFile string // CA certificate for verifying client certs; empty: clients need none
}

// ClientTLSConfig holds client TLS configuration.
type ClientTLSConfig struct {
	CertFile           string // Client certificate file; empty: present none
	KeyFile            string // Client private key file
	CAFile             string // CA certificate for verifying server cert
	InsecureSkipVerify bool   // Skip server certificate verification (dev only)
}

// LoadServerTLS loads TLS credentials for the gRPC server.
// With a client CA it requires and verifies client certificates (mTLS).
func LoadServerTLS(cfg *ServerTLSConfig) (credentials.TransportCredentials, error) {
	// Load server certificate and key
	serverCert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("load server certificate: %w", err)
	}

	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		MinVersion:   tls.VersionTLS13,
	}
	if cfg.ClientCAFile == "" {
		return credentials.NewTLS(tlsConfig), nil
	}

	// Load CA certificate for client verification
	caCert, err := os.ReadFile(cfg.ClientCAFile)
	if err != nil {
		return nil, fmt.Errorf("read client CA certificate: %w", err)
	}

	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caCert) {
		return nil, fmt.Errorf("failed to add client CA certificate")
	}

	tlsConfig.ClientAuth = tls.RequireAndVerifyClientCert
	tlsConfig.ClientCAs = caPool

	return credentials.NewTLS(tlsConfig), nil
}

// LoadClientTLS loads TLS credentials for the gRPC client.
// Verifies server certificate and presents the client certificate, if there is one, for mTLS.
func LoadClientTLS(cfg *ClientTLSConfig) (credentials.TransportCredentials, error) {
	if cfg.InsecureSkipVerify {
		log.Printf("WARNING: TLS InsecureSkipVerify enabled - server certificate validation disabled. Use only for development!")
	}

	tlsConfig := &tls.Config{
		InsecureSkipVerify: cfg.InsecureSkipVerify,
		MinVersion:         tls.VersionTLS13,
	}

	// Load client certificate and key
	if cfg.CertFile != "" {
		clientCert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{clientCert}
	}

	// Load CA certificate for server verification (unless skipping)
	if !cfg.InsecureSkipVerify {
		caCert, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate: %w", err)
		}

		caPool := x509.NewCertPool()
		if !caPool.AppendCertsFromPEM(caCert) {
			return nil, fmt.Errorf("failed to add CA certificate")
		}
		tlsConfig.RootCAs = caPool
	}

	return credentials.NewTLS(tlsConfig), nil
}
