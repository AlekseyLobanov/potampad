package export

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
)

const (
	historyDomain      = "potampad-history/v1/"
	classroomDomain    = "potampad-classroom/v1/"
	signatureAlgorithm = "Ed25519-SHA256"
)

// Signer retains an immutable installation key and the trusted public-key set.
// A nil signer or a signer with only public keys produces unsigned exports.
type Signer struct {
	private ed25519.PrivateKey
	kid     string
	public  map[string]string
}

// NewSigner loads one PKCS#8 private key and optional PKIX public keys from PEM
// files. Only the public set is exposed; key IDs are SHA-256 of raw public keys.
func NewSigner(privateFile string, publicFiles []string) (*Signer, error) {
	s := &Signer{public: make(map[string]string, len(publicFiles)+1)}
	if privateFile != "" {
		private, err := readPrivateKey(privateFile)
		if err != nil {
			return nil, fmt.Errorf("load active history key: %w", err)
		}
		s.private = private
		s.kid = s.addPublic(private.Public().(ed25519.PublicKey))
	}
	for _, file := range publicFiles {
		public, err := readPublicKey(file)
		if err != nil {
			return nil, fmt.Errorf("load trusted history key: %w", err)
		}
		s.addPublic(public)
	}
	return s, nil
}

func readPEM(file, kind string) ([]byte, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		// File names and arbitrary decoder input are excluded from diagnostics.
		return nil, fmt.Errorf("read history signing key: %w", errors.ErrUnsupported)
	}
	raw = bytes.TrimSpace(raw)
	block, rest := pem.Decode(raw)
	if !bytes.HasPrefix(raw, []byte("-----BEGIN "+kind+"-----")) || bytes.Count(raw, []byte("-----BEGIN ")) != 1 || block == nil || block.Type != kind || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("invalid history signing PEM: %w", errors.ErrUnsupported)
	}
	return block.Bytes, nil
}

func readPrivateKey(file string) (ed25519.PrivateKey, error) {
	der, err := readPEM(file, "PRIVATE KEY")
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKCS8PrivateKey(der)
	if private, ok := key.(ed25519.PrivateKey); err == nil && ok && len(private) == ed25519.PrivateKeySize {
		return private, nil
	}
	return nil, fmt.Errorf("history signing requires an Ed25519 PKCS#8 private key: %w", errors.ErrUnsupported)
}

func readPublicKey(file string) (ed25519.PublicKey, error) {
	der, err := readPEM(file, "PUBLIC KEY")
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKIXPublicKey(der)
	if public, ok := key.(ed25519.PublicKey); err == nil && ok && len(public) == ed25519.PublicKeySize {
		return public, nil
	}
	return nil, fmt.Errorf("history signing requires an Ed25519 PKIX public key: %w", errors.ErrUnsupported)
}

func (s *Signer) addPublic(key ed25519.PublicKey) string {
	digest := sha256.Sum256(key)
	kid := hex.EncodeToString(digest[:])
	s.public[kid] = base64.StdEncoding.EncodeToString(key)
	return kid
}

// PublicKeys returns a detached map of key IDs to standard Base64 raw public keys.
func (s *Signer) PublicKeys() map[string]string {
	if s == nil {
		return map[string]string{}
	}
	return maps.Clone(s.public)
}

// signedWriter hashes the exact JSON prefix while writing it to its destination.
// finish must be called after writing the complete root object except its final
// closing brace. It signs the SHA-256 digest of domain + kid + LF + that object.
// The signature is appended as the last member, then the root brace and LF.
func signedWriter(dst io.Writer, domain string, signers ...*Signer) (io.Writer, func() error) {
	finishUnsigned := func() error {
		if _, err := io.WriteString(dst, "}\n"); err != nil {
			return fmt.Errorf("finish unsigned export: %w", err)
		}
		return nil
	}
	if len(signers) == 0 || signers[0] == nil || len(signers[0].private) == 0 {
		return dst, finishUnsigned
	}
	signer := signers[0]
	hash := sha256.New()
	_, _ = io.WriteString(hash, domain+signer.kid+"\n")
	return io.MultiWriter(dst, hash), func() error {
		_, _ = io.WriteString(hash, "}")
		signature := ed25519.Sign(signer.private, hash.Sum(nil))
		value := base64.StdEncoding.EncodeToString(signature)
		if _, err := fmt.Fprintf(dst, `,"signature":{"alg":%q,"kid":%q,"value":%q}}`+"\n", signatureAlgorithm, signer.kid, value); err != nil {
			return fmt.Errorf("write export signature: %w", err)
		}
		return nil
	}
}
