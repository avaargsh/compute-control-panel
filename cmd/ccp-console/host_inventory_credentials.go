package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
)

var errHostInventoryCredentials = errors.New("host inventory credentials unavailable or not distinct")

// Compare the certificate public keys rather than paths or certificate DER:
// issuing a second certificate for the browser key is not key separation.
func hostInventoryDistinctTLSKeys(browser, client tls.Certificate) bool {
	key := func(c tls.Certificate) ([]byte, error) {
		if len(c.Certificate) == 0 {
			return nil, errHostInventoryCredentials
		}
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil {
			return nil, err
		}
		return x509.MarshalPKIXPublicKey(leaf.PublicKey)
	}
	a, aerr := key(browser)
	b, berr := key(client)
	return aerr == nil && berr == nil && !bytes.Equal(a, b)
}
