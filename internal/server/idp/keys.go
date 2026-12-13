package idp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
)

// LoadKeys reads the signing keys from PEM files. The first signs; the rest are
// only published, so a key can be replaced without a window in which a token still
// in circulation names a key the verifiers no longer have. Only P-256 is accepted:
// it is the one curve ES256 means, and a relying party that checks "alg" would
// refuse a token signed with any other.
func LoadKeys(files []string) ([]*ecdsa.PrivateKey, error) {
	if len(files) == 0 {
		return nil, errors.New("idp: no signing key; make one with: openssl ecparam -name prime256v1 -genkey -noout")
	}
	keys := make([]*ecdsa.PrivateKey, 0, len(files))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("idp: read signing key: %w", err)
		}
		k, err := parseKey(raw)
		if err != nil {
			return nil, fmt.Errorf("idp: signing key %s: %w", f, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func parseKey(raw []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("not a PEM file")
	}
	var key any
	var err error
	switch block.Type {
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(block.Bytes)
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	default:
		return nil, fmt.Errorf("a %q block is not an EC private key", block.Type)
	}
	if err != nil {
		return nil, errors.New("the key could not be parsed")
	}
	k, ok := key.(*ecdsa.PrivateKey)
	if !ok || k.Curve != elliptic.P256() {
		return nil, errors.New("the key is not a P-256 key")
	}
	return k, nil
}

// signer is one key and the name a token gives it.
type signer struct {
	key *ecdsa.PrivateKey
	kid string
	jwk map[string]string
}

// newSigner names a key by its RFC 7638 thumbprint, so the name is the same on every
// replica that loads the same file and changes when the key does.
func newSigner(k *ecdsa.PrivateKey) (signer, error) {
	// Not the X and Y fields, which Go deprecated: the point is 0x04, X, Y at 32 bytes each.
	point, err := k.PublicKey.Bytes()
	if err != nil || len(point) != 65 {
		return signer{}, errors.New("the public key could not be encoded")
	}
	x := base64.RawURLEncoding.EncodeToString(point[1:33])
	y := base64.RawURLEncoding.EncodeToString(point[33:])
	// The members in lexical order, with no space, as the RFC fixes.
	thumb, _ := json.Marshal(struct {
		Crv string `json:"crv"`
		Kty string `json:"kty"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}{"P-256", "EC", x, y})
	sum := sha256.Sum256(thumb)
	kid := base64.RawURLEncoding.EncodeToString(sum[:])
	return signer{key: k, kid: kid, jwk: map[string]string{
		"kty": "EC", "crv": "P-256", "x": x, "y": y, "use": "sig", "alg": "ES256", "kid": kid,
	}}, nil
}
