package export

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

const (
	vectorKID       = "56475aa75463474c0285df5dbf2bcab73da651358839e9b77481b2eab107708c"
	vectorPublic    = "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg="
	vectorSignature = "gyMS8xsCs7clkbO/e5izSyWsw2xD3w3aBikIPZCPviH5yI/4XE+qfE3ecjobUQ1npWJwCMvth1V7NCzMgzSdAg=="
)

func signingTestKey(t *testing.T, seed []byte) (string, string, ed25519.PublicKey) {
	t.Helper()
	private := ed25519.NewKeyFromSeed(seed)
	public := private.Public().(ed25519.PublicKey)
	privateDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	privateFile, publicFile := filepath.Join(directory, "private.pem"), filepath.Join(directory, "public.pem")
	if err := os.WriteFile(privateFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publicFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return privateFile, publicFile, public
}

func TestSigningVector(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	privateFile, _, _ := signingTestKey(t, seed)
	signer, err := NewSigner(privateFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if keys := signer.PublicKeys(); len(keys) != 1 || keys[vectorKID] != vectorPublic {
		t.Fatal("unexpected vector key set")
	}
	const prefix = `{"format":"potampad-history","name":"Maya 😀"`
	var output bytes.Buffer
	writer, finish := signedWriter(&output, historyDomain, signer)
	if _, err = writer.Write([]byte(prefix)); err != nil {
		t.Fatal(err)
	}
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	want := prefix + `,"signature":{"alg":"Ed25519-SHA256","kid":"` + vectorKID + `","value":"` + vectorSignature + `"}}` + "\n"
	if output.String() != want || !json.Valid(output.Bytes()) {
		t.Fatal("unexpected signing vector bytes", output.String())
	}
	digest := sha256.Sum256([]byte(historyDomain + vectorKID + "\n" + prefix + "}"))
	if hex.EncodeToString(digest[:]) != "fc40e5e8bd7d716efb23e3450c3083c1814e3f265c715b264c972698a4462fe5" {
		t.Fatal("vector digest mismatch")
	}
	public, _ := base64.StdEncoding.DecodeString(vectorPublic)
	signature, _ := base64.StdEncoding.DecodeString(vectorSignature)
	if !ed25519.Verify(public, digest[:], signature) {
		t.Fatal("vector signature mismatch")
	}
}

func TestSigningRotation(t *testing.T) {
	oldFile, oldPublicFile, oldPublic := signingTestKey(t, make([]byte, ed25519.SeedSize))
	newFile, _, newPublic := signingTestKey(t, bytes.Repeat([]byte{1}, ed25519.SeedSize))
	oldSigner, err := NewSigner(oldFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	newSigner, err := NewSigner(newFile, []string{oldPublicFile})
	if err != nil {
		t.Fatal(err)
	}
	oldID, newID := sha256.Sum256(oldPublic), sha256.Sum256(newPublic)
	keys := newSigner.PublicKeys()
	if len(keys) != 2 || keys[hex.EncodeToString(oldID[:])] != base64.StdEncoding.EncodeToString(oldPublic) || keys[hex.EncodeToString(newID[:])] != base64.StdEncoding.EncodeToString(newPublic) {
		t.Fatal("rotation trust lost")
	}
	delete(keys, hex.EncodeToString(oldID[:]))
	if len(newSigner.PublicKeys()) != 2 || oldSigner.kid == newSigner.kid {
		t.Fatal("mutable trust set or reused key ID")
	}
	verificationOnly, err := NewSigner("", []string{oldPublicFile})
	if err != nil || len(verificationOnly.PublicKeys()) != 1 {
		t.Fatal("verification-only trust lost", err)
	}
	var out bytes.Buffer
	if err := Write(t.Context(), &out, Cut{}, verificationOnly); err != nil || bytes.Contains(out.Bytes(), []byte(`"signature"`)) {
		t.Fatal("verification-only installation unexpectedly signed", err)
	}
}

func TestSignerRejectsBadKeys(t *testing.T) {
	privateFile, publicFile, _ := signingTestKey(t, make([]byte, ed25519.SeedSize))
	missing := filepath.Join(t.TempDir(), "missing")
	invalid := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(invalid, []byte("-----BEGIN PRIVATE KEY-----\nZg==\n-----END PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{missing, invalid, publicFile} {
		if _, err := NewSigner(path, nil); err == nil {
			t.Errorf("invalid private PEM accepted: %s", filepath.Base(path))
		}
	}
	for _, path := range []string{missing, invalid, privateFile} {
		if _, err := NewSigner(privateFile, []string{path}); err == nil {
			t.Errorf("invalid public PEM accepted: %s", filepath.Base(path))
		}
	}
}

func TestSigningRejectsMultiplePEMBlocks(t *testing.T) {
	privateFile, _, _ := signingTestKey(t, make([]byte, ed25519.SeedSize))
	valid, err := os.ReadFile(privateFile)
	if err != nil {
		t.Fatal(err)
	}
	bad := []byte("-----BEGIN PRIVATE KEY-----\nmalformed\n-----END PRIVATE KEY-----\n")
	for _, prefix := range [][]byte{bad, valid} {
		file, err := os.CreateTemp(t.TempDir(), "duplicate-*.pem")
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.Write(append(append([]byte(nil), prefix...), valid...))
		if closeErr := file.Close(); err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
		if _, err := NewSigner(file.Name(), nil); err == nil {
			t.Fatal("accepted multiple PEM blocks")
		}
	}
}

func TestSigningWriterFailure(t *testing.T) {
	privateFile, _, _ := signingTestKey(t, make([]byte, ed25519.SeedSize))
	signer, err := NewSigner(privateFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, selected := range []*Signer{nil, signer} {
		_, finish := signedWriter(failingWriter{}, historyDomain, selected)
		if err = finish(); err == nil {
			t.Fatal("final write failure ignored")
		}
	}
}
