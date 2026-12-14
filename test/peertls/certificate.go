package peertls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"time"
)

// Roots constructs the trust pool for clients connecting to this fixture.
func Roots(public []byte) (*x509.CertPool, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(public) {
		return nil, errors.New("invalid fixture certificate")
	}
	return roots, nil
}

// LoadRoots loads the public certificate supplied to a fixture child process.
func LoadRoots(path string) (*x509.CertPool, error) {
	public, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Roots(public)
}

// WritePublic publishes the certificate once in a fresh private run directory.
// A restarted or concurrent launcher cannot replace an active run's trust.
func WritePublic(path string, public []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(public)
	return errors.Join(err, file.Close())
}

// Certificate creates a new self-signed server certificate for 127.0.0.1.
// Clients trust its public certificate for the lifetime of their fixture.
func Certificate() (tls.Certificate, []byte, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	now := time.Now()
	leaf := &x509.Certificate{
		Subject: pkix.Name{
			CommonName: "Artifactweave loopback fixture",
		},
		BasicConstraintsValid: true,
		SerialNumber:          big.NewInt(1),
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
