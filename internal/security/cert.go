package security

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// GenerateServerCert generates a server certificate signed by the CA.
// The certificate includes localhost and the provided hosts in the SAN.
func GenerateServerCert(caDir, name, outputDir string, validDays int, hosts []string) error {
	return generateCert(caDir, name, outputDir, validDays, hosts, true)
}

// GenerateAgentCert generates an agent certificate signed by the CA.
// The certificate includes the local hostname in the SAN.
func GenerateAgentCert(caDir, name, outputDir string, validDays int) error {
	hostname, _ := os.Hostname()
	hosts := []string{hostname}
	return generateCert(caDir, name, outputDir, validDays, hosts, false)
}

func generateCert(caDir, name, outputDir string, validDays int, hosts []string, isServer bool) error {
	if validDays <= 0 {
		validDays = DefaultCertValidDays
	}

	// Load CA
	caCert, caKey, err := LoadCA(caDir)
	if err != nil {
		return fmt.Errorf("load CA: %w", err)
	}

	// Generate key pair
	privateKey, err := rsa.GenerateKey(rand.Reader, KeySize)
	if err != nil {
		return fmt.Errorf("generate private key: %w", err)
	}

	// Create certificate template
	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return fmt.Errorf("generate serial number: %w", err)
	}

	template := &x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			Organization: []string{"BlazeLog"},
			CommonName:   name,
		},
		NotBefore: time.Now(),
		NotAfter:  time.Now().AddDate(0, 0, validDays),
		KeyUsage:  x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
	}

	// A certificate is of no use after its CA ends.
	if template.NotAfter.After(caCert.NotAfter) {
		template.NotAfter = caCert.NotAfter
	}
	if !template.NotAfter.After(template.NotBefore) {
		return fmt.Errorf("CA certificate expired on %s", caCert.NotAfter.Format(time.DateOnly))
	}

	// Set extended key usage based on cert type
	if isServer {
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		// Server certs always include localhost
		hosts = appendUnique(hosts, "localhost", "127.0.0.1", "::1")
	} else {
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}

	// Add SANs (Subject Alternative Names)
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, h)
		}
	}

	// Sign with CA
	certDER, err := x509.CreateCertificate(rand.Reader, template, caCert, &privateKey.PublicKey, caKey)
	if err != nil {
		return fmt.Errorf("create certificate: %w", err)
	}

	// Ensure output directory exists
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	keyDER := x509.MarshalPKCS1PrivateKey(privateKey)
	return writePair(caDir,
		filepath.Join(outputDir, name+".crt"), &pem.Block{Type: "CERTIFICATE", Bytes: certDER},
		filepath.Join(outputDir, name+".key"), &pem.Block{Type: "RSA PRIVATE KEY", Bytes: keyDER})
}

// writePair opens both files before emptying either, so a failure to open one
// leaves the old certificate and key together.
func writePair(caDir, certPath string, cert *pem.Block, keyPath string, key *pem.Block) (err error) {
	certFile, err := os.OpenFile(certPath, os.O_WRONLY|os.O_CREATE, 0644)
	if err != nil {
		return fmt.Errorf("create cert file: %w", err)
	}
	defer func() { err = errors.Join(err, certFile.Close()) }()
	keyFile, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return fmt.Errorf("create key file: %w", err)
	}
	defer func() { err = errors.Join(err, keyFile.Close()) }()

	files := []*os.File{certFile, keyFile}
	if err := keepCA(caDir, files...); err != nil {
		return err
	}
	for i, block := range []*pem.Block{cert, key} {
		if err := files[i].Truncate(0); err != nil {
			return fmt.Errorf("empty %s: %w", files[i].Name(), err)
		}
		if err := pem.Encode(files[i], block); err != nil {
			return fmt.Errorf("write %s: %w", files[i].Name(), err)
		}
	}
	return nil
}

// keepCA refuses outputs that are the CA's own files.
func keepCA(caDir string, outputs ...*os.File) error {
	for _, caName := range []string{"ca.crt", "ca.key"} {
		caInfo, err := os.Stat(filepath.Join(caDir, caName))
		if err != nil {
			return fmt.Errorf("check CA file: %w", err)
		}
		for _, output := range outputs {
			info, err := output.Stat()
			if err != nil {
				return fmt.Errorf("check output file: %w", err)
			}
			if os.SameFile(caInfo, info) {
				return fmt.Errorf("%s is the CA's %s, choose another name or output directory", output.Name(), caName)
			}
		}
	}
	return nil
}

func appendUnique(slice []string, items ...string) []string {
	seen := make(map[string]bool)
	for _, s := range slice {
		seen[s] = true
	}
	for _, item := range items {
		if !seen[item] {
			slice = append(slice, item)
			seen[item] = true
		}
	}
	return slice
}
