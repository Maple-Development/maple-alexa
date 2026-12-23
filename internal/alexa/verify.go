package alexa

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

const (
	certHost  = "s3.amazonaws.com"
	certPath  = "/echo.api/"
	certName  = "echo-api.amazon.com"
	certFresh = time.Hour
	maxCerts  = 64 << 10
	maxCached = 8
)

type verifier struct {
	roots *x509.CertPool
	fetch func(ctx context.Context, address string) ([]byte, error)

	mu   sync.Mutex
	keys map[string]cachedKey
}

type cachedKey struct {
	key   *rsa.PublicKey
	until time.Time
}

func (v *verifier) verify(ctx context.Context, header http.Header, body []byte) error {
	address, err := certAddress(header.Get("SignatureCertChainUrl"))
	if err != nil {
		return err
	}
	encoded, hash := header.Get("Signature-256"), crypto.SHA256
	if encoded == "" {
		encoded, hash = header.Get("Signature"), crypto.SHA1
	}
	signature, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(signature) == 0 {
		return errors.New("the signature is missing or invalid")
	}
	key, err := v.key(ctx, address)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(body)
	sum := digest[:]
	if hash == crypto.SHA1 {
		old := sha1.Sum(body)
		sum = old[:]
	}
	return rsa.VerifyPKCS1v15(key, hash, sum, signature)
}

func certAddress(given string) (string, error) {
	address, err := url.Parse(given)
	if err != nil {
		return "", err
	}
	clean := path.Clean(address.Path)
	if !strings.EqualFold(address.Scheme, "https") || !strings.EqualFold(address.Hostname(), certHost) ||
		address.Port() != "" && address.Port() != "443" || !strings.HasPrefix(clean, certPath) {
		return "", errors.New("the certificate isn't from Amazon")
	}
	return "https://" + certHost + (&url.URL{Path: clean}).EscapedPath(), nil
}

func (v *verifier) key(ctx context.Context, address string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	if cached, ok := v.keys[address]; ok && now.Before(cached.until) {
		return cached.key, nil
	}
	fetch := v.fetch
	if fetch == nil {
		fetch = download
	}
	data, err := fetch(ctx, address)
	if err != nil {
		return nil, fmt.Errorf("couldn't get Amazon's certificate: %w", err)
	}
	leaf, err := checkChain(data, v.roots, now)
	if err != nil {
		return nil, err
	}
	key, ok := leaf.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("the certificate has an unexpected key")
	}
	if v.keys == nil || len(v.keys) >= maxCached {
		v.keys = map[string]cachedKey{}
	}
	until := now.Add(certFresh)
	if leaf.NotAfter.Before(until) {
		until = leaf.NotAfter
	}
	v.keys[address] = cachedKey{key, until}
	return key, nil
}

func checkChain(data []byte, roots *x509.CertPool, now time.Time) (*x509.Certificate, error) {
	var leaf *x509.Certificate
	between := x509.NewCertPool()
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		if leaf == nil {
			leaf = cert
		} else {
			between.AddCert(cert)
		}
	}
	if leaf == nil {
		return nil, errors.New("the certificate is empty")
	}
	_, err := leaf.Verify(x509.VerifyOptions{DNSName: certName, Roots: roots, Intermediates: between, CurrentTime: now})
	return leaf, err
}

func download(ctx context.Context, address string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New(response.Status)
	}
	return io.ReadAll(io.LimitReader(response.Body, maxCerts))
}
